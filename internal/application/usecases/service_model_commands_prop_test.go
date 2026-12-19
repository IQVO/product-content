package usecases_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"pgregory.net/rapid"

	"github.com/IQVO/product-content/internal/adapters/kafka/cloudevents"
	"github.com/IQVO/product-content/internal/adapters/outbound/kafka"
	"github.com/IQVO/product-content/internal/application/ports"
	"github.com/IQVO/product-content/internal/application/usecases"
	"github.com/IQVO/product-content/internal/domain/content"
	"github.com/IQVO/product-content/internal/domain/shared"
)

// ---- content commands -------------------------------------------------------------------------------

func (m *svcModel) create(t *rapid.T) {
	b, defect := m.drawSvcBody(t)
	m.doCreate(t, m.drawItem(t), b, defect)
}

func (m *svcModel) doCreate(t *rapid.T, id string, b content.Body, defect error) {
	want := defect
	switch {
	case m.items[id] == svcUnknown:
		want = content.ErrUnknownCatalogItem
	case m.items[id] == svcDiscontinued:
		want = content.ErrItemDiscontinued
	case defect == nil && m.contents[id] != nil:
		want = ports.ErrConcurrentUpdate
	}
	m.step()
	_, err := usecases.CreateProductContent{Deps: m.deps}.Execute(bg(), usecases.ContentInput{CatalogItemID: content.ID(id), Body: b})
	if m.expect(t, "create", err, want) {
		m.contents[id] = &svcContent{state: content.StateDraft, rev: 1, body: b}
	}
}

func (m *svcModel) revise(t *rapid.T) {
	b, defect := m.drawSvcBody(t)
	m.doRevise(t, m.drawItem(t), b, defect)
}

func (m *svcModel) doRevise(t *rapid.T, id string, b content.Body, defect error) {
	c := m.contents[id]
	want := defect
	switch {
	case c == nil:
		want = ports.ErrNotFound
	case c.state == content.StateRetired:
		want = content.ErrContentRetired
	case defect == nil && c.state == content.StatePublished && !svcComplete(b):
		want = content.ErrIncompleteContent
	}
	m.step()
	_, err := usecases.ReviseContent{Deps: m.deps}.Execute(bg(), usecases.ContentInput{CatalogItemID: content.ID(id), Body: b})
	if !m.expect(t, "revise", err, want) {
		return
	}
	m.cov.ran("revise:" + string(c.state))
	c.body, c.rev = b, c.rev+1
}

// svcReasons is the model's own table of the publish rejection metric reasons (the REST slugs).
var svcReasons = map[error]string{
	ports.ErrNotFound: "not-found", content.ErrContentRetired: "content-retired", content.ErrIncompleteContent: "incomplete-content",
}

func (m *svcModel) publish(t *rapid.T) { m.doPublish(t, m.drawItem(t)) }

func (m *svcModel) doPublish(t *rapid.T, id string) {
	c := m.contents[id]
	var want error
	switch {
	case c == nil:
		want = ports.ErrNotFound
	case c.state == content.StateRetired:
		want = content.ErrContentRetired
	case !svcComplete(c.body):
		want = content.ErrIncompleteContent
	}
	m.step()
	v, err := usecases.PublishContent{Deps: m.deps}.Execute(bg(), content.ID(id))
	if !m.expect(t, "publish", err, want) {
		m.calls = append(m.calls, "rejected:"+svcReasons[want])
		return
	}
	if c.state == content.StatePublished && c.pubRev == c.rev {
		m.cov.ran("publish:noop")
	} else {
		c.state, c.pubRev = content.StatePublished, c.rev
		m.calls = append(m.calls, "published")
		m.wire = append(m.wire, svcWire{Type: svcTypePublished, Subject: id, Revision: c.rev})
	}
	if v.State != string(c.state) || v.PublishedRevision != c.pubRev || v.Revision != c.rev {
		t.Fatalf("publish answered %+v, model %+v", v, *c)
	}
}

func (m *svcModel) retire(t *rapid.T) {
	id := m.drawItem(t)
	c := m.contents[id]
	var want error
	switch {
	case c == nil:
		want = ports.ErrNotFound
	case c.state != content.StatePublished:
		want = shared.ErrIllegalTransition
	}
	m.step()
	_, err := usecases.RetireContent{Deps: m.deps}.Execute(bg(), content.ID(id))
	if m.expect(t, "retire", err, want) {
		c.state, c.reason = content.StateRetired, content.ReasonManual
		m.wire = append(m.wire, svcWire{Type: svcTypeRetired, Subject: id, Revision: c.rev})
	}
}

func (m *svcModel) discard(t *rapid.T) {
	id := m.drawItem(t)
	c := m.contents[id]
	var want error
	switch {
	case c == nil:
		want = ports.ErrNotFound
	case c.state != content.StateDraft:
		want = shared.ErrIllegalTransition
	}
	m.step()
	_, err := usecases.DiscardDraft{Deps: m.deps}.Execute(bg(), content.ID(id))
	if m.expect(t, "discard", err, want) {
		c.state, c.reason = content.StateRetired, content.ReasonDiscarded
	}
}

// advance runs the real next happy-path step for a drawn item through the same checked helpers:
// make the item known, give it a category and a complete DRAFT, publish it, revise it while live.
// Without it the uniform draws rarely get one item to PUBLISHED before it is retired.
func (m *svcModel) advance(t *rapid.T) {
	id := m.drawItem(t)
	c := m.contents[id]
	switch {
	case m.items[id] == svcUnknown:
		m.deliver(t, svcDelivery{eventID: m.freshEventID(), item: id})
	case len(m.cats) == 0:
		m.doCreateCategory(t, "Root")
	case c == nil:
		m.doCreate(t, id, m.completeBody(t), nil)
	case c.state == content.StateDraft && !svcComplete(c.body):
		if rapid.Bool().Draw(t, "publishIncomplete") {
			m.doPublish(t, id) // refused: the publish gate, before the body is completed
		}
		m.doRevise(t, id, m.completeBody(t), nil)
	case c.state == content.StateDraft:
		m.doPublish(t, id)
	case c.state == content.StatePublished && c.pubRev == c.rev:
		m.doRevise(t, id, m.completeBody(t), nil)
	default:
		m.doPublish(t, id)
	}
}

func (m *svcModel) completeBody(t *rapid.T) content.Body {
	return content.Body{
		Description: "A 2-litre insulated steel bottle.", Bullets: []string{"Double-wall"},
		Media:             []content.Media{{MediaID: "med-1", URL: "https://static.example.invalid/a.jpg", AltText: "side", Role: content.RolePrimary}},
		PrimaryCategoryID: rapid.SampledFrom(m.cats).Draw(t, "category"),
	}
}

// ---- invariant ------------------------------------------------------------------------------------------

type svcView struct {
	State, Reason, Description, Category string
	Rev, PubRev, Media, Bullets          int
}

func (m *svcModel) check(t *rapid.T) {
	for _, id := range svcItems {
		m.checkContent(t, id)
	}
	counts := m.store.Counts()
	if counts.Contents != len(m.contents) || counts.Inbox != m.claimed || counts.Items != len(m.items) {
		t.Fatalf("store holds %+v, model %d contents, %d claimed events, %d items", counts, len(m.contents), m.claimed, len(m.items))
	}
	if !slices.Equal(m.metrics.calls, m.calls) {
		t.Fatalf("metrics = %v, model %v", m.metrics.calls, m.calls)
	}
	m.checkWire(t)
}

func (m *svcModel) checkContent(t *rapid.T, id string) {
	v, err := usecases.GetProductContent{Deps: m.deps}.Execute(bg(), content.ID(id))
	c := m.contents[id]
	if c == nil {
		m.expect(t, "get", err, ports.ErrNotFound)
		return
	}
	if err != nil {
		t.Fatalf("get %s: %v", id, err)
	}
	got := svcView{v.State, v.RetiredReason, v.Description, v.PrimaryCategoryID, v.Revision, v.PublishedRevision, len(v.Media), len(v.Bullets)}
	want := svcView{string(c.state), string(c.reason), c.body.Description, c.body.PrimaryCategoryID, c.rev, c.pubRev, len(c.body.Media), len(c.body.Bullets)}
	if got != want {
		t.Fatalf("content %s = %+v\nmodel %+v", id, got, want)
	}
	m.cov.reached(string(c.state) + ":" + string(c.reason))
}

// checkWire encodes every new outbox event with the real Kafka encoder, decodes it as a
// CloudEvent and compares type, subject and data with the model's list (count included).
func (m *svcModel) checkWire(t *rapid.T) {
	events := m.store.Outbox().Events()
	if len(events) != len(m.wire) {
		t.Fatalf("outbox holds %d events, model %d: %+v", len(events), len(m.wire), m.wire)
	}
	msgs, err := (&kafka.Encoder{}).Encode(events[len(m.decoded):]...)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	for _, msg := range msgs {
		m.decoded = append(m.decoded, decodeSvcWire(t, msg.Value))
	}
	if !reflect.DeepEqual(m.decoded, m.wire) {
		t.Fatalf("wire = %+v\nmodel %+v", m.decoded, m.wire)
	}
}

func decodeSvcWire(t *rapid.T, value []byte) svcWire {
	e, err := cloudevents.Decode(value)
	if err != nil {
		t.Fatalf("not a CloudEvent: %v", err)
	}
	var data struct {
		Revision   int               `json:"revision"`
		Version    int64             `json:"version"`
		Categories []json.RawMessage `json:"categories"`
	}
	if err := json.Unmarshal(e.Data(), &data); err != nil {
		t.Fatalf("data: %v", err)
	}
	return svcWire{Type: e.Type(), Subject: e.Subject(), Revision: data.Revision, TreeVersion: data.Version, Categories: len(data.Categories)}
}

func runServiceModel(t *testing.T, cov *svcCoverage) {
	rapid.Check(t, func(t *rapid.T) {
		m := newSvcModel(cov)
		t.Repeat(map[string]func(*rapid.T){
			"consumeCreated": m.consumeCreated, "consumeDiscontinued": m.consumeDiscontinued, "redeliver": m.redeliver,
			"createCategory": m.createCategory, "republish": m.republish, "create": m.create, "revise": m.revise,
			"publish": m.publish, "retire": m.retire, "discard": m.discard,
			"advance": m.advance, "advance more": m.advance, "advance again": m.advance, "": m.check,
		})
	})
}

// TestContentServiceModelProp: random use-case calls and consumed events (legal, illegal, unknown
// ids, redelivered CloudEvents ids) answer exactly what the model predicts; the stored content,
// catalogue view, inbox and publish metrics match the model; a refused call or a redelivered event
// stores and publishes nothing; and the outbox holds exactly the CloudEvents the model predicts
// (type, subject, revision or tree version, count), encoded and decoded through the real adapters.
func TestContentServiceModelProp(t *testing.T) { runServiceModel(t, nil) }

// TestContentServiceModelPropCoverage: the generators reach every use-case outcome and every
// content state at rapid's default 100 checks. Three runs are pooled: a single run misses the
// rarest outcomes now and then, and the plain property above stays a single run.
func TestContentServiceModelPropCoverage(t *testing.T) {
	cov := newSvcCoverage()
	for range 3 {
		runServiceModel(t, cov)
	}
	cov.require(t, []string{
		"consumeCreated:ok", "consumeCreated:invalid", "consumeDiscontinued:ok", "consumeDiscontinued:invalid", "redeliver",
		"discontinue:DRAFT", "discontinue:PUBLISHED", "createCategory:ok", "createCategory:duplicate", "createCategory:invalid",
		"republish:ok", "create:ok", "create:unknown-item", "create:discontinued", "create:exists", "create:unknown-category",
		"create:invalid", "revise:DRAFT", "revise:PUBLISHED", "revise:not-found", "revise:retired", "revise:incomplete",
		"revise:invalid", "publish:ok", "publish:noop", "publish:not-found", "publish:retired", "publish:incomplete",
		"retire:ok", "retire:illegal", "retire:not-found", "discard:ok", "discard:illegal", "discard:not-found",
	}, []string{"DRAFT:", "PUBLISHED:", "RETIRED:MANUAL", "RETIRED:DISCARDED", "RETIRED:DISCONTINUED"})
}

// svcCoverage counts outcomes and reached states across a model run (nil counts nothing).
type svcCoverage struct{ actions, states map[string]int }

func newSvcCoverage() *svcCoverage {
	return &svcCoverage{actions: map[string]int{}, states: map[string]int{}}
}

func (c *svcCoverage) ran(outcome string) {
	if c != nil {
		c.actions[outcome]++
	}
}

func (c *svcCoverage) reached(state string) {
	if c != nil {
		c.states[state]++
	}
}

func (c *svcCoverage) require(t *testing.T, outcomes, states []string) {
	t.Helper()
	for _, o := range outcomes {
		if c.actions[o] == 0 {
			t.Errorf("outcome %q never happened: %v", o, c.actions)
		}
	}
	for _, s := range states {
		if c.states[s] == 0 {
			t.Errorf("state %q never reached: %v", s, c.states)
		}
	}
	t.Logf("outcomes %v states %v", c.actions, c.states)
}
