package usecases_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"pgregory.net/rapid"

	"github.com/IQVO/product-content/internal/adapters/outbound/memory"
	"github.com/IQVO/product-content/internal/application/ports"
	"github.com/IQVO/product-content/internal/application/usecases"
	"github.com/IQVO/product-content/internal/domain/category"
	"github.com/IQVO/product-content/internal/domain/content"
	"github.com/IQVO/product-content/internal/domain/shared"
)

// This file is the application-layer model test (fleet rule, section 2.8): the use cases and the
// consumer run against the in-memory adapters, and an independent model predicts every answer, the
// stored content, the catalogue view, the inbox, the metrics and every CloudEvent on the wire (each
// outbox event goes through the real kafka.Encoder and cloudevents.Decode). The event-id claim of
// the consumer is the idempotency key of this service's use cases: a redelivered CloudEvents id
// changes nothing and publishes nothing. (The REST Idempotency-Key guard lives in the HTTP adapter
// and has its own model test there.)

const (
	svcTypePublished = "com.retailnetwork.storefront.product-content.productcontent.ProductContentPublished"
	svcTypeRetired   = "com.retailnetwork.storefront.product-content.productcontent.ProductContentRetired"
	svcTypeTree      = "com.retailnetwork.storefront.product-content.categorytree.CategoryTreePublished"
)

var (
	svcItems    = []string{"item-1", "item-2", "item-3", "item-4"}
	svcCatNames = []string{"Bottles", "bottles", "Cups", "Garden", "a/b", " padded"}
)

type svcItemState int

const (
	svcUnknown svcItemState = iota
	svcActive
	svcDiscontinued
)

type svcContent struct {
	state  content.State
	reason content.RetiredReason
	rev    int
	pubRev int
	body   content.Body
}

// svcWire is what one CloudEvent on the wire must carry.
type svcWire struct {
	Type, Subject string
	Revision      int
	TreeVersion   int64
	Categories    int
}

type svcDelivery struct {
	eventID, item string
	discontinue   bool
}

type svcMetrics struct{ calls []string }

func (r *svcMetrics) ContentPublished(context.Context) { r.calls = append(r.calls, "published") }
func (r *svcMetrics) ContentPublishRejected(_ context.Context, reason string) {
	r.calls = append(r.calls, "rejected:"+reason)
}

type svcModel struct {
	store   *memory.Store
	clock   *memory.Clock
	deps    usecases.Deps
	metrics *svcMetrics
	cov     *svcCoverage

	items     map[string]svcItemState
	contents  map[string]*svcContent
	cats      []string
	catNames  []string
	treeVer   int64
	delivered []svcDelivery
	claimed   int
	events    int
	wire      []svcWire
	decoded   []svcWire
	calls     []string
}

func newSvcModel(cov *svcCoverage) *svcModel {
	clock := memory.NewClock(t0)
	s := memory.NewStore(clock)
	rec := &svcMetrics{}
	return &svcModel{
		store: s, clock: clock, metrics: rec, cov: cov,
		deps: usecases.Deps{
			Contents: s.Contents(), Categories: s.Categories(), Items: s.Items(), Inbox: s.Inbox(), Outbox: s.Outbox(),
			UoW: s.UnitOfWork(), Clock: clock, IDs: &memory.SequentialIDs{}, Metrics: rec,
		},
		items: map[string]svcItemState{}, contents: map[string]*svcContent{},
	}
}

func (m *svcModel) step() { m.clock.Advance(time.Minute) }

// svcLabel names a predicted error for the coverage counters.
func svcLabel(err error) string {
	for _, e := range []struct {
		err  error
		name string
	}{
		{nil, "ok"}, {ports.ErrNotFound, "not-found"}, {ports.ErrConcurrentUpdate, "exists"},
		{content.ErrContentRetired, "retired"}, {content.ErrUnknownCatalogItem, "unknown-item"},
		{content.ErrItemDiscontinued, "discontinued"}, {content.ErrIncompleteContent, "incomplete"},
		{content.ErrUnknownCategory, "unknown-category"}, {shared.ErrIllegalTransition, "illegal"},
		{category.ErrDuplicateSiblingName, "duplicate"}, {shared.ErrValidation, "invalid"},
	} {
		if errors.Is(err, e.err) {
			return e.name
		}
	}
	return "other"
}

// expect checks the answer against the prediction and reports whether the command was accepted.
func (m *svcModel) expect(t *rapid.T, what string, got, want error) bool {
	t.Helper()
	switch {
	case want != nil && !errors.Is(got, want):
		t.Fatalf("%s: error = %v, want %v", what, got, want)
	case want == nil && got != nil:
		t.Fatalf("%s: unexpected error %v", what, got)
	}
	m.cov.ran(what + ":" + svcLabel(want))
	return want == nil
}

// ---- generators -------------------------------------------------------------------------------

// drawSvcBody draws a body and the error a create or revise must answer for it (nil when valid).
func (m *svcModel) drawSvcBody(t *rapid.T) (content.Body, error) {
	b := content.Body{Bullets: []string{"Double-wall"}}
	if rapid.IntRange(0, 3).Draw(t, "described") > 0 {
		b.Description = "A 2-litre insulated steel bottle."
	}
	if rapid.IntRange(0, 3).Draw(t, "pictured") > 0 {
		b.Media = []content.Media{{MediaID: "med-1", URL: "https://static.example.invalid/a.jpg", AltText: "side", Role: content.RolePrimary}}
	}
	b.PrimaryCategoryID = rapid.SampledFrom(append([]string{"", "cat-404"}, append(m.cats, m.cats...)...)).Draw(t, "category")
	if rapid.IntRange(0, 7).Draw(t, "blankBullet") == 0 {
		b.Bullets = append(b.Bullets, " ")
		return b, shared.ErrValidation
	}
	if b.PrimaryCategoryID != "" && !slices.Contains(m.cats, b.PrimaryCategoryID) {
		return b, content.ErrUnknownCategory
	}
	return b, nil
}

func svcComplete(b content.Body) bool {
	return b.Description != "" && b.PrimaryCategoryID != "" && len(b.Media) == 1 && b.Media[0].Role == content.RolePrimary
}

func (m *svcModel) drawItem(t *rapid.T) string { return rapid.SampledFrom(svcItems).Draw(t, "item") }

// ---- the consumer --------------------------------------------------------------------------------

func (m *svcModel) consumeCreated(t *rapid.T) {
	id := rapid.SampledFrom(append([]string{"bad id"}, svcItems...)).Draw(t, "item")
	m.deliver(t, svcDelivery{eventID: m.freshEventID(), item: id})
}

func (m *svcModel) consumeDiscontinued(t *rapid.T) {
	id := rapid.SampledFrom(append([]string{"bad id"}, svcItems...)).Draw(t, "item")
	m.deliver(t, svcDelivery{eventID: m.freshEventID(), item: id, discontinue: true})
}

// redeliver sends a delivered CloudEvent again (same id): the inbox claim makes it a no-op.
func (m *svcModel) redeliver(t *rapid.T) {
	if len(m.delivered) == 0 {
		return
	}
	d := rapid.SampledFrom(m.delivered).Draw(t, "delivery")
	if err := m.apply(d); err != nil {
		t.Fatalf("redelivered %+v: %v", d, err)
	}
	m.cov.ran("redeliver")
}

func (m *svcModel) freshEventID() string {
	m.events++
	return fmt.Sprintf("ev-%d", m.events)
}

func (m *svcModel) apply(d svcDelivery) error {
	m.step()
	c := usecases.Consumer{Deps: m.deps}
	meta := usecases.Meta{EventID: d.eventID, Type: "type.A", At: m.clock.Now()}
	if d.discontinue {
		return c.ApplyCatalogItemDiscontinued(bg(), meta, usecases.CatalogItemDiscontinued{CatalogItemID: d.item})
	}
	return c.ApplyCatalogItemCreated(bg(), meta, usecases.CatalogItemCreated{CatalogItemID: d.item})
}

func (m *svcModel) deliver(t *rapid.T, d svcDelivery) {
	var want error
	if !shared.ValidID(d.item) {
		want = shared.ErrValidation
	}
	what := "consumeCreated"
	if d.discontinue {
		what = "consumeDiscontinued"
	}
	if !m.expect(t, what, m.apply(d), want) {
		return
	}
	m.delivered = append(m.delivered, d)
	m.claimed++
	if !d.discontinue {
		if m.items[d.item] == svcUnknown {
			m.items[d.item] = svcActive
		}
		return
	}
	m.items[d.item] = svcDiscontinued
	m.retireOnDiscontinue(d.item)
}

func (m *svcModel) retireOnDiscontinue(id string) {
	c := m.contents[id]
	if c == nil || c.state == content.StateRetired {
		return
	}
	m.cov.ran("discontinue:" + string(c.state))
	if c.state == content.StatePublished {
		m.wire = append(m.wire, svcWire{Type: svcTypeRetired, Subject: id, Revision: c.rev})
	}
	c.state, c.reason = content.StateRetired, content.ReasonDiscontinued
}

// ---- category commands ----------------------------------------------------------------------------

func (m *svcModel) createCategory(t *rapid.T) {
	m.doCreateCategory(t, rapid.SampledFrom(svcCatNames).Draw(t, "name"))
}

func (m *svcModel) doCreateCategory(t *rapid.T, name string) {
	var want error
	switch {
	case name == "" || name != strings.TrimSpace(name) || strings.Contains(name, "/"):
		want = shared.ErrValidation
	case slices.ContainsFunc(m.catNames, func(n string) bool { return strings.EqualFold(n, name) }):
		want = category.ErrDuplicateSiblingName
	}
	m.step()
	v, err := usecases.CreateCategory{Deps: m.deps}.Execute(bg(), usecases.CreateCategoryInput{Name: name})
	if !m.expect(t, "createCategory", err, want) {
		return
	}
	if v.CategoryID == "" || slices.Contains(m.cats, v.CategoryID) || v.Name != name || v.Path != name || v.ParentID != "" {
		t.Fatalf("created category %+v; known ids %v", v, m.cats)
	}
	m.cats, m.catNames = append(m.cats, v.CategoryID), append(m.catNames, name)
	m.treePublished()
}

func (m *svcModel) treePublished() {
	m.treeVer++
	m.wire = append(m.wire, svcWire{Type: svcTypeTree, Subject: category.TreeID, TreeVersion: m.treeVer, Categories: len(m.cats)})
}

func (m *svcModel) republish(t *rapid.T) {
	m.step()
	v, err := usecases.PublishCategoryTree{Deps: m.deps}.Execute(bg())
	m.expect(t, "republish", err, nil)
	m.treePublished()
	if v.Version != m.treeVer || len(v.Categories) != len(m.cats) {
		t.Fatalf("republished %+v, model version %d with %d categories", v, m.treeVer, len(m.cats))
	}
}
