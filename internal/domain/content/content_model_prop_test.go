package content

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/IQVO/product-content/internal/domain/shared"
)

// ---- the lifecycle model ----------------------------------------------------------------------

// contentModel mirrors the documented lifecycle of ADR 0002 with its own fields: DRAFT ->
// PUBLISHED -> RETIRED, a revision per revise, the published revision per publication, a version
// bump per change, and refused commands changing nothing. It never reads the aggregate to predict.
// When the content is RETIRED, "create" starts the next life (a fresh aggregate), so a run keeps
// reaching the deep states after a terminal command.
type contentModel struct {
	c         *ProductContent
	cov       *modelCoverage
	state     State
	reason    RetiredReason
	body      Body
	rev       int
	pubRev    int
	version   int64
	loaded    int64
	createdAt time.Time
	updatedAt time.Time
	pubAt     time.Time
	retAt     time.Time
	clock     time.Time
}

const modelItem ID = "item-1"

// tick moves the model clock by a minute and a sub-microsecond step and hands the command the
// instant in another zone: the aggregate must store it in UTC at microsecond precision.
func (m *contentModel) tick() time.Time {
	m.clock = m.clock.Add(time.Minute + 789*time.Nanosecond)
	return m.clock.In(time.FixedZone("UTC+2", 2*60*60))
}

// instant is the stored form of a command instant: UTC, truncated to the microsecond.
func instant(t time.Time) time.Time { return t.UTC().Truncate(time.Microsecond) }

func (m *contentModel) changed(now time.Time) {
	m.version++
	m.updatedAt = instant(now)
}

// begin resets the model to the DRAFT a successful Create returns.
func (m *contentModel) begin(c *ProductContent, b Body, now time.Time) {
	*m = contentModel{c: c, cov: m.cov, state: StateDraft, body: b, rev: 1, version: 1,
		createdAt: instant(now), updatedAt: instant(now), clock: m.clock}
}

// wantError checks got against the predicted error and reports whether the command was accepted.
func wantError(t *rapid.T, what string, got, want error) bool {
	t.Helper()
	if want == nil {
		if got != nil {
			t.Fatalf("%s: unexpected error %v", what, got)
		}
		return true
	}
	if !errors.Is(got, want) {
		t.Fatalf("%s: error = %v, want %v", what, got, want)
	}
	return false
}

// outcome records the command's outcome and reports whether it was accepted.
func (m *contentModel) outcome(t *rapid.T, what string, got, want error) bool {
	t.Helper()
	ok := wantError(t, what, got, want)
	if ok {
		m.cov.ran(what + ":ok")
	} else {
		m.cov.ran(what + ":refused")
	}
	return ok
}

// drawCompleteBody draws a valid body that also passes the publish gate.
func drawCompleteBody(t *rapid.T) Body {
	b := drawValidBody(t)
	b.Description = drawText(t, "description")
	b.PrimaryCategoryID = rapid.SampledFrom([]string{"cat-bottles", "cat-cups"}).Draw(t, "category")
	b.Media = append(b.Media[:0:0], Media{MediaID: "med-primary", URL: "https://static.example.invalid/p.jpg", AltText: "front", Role: RolePrimary})
	for i := range rapid.IntRange(0, 2).Draw(t, "gallery") {
		b.Media = append(b.Media, Media{MediaID: "med-g" + string(rune('a'+i)), URL: "http://static.example.invalid/g.png", AltText: "side", Role: RoleGallery})
	}
	return b
}

// ---- commands -----------------------------------------------------------------------------------

func (m *contentModel) create(t *rapid.T) {
	if m.state != StateRetired {
		return // one content per item: the use case refuses a second create before the domain runs
	}
	b, defect := drawBody(t)
	item := rapid.SampledFrom([]ItemStatus{ItemActive, ItemActive, ItemUnknown, ItemDiscontinued}).Draw(t, "item")
	m.doCreate(t, b, defect, item)
}

func (m *contentModel) doCreate(t *rapid.T, b Body, defect error, item ItemStatus) {
	want := defect
	switch item {
	case ItemUnknown:
		want = ErrUnknownCatalogItem
	case ItemDiscontinued:
		want = ErrItemDiscontinued
	}
	now := m.tick()
	c, err := Create(modelItem, b, item, tree, now)
	if !m.outcome(t, "create", err, want) {
		if c != nil {
			t.Fatalf("a refused Create returned content %+v", c.Snapshot())
		}
		return
	}
	m.begin(c, b, now)
}

func (m *contentModel) reviseDraft(t *rapid.T) {
	b, defect := drawBody(t)
	m.doReviseDraft(t, b, defect)
}

func (m *contentModel) doReviseDraft(t *rapid.T, b Body, defect error) {
	now := m.tick()
	want := defect
	switch m.state {
	case StateRetired:
		want = ErrContentRetired
	case StatePublished:
		want = shared.ErrIllegalTransition
	}
	if !m.outcome(t, "reviseDraft", m.c.ReviseDraft(b, tree, now), want) {
		return
	}
	m.body, m.rev = b, m.rev+1
	m.changed(now)
}

func (m *contentModel) reviseContent(t *rapid.T) {
	b, defect := drawBody(t)
	m.doReviseContent(t, b, defect)
}

func (m *contentModel) doReviseContent(t *rapid.T, b Body, defect error) {
	now := m.tick()
	want := defect
	switch {
	case m.state == StateRetired:
		want = ErrContentRetired
	case m.state == StateDraft:
		want = shared.ErrIllegalTransition
	case defect == nil && !modelComplete(b):
		want = ErrIncompleteContent
	}
	if !m.outcome(t, "reviseContent", m.c.ReviseContent(b, tree, now), want) {
		return
	}
	m.body, m.rev = b, m.rev+1
	m.changed(now)
}

func (m *contentModel) publishError(item ItemStatus, known bool) error {
	switch {
	case m.state == StateRetired:
		return ErrContentRetired
	case item == ItemUnknown:
		return ErrUnknownCatalogItem
	case item == ItemDiscontinued:
		return ErrItemDiscontinued
	case !modelComplete(m.body):
		return ErrIncompleteContent
	case !known:
		return ErrUnknownCategory
	}
	return nil
}

func (m *contentModel) publish(t *rapid.T) {
	item := rapid.SampledFrom([]ItemStatus{ItemUnknown, ItemActive, ItemActive, ItemDiscontinued}).Draw(t, "item")
	m.doPublish(t, item, rapid.Bool().Draw(t, "treeHasCategory"))
}

func (m *contentModel) doPublish(t *rapid.T, item ItemStatus, known bool) {
	var cs Categories = tree
	if !known {
		cs = cats{}
	}
	now := m.tick()
	events, err := m.c.Publish(item, cs, now)
	if !wantError(t, "Publish", err, m.publishError(item, known)) {
		m.cov.ran("publish:refused")
		wantNoEvents(t, "a refused Publish", events)
		return
	}
	if m.state == StatePublished && m.pubRev == m.rev {
		m.cov.ran("publish:noop")
		wantNoEvents(t, "publishing the published revision again", events)
		return
	}
	m.cov.ran("publish:ok")
	m.state, m.pubRev, m.pubAt = StatePublished, m.rev, instant(now)
	m.changed(now)
	m.wantPublished(t, events)
}

func wantNoEvents(t *rapid.T, what string, events []shared.Event) {
	t.Helper()
	if len(events) != 0 {
		t.Fatalf("%s raised %d events", what, len(events))
	}
}

func (m *contentModel) wantPublished(t *rapid.T, events []shared.Event) {
	t.Helper()
	if len(events) != 1 {
		t.Fatalf("Publish raised %d events, want 1", len(events))
	}
	e, ok := events[0].(ProductContentPublished)
	if !ok || e.Revision != m.rev || e.AggregateVersion() != m.version || e.SubjectID() != string(modelItem) ||
		e.CatalogItemID != modelItem || !e.OccurredAt().Equal(m.updatedAt) || e.EventName() != "ProductContentPublished" ||
		!bodyEqual(Body{Description: e.Description, Bullets: e.Bullets, Attributes: e.Attributes, Media: e.Media, PrimaryCategoryID: e.PrimaryCategoryID}, m.body) {
		t.Fatalf("event = %+v, model revision %d version %d body %+v", events[0], m.rev, m.version, m.body)
	}
	// The event is handed to the outbox: writing through it never reaches the aggregate.
	e.Media[0].URL = "https://mutated.example/after-publish"
	if len(e.Bullets) > 0 {
		e.Bullets[0] = "mutated after Publish"
	}
}

func (m *contentModel) retireWith(t *rapid.T, reason RetiredReason, now time.Time, events []shared.Event) {
	t.Helper()
	m.state, m.reason, m.retAt = StateRetired, reason, instant(now)
	m.changed(now)
	want := []shared.Event{ProductContentRetired{
		Header: shared.Header{Version: m.version, At: m.updatedAt}, CatalogItemID: modelItem, Revision: m.rev,
	}}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("retire events = %+v, want %+v", events, want)
	}
}

func (m *contentModel) retire(t *rapid.T) {
	now := m.tick()
	events, err := m.c.Retire(now)
	var want error
	if m.state != StatePublished {
		want = shared.ErrIllegalTransition
	}
	if !m.outcome(t, "retire", err, want) {
		wantNoEvents(t, "a refused Retire", events)
		return
	}
	m.retireWith(t, ReasonManual, now, events)
}

func (m *contentModel) discard(t *rapid.T) {
	now := m.tick()
	var want error
	if m.state != StateDraft {
		want = shared.ErrIllegalTransition
	}
	if !m.outcome(t, "discard", m.c.DiscardDraft(now), want) {
		return
	}
	m.state, m.reason, m.retAt = StateRetired, ReasonDiscarded, instant(now)
	m.changed(now)
}

func (m *contentModel) retireOnDiscontinue(t *rapid.T) {
	now := m.tick()
	events := m.c.RetireOnDiscontinue(now)
	m.cov.ran("discontinue:" + string(m.state))
	switch m.state {
	case StatePublished:
		m.retireWith(t, ReasonDiscontinued, now, events)
	case StateDraft:
		wantNoEvents(t, "a DRAFT retired silently but", events)
		m.state, m.reason, m.retAt = StateRetired, ReasonDiscontinued, instant(now)
		m.changed(now)
	default:
		wantNoEvents(t, "RETIRED content", events)
	}
}

func (m *contentModel) persist(*rapid.T) {
	m.c.MarkPersisted()
	m.loaded = m.version
	m.cov.ran("persist")
}

// advance runs the real next happy-path command for the current state through the same checked
// helpers: a DRAFT gets a complete body and is published, PUBLISHED content takes a complete
// revision (published again in half the draws), RETIRED content starts the next life. Without
// it most runs end in a terminal command before PUBLISHED is reached.
func (m *contentModel) advance(t *rapid.T) {
	switch m.state {
	case StateDraft:
		m.doReviseDraft(t, drawCompleteBody(t), nil)
		m.doPublish(t, ItemActive, true)
	case StatePublished:
		m.doReviseContent(t, drawCompleteBody(t), nil)
		if rapid.Bool().Draw(t, "republish") {
			m.doPublish(t, ItemActive, true)
		}
	default:
		m.doCreate(t, drawCompleteBody(t), nil, ItemActive)
	}
}

// ---- invariant ------------------------------------------------------------------------------------

type contentView struct {
	ID                                   ID
	State                                State
	Reason                               RetiredReason
	Rev, PubRev                          int
	Version, Loaded                      int64
	Created, Updated, Published, Retired time.Time
}

func viewOfContent(c *ProductContent) contentView {
	return contentView{c.ID(), c.State(), c.RetiredReason(), c.Revision(), c.PublishedRevision(), c.Version(), c.LoadedVersion(),
		c.CreatedAt(), c.UpdatedAt(), c.PublishedAt(), c.RetiredAt()}
}

func (m *contentModel) view() contentView {
	return contentView{modelItem, m.state, m.reason, m.rev, m.pubRev, m.version, m.loaded, m.createdAt, m.updatedAt, m.pubAt, m.retAt}
}

func (m *contentModel) check(t *rapid.T) {
	m.checkAliasing()
	if got, want := viewOfContent(m.c), m.view(); got != want {
		t.Fatalf("content = %+v\nmodel   = %+v", got, want)
	}
	if !bodyEqual(m.c.Body(), m.body) {
		t.Fatalf("body = %+v, model %+v", m.c.Body(), m.body)
	}
	if m.state == StatePublished && !modelComplete(m.body) {
		t.Fatalf("PUBLISHED content is incomplete: %+v", m.body)
	}
	if m.pubRev > m.rev || m.state == StateDraft && (m.pubRev != 0 || m.reason != "") || m.state == StateRetired && !m.reason.Valid() {
		t.Fatalf("revision %d published %d in %s/%q", m.rev, m.pubRev, m.state, m.reason)
	}
	m.checkRestore(t)
	m.reach()
}

// checkAliasing writes through every slice a getter or the snapshot hands out; check then
// proves the aggregate kept its own copy.
func (m *contentModel) checkAliasing() {
	b := m.c.Body()
	s := m.c.Snapshot()
	for _, body := range []*Body{&b, &s.Body} {
		if len(body.Bullets) > 0 {
			body.Bullets[0] = "mutated through a copy"
		}
		if len(body.Attributes) > 0 {
			body.Attributes[0].Value = "mutated through a copy"
		}
		if len(body.Media) > 0 {
			body.Media[0].URL = "https://mutated.example/copy"
		}
	}
}

// checkRestore: the stored row restores to the same content, also when its instants come back
// in another zone, and the restored aggregate does not share the row's slices.
func (m *contentModel) checkRestore(t *rapid.T) {
	want := m.c.Snapshot()
	zone := time.FixedZone("UTC-3", -3*60*60)
	row := m.c.Snapshot()
	row.CreatedAt, row.UpdatedAt = row.CreatedAt.In(zone), row.UpdatedAt.In(zone)
	if !row.PublishedAt.IsZero() {
		row.PublishedAt = row.PublishedAt.In(zone)
	}
	if !row.RetiredAt.IsZero() {
		row.RetiredAt = row.RetiredAt.In(zone)
	}
	back, err := Restore(row)
	if err != nil {
		t.Fatalf("the stored row does not restore: %v", err)
	}
	if len(row.Body.Bullets) > 0 {
		row.Body.Bullets[0] = "mutated after Restore"
	}
	if len(row.Body.Media) > 0 {
		row.Body.Media[0].AltText = "mutated after Restore"
	}
	if got := back.Snapshot(); !reflect.DeepEqual(got, want) || back.LoadedVersion() != m.version {
		t.Fatalf("restored %+v (loaded %d)\nwant     %+v", got, back.LoadedVersion(), want)
	}
}

func (m *contentModel) reach() {
	switch {
	case m.state == StateRetired:
		m.cov.reached("RETIRED:" + string(m.reason))
		if m.pubRev > 0 {
			m.cov.reached("RETIRED after publication")
		}
	case m.state == StatePublished && m.pubRev < m.rev:
		m.cov.reached("PUBLISHED with a pending revision")
	case m.state == StatePublished:
		m.cov.reached("PUBLISHED")
	case m.rev > 1:
		m.cov.reached("DRAFT revised")
	}
}

func runContentModel(t *testing.T, cov *modelCoverage) {
	rapid.Check(t, func(t *rapid.T) {
		start := drawValidBody(t)
		c, err := Create(modelItem, start, ItemActive, tree, t0)
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		m := &contentModel{cov: cov, clock: t0}
		m.begin(c, start, t0)
		t.Repeat(map[string]func(*rapid.T){
			"create": m.create, "reviseDraft": m.reviseDraft, "reviseContent": m.reviseContent, "publish": m.publish,
			"retire": m.retire, "discard": m.discard, "retireOnDiscontinue": m.retireOnDiscontinue, "persist": m.persist,
			"advance": m.advance, "advance again": m.advance, "publish again": m.publish, "": m.check,
		})
	})
}

// TestProductContentLifecycleModelProp: random create, revise, publish, retire, discard and
// retire-on-discontinue commands (legal and illegal for the current state) keep the aggregate equal
// to its lifecycle model; a refused command changes nothing and raises no event; every raised event
// is exactly the one the model predicts; the snapshot restores (also re-zoned) and no getter,
// snapshot or event shares the aggregate's slices.
func TestProductContentLifecycleModelProp(t *testing.T) { runContentModel(t, nil) }

// TestProductContentLifecycleModelPropCoverage: the generators of the lifecycle model reach every
// command outcome and every non-initial state at rapid's default 100 checks (gremlins runs without
// -rapid.checks), so the property above never passes vacuously.
func TestProductContentLifecycleModelPropCoverage(t *testing.T) {
	cov := newModelCoverage()
	runContentModel(t, cov)
	outcomes := []string{"persist", "publish:ok", "publish:noop", "publish:refused",
		"discontinue:PUBLISHED", "discontinue:DRAFT", "discontinue:RETIRED"}
	for _, cmd := range []string{"create", "reviseDraft", "reviseContent", "retire", "discard"} {
		outcomes = append(outcomes, cmd+":ok", cmd+":refused")
	}
	slices.Sort(outcomes)
	cov.require(t, outcomes, []string{"DRAFT revised", "PUBLISHED", "PUBLISHED with a pending revision",
		"RETIRED:MANUAL", "RETIRED:DISCARDED", "RETIRED:DISCONTINUED", "RETIRED after publication"})
}
