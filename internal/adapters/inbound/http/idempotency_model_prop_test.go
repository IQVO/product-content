package http_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	httpadapter "github.com/IQVO/product-content/internal/adapters/inbound/http"
	"github.com/IQVO/product-content/internal/adapters/kafka/cloudevents"
	"github.com/IQVO/product-content/internal/adapters/outbound/kafka"
	"github.com/IQVO/product-content/internal/adapters/outbound/memory"
	"github.com/IQVO/product-content/internal/application/idempotency"
	"github.com/IQVO/product-content/internal/application/usecases"
)

// The Idempotency-Key model test: the real router over the memory store, its idempotency store and
// the real encoder. The model is the set of stored keys (request + first answer). A stored key
// replays the byte-identical answer with Idempotency-Replayed: true and writes nothing; a released
// answer (RETRYABLE problem, ADR 0009) wrote nothing, so its retry runs again; another request under
// a stored key is 409 idempotency-key-reused; an expired key runs again.

type idemRequest struct{ path, body string }

const idemCompleteBody = `"description":"A bottle.","bullets":["Double-wall"],"attributes":[],` +
	`"media":[{"mediaId":"med-1","url":"https://static.example.invalid/a.jpg","altText":"side","role":"PRIMARY"}],"primaryCategoryId":"cat-1"`

var idemRequests = []idemRequest{
	{"/product-contents", `{"catalogItemId":"item-1",` + idemCompleteBody + `}`},
	{"/product-contents", `{"catalogItemId":"item-2",` + idemCompleteBody + `}`},
	{"/product-contents", `{"catalogItemId":"item-3","description":"","bullets":[],"attributes":[],"media":[],"primaryCategoryId":""}`},
	{"/product-contents", `{"catalogItemId":"item-9",` + idemCompleteBody + `}`},
	{"/product-contents", `{"catalogItemId":"item-2","primaryCategoryId":"cat-404"}`},
	{"/product-contents", `{"catalogItemId":`},
	{"/product-contents/item-1/revisions", `{` + strings.Replace(idemCompleteBody, "A bottle.", "A better bottle.", 1) + `}`},
	{"/product-contents/item-1/publications", ``},
	{"/product-contents/item-2/publications", ``},
	{"/product-contents/item-3/publications", ``},
	{"/product-contents/item-9/publications", ``},
	{"/product-contents/item-1/retirements", ``},
	{"/product-contents/item-2/retirements", ``},
	{"/categories", `{"name":"Garden"}`},
	{"/categories", `{"name":"garden"}`},
	{"/categories", `{"name":"a/b"}`},
	{"/category-tree-publications", ``},
}

type idemAnswer struct {
	status      int
	contentType string
	body        string
}

type idemKey struct {
	req    idemRequest
	answer idemAnswer
}

type idemModel struct {
	store   *memory.Store
	clock   *memory.Clock
	router  http.Handler
	classes map[string]string
	cov     *idemCoverage
	stored  map[string]idemKey
	keys    int
	last    *idemKey
	lastKey string
	// expired: the previous key was stored and then expired (its retry must run again).
	expired bool
}

func newIdemModel(t *rapid.T, cov *idemCoverage) *idemModel {
	clock := memory.NewClock(t0)
	s := memory.NewStore(clock)
	deps := usecases.Deps{
		Contents: s.Contents(), Categories: s.Categories(), Items: s.Items(), Inbox: s.Inbox(), Outbox: s.Outbox(),
		UoW: s.UnitOfWork(), Clock: clock, IDs: &memory.SequentialIDs{},
	}
	for i, id := range []string{"item-1", "item-2", "item-3"} {
		meta := usecases.Meta{EventID: "ev-" + strconv.Itoa(i), Type: "type.A", At: t0}
		if err := (usecases.Consumer{Deps: deps}).ApplyCatalogItemCreated(context.Background(), meta, usecases.CatalogItemCreated{CatalogItemID: id}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := (usecases.CreateCategory{Deps: deps}).Execute(context.Background(), usecases.CreateCategoryInput{Name: "Bottles"}); err != nil {
		t.Fatal(err)
	}
	api := &httpadapter.Server{
		CreateProductContent: usecases.CreateProductContent{Deps: deps}, ReviseContent: usecases.ReviseContent{Deps: deps},
		PublishContent: usecases.PublishContent{Deps: deps}, RetireContent: usecases.RetireContent{Deps: deps},
		DiscardDraft: usecases.DiscardDraft{Deps: deps}, GetProductContent: usecases.GetProductContent{Deps: deps},
		ListProductContents: usecases.ListProductContents{Deps: deps}, CreateCategory: usecases.CreateCategory{Deps: deps},
		MoveCategory: usecases.MoveCategory{Deps: deps}, RenameCategory: usecases.RenameCategory{Deps: deps},
		PublishCategoryTree: usecases.PublishCategoryTree{Deps: deps}, ListCategories: usecases.ListCategories{Deps: deps},
		IdempotencyStore: s.Idempotency(), Clock: clock,
	}
	classes := map[string]string{}
	for _, row := range httpadapter.Catalogue() {
		classes[row.Slug] = row.Class
	}
	return &idemModel{store: s, clock: clock, router: httpadapter.NewRouter(api, slog.New(slog.DiscardHandler), ""),
		classes: classes, cov: cov, stored: map[string]idemKey{}}
}

func (m *idemModel) do(key string, r idemRequest) (idemAnswer, http.Header) {
	m.clock.Advance(time.Second)
	req := httptest.NewRequest(http.MethodPost, r.path, strings.NewReader(r.body))
	if key != "" {
		req.Header.Set(httpadapter.IdempotencyKeyHeader, key)
	}
	rec := httptest.NewRecorder()
	m.router.ServeHTTP(rec, req)
	return idemAnswer{rec.Code, rec.Header().Get("Content-Type"), rec.Body.String()}, rec.Header()
}

// remembered is the replay class rule (ADR 0009): a 2xx is stored, a 5xx never, a problem answer
// when its catalogue entry is FINAL or OUTCOME.
func (m *idemModel) remembered(t *rapid.T, a idemAnswer) bool {
	switch {
	case a.status >= 500:
		return false
	case a.status >= 200 && a.status < 300:
		return true
	}
	var p struct{ Type string }
	if err := json.Unmarshal([]byte(a.body), &p); err != nil || !strings.HasPrefix(p.Type, "/problems/") {
		t.Fatalf("a %d answer is not a problem document: %s", a.status, a.body)
	}
	class := m.classes[strings.TrimPrefix(p.Type, "/problems/")]
	return class == "FINAL" || class == "OUTCOME"
}

// execute sends r under a key the store does not hold (fresh, released or expired) and updates the
// model: the answer is never a replay; a stored answer is remembered; a released one wrote nothing.
func (m *idemModel) execute(t *rapid.T, what, key string, r idemRequest) {
	before := m.store.Counts()
	a, h := m.do(key, r)
	if h.Get(httpadapter.ReplayedHeader) != "" {
		t.Fatalf("%s %s under a free key was a replay: %d %s", what, r.path, a.status, a.body)
	}
	k := idemKey{req: r, answer: a}
	m.last, m.lastKey, m.expired = &k, key, false
	if !m.remembered(t, a) {
		if after := m.store.Counts(); after != before {
			t.Fatalf("%s %s answered %d (released) but wrote: %+v -> %+v", what, r.path, a.status, before, after)
		}
		m.cov.ran(what + ":released")
		return
	}
	m.stored[key] = k
	if a.status < 300 {
		m.cov.ran(what + ":stored-2xx")
	} else {
		m.cov.ran(what + ":stored-problem")
	}
}

func (m *idemModel) send(t *rapid.T) {
	m.keys++
	m.execute(t, "send", "key-"+strconv.Itoa(m.keys), rapid.SampledFrom(idemRequests).Draw(t, "request"))
}

// retry re-sends the previous request with the same key and body.
func (m *idemModel) retry(t *rapid.T) {
	if m.last == nil {
		return
	}
	k, ok := m.stored[m.lastKey]
	if !ok {
		if m.expired {
			m.cov.ran("retry:after-expiry")
		}
		m.execute(t, "retry", m.lastKey, m.last.req)
		return
	}
	before := m.store.Counts()
	a, h := m.do(m.lastKey, k.req)
	if a != k.answer || h.Get(httpadapter.ReplayedHeader) != "true" {
		t.Fatalf("retry of %s answered %+v (replayed %q), want the stored %+v", k.req.path, a, h.Get(httpadapter.ReplayedHeader), k.answer)
	}
	if after := m.store.Counts(); after != before {
		t.Fatalf("a replay wrote: %+v -> %+v", before, after)
	}
	m.cov.ran("retry:replayed")
}

// reuse sends another request under a stored key: 409 idempotency-key-reused, nothing written.
func (m *idemModel) reuse(t *rapid.T) {
	if m.last == nil {
		return
	}
	k, ok := m.stored[m.lastKey]
	if !ok {
		return
	}
	other := rapid.SampledFrom(idemRequests).Draw(t, "other")
	if other == k.req {
		other = idemRequest{"/category-tree-publications", `{}`}
	}
	before := m.store.Counts()
	a, h := m.do(m.lastKey, other)
	if a.status != http.StatusConflict || !strings.Contains(a.body, "/problems/idempotency-key-reused") || h.Get(httpadapter.ReplayedHeader) != "" {
		t.Fatalf("reused key on %s answered %+v", other.path, a)
	}
	if after := m.store.Counts(); after != before {
		t.Fatalf("a reused key wrote: %+v -> %+v", before, after)
	}
	m.cov.ran("reuse:409")
}

// noKey sends a drawn request without a key: 400 idempotency-key-required, nothing written.
func (m *idemModel) noKey(t *rapid.T) {
	r := rapid.SampledFrom(idemRequests).Draw(t, "request")
	before := m.store.Counts()
	a, _ := m.do("", r)
	if a.status != http.StatusBadRequest || !strings.Contains(a.body, "/problems/idempotency-key-required") || m.store.Counts() != before {
		t.Fatalf("no key on %s answered %+v", r.path, a)
	}
	m.cov.ran("nokey:400")
}

// expire moves the clock past the TTL: every stored key is free again.
func (m *idemModel) expire(t *rapid.T) {
	if len(m.stored) == 0 || rapid.IntRange(0, 2).Draw(t, "expire") != 0 {
		return
	}
	m.clock.Advance(idempotency.TTL + time.Minute)
	_, m.expired = m.stored[m.lastKey]
	m.stored = map[string]idemKey{}
	m.cov.ran("expire")
}

// check decodes every outbox row as a CloudEvent: the replays never published a malformed one.
func (m *idemModel) check(t *rapid.T) {
	msgs, err := kafka.NewEncoder().Encode(m.store.Outbox().Events()...)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	for _, msg := range msgs {
		if _, err := cloudevents.Decode(msg.Value); err != nil {
			t.Fatalf("outbox row is not a CloudEvent: %v", err)
		}
	}
}

func runIdempotencyModel(t *testing.T, cov *idemCoverage) {
	rapid.Check(t, func(rt *rapid.T) {
		m := newIdemModel(rt, cov)
		rt.Repeat(map[string]func(*rapid.T){
			"send": m.send, "send more": m.send, "retry": m.retry, "retry again": m.retry, "reuse": m.reuse,
			"noKey": m.noKey, "expire": m.expire, "": m.check,
		})
	})
}

// TestIdempotencyKeyModelProp: random POSTs, retries with the same key and body, other requests
// under a used key, key-less POSTs and TTL expiry keep the router equal to the key model: a stored
// key replays the byte-identical answer and writes nothing, a released (RETRYABLE) answer wrote
// nothing and its retry runs again, a reused key is 409, an expired key runs again.
func TestIdempotencyKeyModelProp(t *testing.T) { runIdempotencyModel(t, nil) }

// TestIdempotencyKeyModelPropCoverage: the generators reach every key outcome at rapid's default
// 100 checks.
func TestIdempotencyKeyModelPropCoverage(t *testing.T) {
	cov := &idemCoverage{counts: map[string]int{}}
	runIdempotencyModel(t, cov)
	for _, o := range []string{"send:stored-2xx", "send:stored-problem", "send:released", "retry:replayed",
		"retry:released", "retry:after-expiry", "reuse:409", "nokey:400", "expire"} {
		if cov.counts[o] == 0 {
			t.Errorf("outcome %q never happened: %v", o, cov.counts)
		}
	}
	t.Logf("outcomes %v", cov.counts)
}

type idemCoverage struct{ counts map[string]int }

func (c *idemCoverage) ran(o string) {
	if c != nil {
		c.counts[o]++
	}
}
