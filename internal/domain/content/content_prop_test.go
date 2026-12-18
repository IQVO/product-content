package content

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/IQVO/product-content/internal/domain/shared"
)

// ---- generators -----------------------------------------------------------------------------

func drawText(t *rapid.T, label string) string {
	return rapid.StringMatching(`[A-Za-z0-9]( ?[A-Za-z0-9]){0,30}`).Draw(t, label)
}

// drawValidBody draws a body that every revise accepts: bounded collections, trimmed text,
// unique media ids, absolute http(s) urls, known roles and a category of the fixture tree or none.
func drawValidBody(t *rapid.T) Body {
	b := Body{PrimaryCategoryID: rapid.SampledFrom([]string{"", "cat-bottles", "cat-cups"}).Draw(t, "category")}
	if rapid.Bool().Draw(t, "hasDescription") {
		b.Description = drawText(t, "description")
	}
	b.Bullets = rapid.SliceOfN(rapid.Custom(func(t *rapid.T) string { return drawText(t, "bullet") }), 0, MaxBullets).Draw(t, "bullets")
	for range rapid.IntRange(0, 3).Draw(t, "attributes") {
		a := Attribute{Name: drawText(t, "name"), Value: drawText(t, "value")}
		if rapid.Bool().Draw(t, "hasUnit") {
			a.Unit = rapid.StringMatching(`[a-z]{1,5}`).Draw(t, "unit")
		}
		b.Attributes = append(b.Attributes, a)
	}
	for i := range rapid.IntRange(0, 3).Draw(t, "media") {
		b.Media = append(b.Media, Media{
			MediaID: "med-" + string(rune('a'+i)), URL: rapid.SampledFrom([]string{"https://static.example.invalid/a.jpg", "http://static.example.invalid/b.png"}).Draw(t, "url"),
			AltText: drawText(t, "alt"), Role: rapid.SampledFrom([]Role{RolePrimary, RoleGallery}).Draw(t, "role"),
		})
	}
	return b
}

// bodyDefects maps one injected defect to the error a revise must answer. Collection bounds are
// checked first, then the fields, then the category against the tree.
var bodyDefects = map[string]struct {
	inject func(*Body)
	want   error
}{
	"too many bullets": {func(b *Body) { b.Bullets = slices.Repeat([]string{"b"}, MaxBullets+1) }, ErrTooManyBullets},
	"too many attributes": {func(b *Body) {
		b.Attributes = slices.Repeat([]Attribute{{Name: "n", Value: "v"}}, MaxAttributes+1)
	}, ErrTooManyAttributes},
	"too many media": {func(b *Body) {
		b.Media = nil
		for i := range MaxMedia + 1 {
			b.Media = append(b.Media, Media{MediaID: "m" + string(rune('a'+i)), URL: "https://x.example/a", AltText: "a", Role: RoleGallery})
		}
	}, ErrTooManyMedia},
	"blank bullet":       {func(b *Body) { b.Bullets = []string{"ok", " "} }, shared.ErrValidation},
	"padded description": {func(b *Body) { b.Description = " padded" }, shared.ErrValidation},
	"long description":   {func(b *Body) { b.Description = strings.Repeat("x", MaxDescription+1) }, shared.ErrValidation},
	"control in bullet":  {func(b *Body) { b.Bullets = []string{"a\x07b"} }, shared.ErrValidation},
	"long unit": {func(b *Body) {
		b.Attributes = []Attribute{{Name: "n", Value: "v", Unit: strings.Repeat("u", MaxAttrUnit+1)}}
	}, shared.ErrValidation},
	"duplicate media id": {func(b *Body) {
		m := Media{MediaID: "med-1", URL: "https://x.example/a", AltText: "a", Role: RoleGallery}
		b.Media = []Media{m, m}
	}, shared.ErrValidation},
	"relative url": {func(b *Body) {
		b.Media = []Media{{MediaID: "med-1", URL: "/img/a.jpg", AltText: "a", Role: RoleGallery}}
	}, shared.ErrValidation},
	"ftp url": {func(b *Body) {
		b.Media = []Media{{MediaID: "med-1", URL: "ftp://x.example/a", AltText: "a", Role: RoleGallery}}
	}, shared.ErrValidation},
	"unknown role": {func(b *Body) {
		b.Media = []Media{{MediaID: "med-1", URL: "https://x.example/a", AltText: "a", Role: "HERO"}}
	}, shared.ErrValidation},
	"malformed category id": {func(b *Body) { b.PrimaryCategoryID = "bad id!" }, shared.ErrValidation},
	"unknown category":      {func(b *Body) { b.PrimaryCategoryID = "cat-nope" }, ErrUnknownCategory},
}

// drawBody returns a body and the error a revise must answer for it (nil when valid).
func drawBody(t *rapid.T) (Body, error) {
	b := drawValidBody(t)
	if rapid.IntRange(0, 3).Draw(t, "defective") != 0 {
		return b, nil
	}
	names := make([]string, 0, len(bodyDefects))
	for name := range bodyDefects {
		names = append(names, name)
	}
	slices.Sort(names)
	d := bodyDefects[rapid.SampledFrom(names).Draw(t, "defect")]
	d.inject(&b)
	return b, d.want
}

func modelComplete(b Body) bool {
	primary := 0
	for _, m := range b.Media {
		if m.Role == RolePrimary {
			primary++
		}
	}
	return b.Description != "" && b.PrimaryCategoryID != "" && primary == 1
}

func bodyEqual(a, b Body) bool {
	return a.Description == b.Description && a.PrimaryCategoryID == b.PrimaryCategoryID &&
		slices.Equal(a.Bullets, b.Bullets) && slices.Equal(a.Attributes, b.Attributes) && slices.Equal(a.Media, b.Media)
}

// ---- the lifecycle model ----------------------------------------------------------------------

// contentModel mirrors the documented lifecycle of ADR 0002: DRAFT -> PUBLISHED -> RETIRED, a
// revision per revise, the published revision per publication, a version bump per change, and
// refused commands changing nothing.
type contentModel struct {
	c         *ProductContent
	state     State
	reason    RetiredReason
	body      Body
	rev       int
	pubRev    int
	version   int64
	loaded    int64
	updatedAt time.Time
	pubAt     time.Time
	retAt     time.Time
	clock     time.Time
}

func (m *contentModel) tick() time.Time {
	m.clock = m.clock.Add(time.Minute)
	return m.clock
}

func (m *contentModel) changed(now time.Time) {
	m.version++
	m.updatedAt = shared.UTC(now)
}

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

func (m *contentModel) reviseDraft(t *rapid.T) {
	b, defect := drawBody(t)
	now := m.tick()
	want := defect
	switch m.state {
	case StateRetired:
		want = ErrContentRetired
	case StatePublished:
		want = shared.ErrIllegalTransition
	}
	if !wantError(t, "ReviseDraft", m.c.ReviseDraft(b, tree, now), want) {
		return
	}
	m.body, m.rev = b, m.rev+1
	m.changed(now)
}

func (m *contentModel) reviseContent(t *rapid.T) {
	b, defect := drawBody(t)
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
	if !wantError(t, "ReviseContent", m.c.ReviseContent(b, tree, now), want) {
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
	known := rapid.Bool().Draw(t, "treeHasCategory")
	var cs Categories = tree
	if !known {
		cs = cats{}
	}
	now := m.tick()
	events, err := m.c.Publish(item, cs, now)
	if !wantError(t, "Publish", err, m.publishError(item, known)) {
		if len(events) != 0 {
			t.Fatalf("a refused Publish raised %d events", len(events))
		}
		return
	}
	if m.state == StatePublished && m.pubRev == m.rev {
		if len(events) != 0 {
			t.Fatalf("publishing the published revision again raised %d events", len(events))
		}
		return
	}
	m.state, m.pubRev, m.pubAt = StatePublished, m.rev, shared.UTC(now)
	m.changed(now)
	m.wantPublished(t, events)
}

func (m *contentModel) wantPublished(t *rapid.T, events []shared.Event) {
	if len(events) != 1 {
		t.Fatalf("Publish raised %d events, want 1", len(events))
	}
	e, ok := events[0].(ProductContentPublished)
	if !ok || e.Revision != m.rev || e.AggregateVersion() != m.version || e.SubjectID() != "item-1" || e.OccurredAt() != m.updatedAt ||
		e.Description != m.body.Description || e.PrimaryCategoryID != m.body.PrimaryCategoryID ||
		!slices.Equal(e.Bullets, m.body.Bullets) || !slices.Equal(e.Attributes, m.body.Attributes) || !slices.Equal(e.Media, m.body.Media) {
		t.Fatalf("event = %+v, model revision %d version %d body %+v", events[0], m.rev, m.version, m.body)
	}
}

func (m *contentModel) retireWith(t *rapid.T, reason RetiredReason, now time.Time, events []shared.Event) {
	m.state, m.reason, m.retAt = StateRetired, reason, shared.UTC(now)
	m.changed(now)
	if len(events) != 1 {
		t.Fatalf("retiring PUBLISHED content raised %d events, want 1", len(events))
	}
	e, ok := events[0].(ProductContentRetired)
	if !ok || e.Revision != m.rev || e.AggregateVersion() != m.version || e.SubjectID() != "item-1" {
		t.Fatalf("event = %+v, model revision %d version %d", events[0], m.rev, m.version)
	}
}

func (m *contentModel) retire(t *rapid.T) {
	now := m.tick()
	events, err := m.c.Retire(now)
	var want error
	if m.state != StatePublished {
		want = shared.ErrIllegalTransition
	}
	if !wantError(t, "Retire", err, want) {
		if len(events) != 0 {
			t.Fatalf("a refused Retire raised %d events", len(events))
		}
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
	if !wantError(t, "DiscardDraft", m.c.DiscardDraft(now), want) {
		return
	}
	m.state, m.reason, m.retAt = StateRetired, ReasonDiscarded, shared.UTC(now)
	m.changed(now)
}

func (m *contentModel) retireOnDiscontinue(t *rapid.T) {
	now := m.tick()
	events := m.c.RetireOnDiscontinue(now)
	switch m.state {
	case StatePublished:
		m.retireWith(t, ReasonDiscontinued, now, events)
	case StateDraft:
		if len(events) != 0 {
			t.Fatalf("a DRAFT retired silently but raised %d events", len(events))
		}
		m.state, m.reason, m.retAt = StateRetired, ReasonDiscontinued, shared.UTC(now)
		m.changed(now)
	default:
		if len(events) != 0 {
			t.Fatalf("RETIRED content raised %d events", len(events))
		}
	}
}

func (m *contentModel) persist(*rapid.T) {
	m.c.MarkPersisted()
	m.loaded = m.version
}

func (m *contentModel) check(t *rapid.T) {
	c := m.c
	if c.State() != m.state || c.RetiredReason() != m.reason || c.Revision() != m.rev || c.PublishedRevision() != m.pubRev ||
		c.Version() != m.version || c.LoadedVersion() != m.loaded {
		t.Fatalf("state %s/%q rev %d pub %d version %d loaded %d, model %s/%q rev %d pub %d version %d loaded %d",
			c.State(), c.RetiredReason(), c.Revision(), c.PublishedRevision(), c.Version(), c.LoadedVersion(),
			m.state, m.reason, m.rev, m.pubRev, m.version, m.loaded)
	}
	if !bodyEqual(c.Body(), m.body) {
		t.Fatalf("body = %+v, model %+v", c.Body(), m.body)
	}
	if !c.UpdatedAt().Equal(m.updatedAt) || !c.PublishedAt().Equal(m.pubAt) || !c.RetiredAt().Equal(m.retAt) {
		t.Fatalf("updated %v published %v retired %v, model %v %v %v", c.UpdatedAt(), c.PublishedAt(), c.RetiredAt(), m.updatedAt, m.pubAt, m.retAt)
	}
	if m.state == StatePublished && !modelComplete(m.body) {
		t.Fatalf("PUBLISHED content is incomplete: %+v", m.body)
	}
	back, err := Restore(c.Snapshot())
	if err != nil || !reflect.DeepEqual(back.Snapshot(), c.Snapshot()) {
		t.Fatalf("the stored row does not restore: %v", err)
	}
}

// TestProductContentLifecycleModelProp: random revise, publish, retire, discard and
// retire-on-discontinue commands keep the aggregate equal to its lifecycle model; a refused
// command changes nothing and raises no event; the snapshot always restores.
func TestProductContentLifecycleModelProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		start := drawValidBody(t)
		c, err := Create("item-1", start, ItemActive, tree, t0)
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		m := &contentModel{
			c: c, state: StateDraft, body: start, rev: 1, version: 1,
			updatedAt: shared.UTC(t0), clock: t0,
		}
		t.Repeat(map[string]func(*rapid.T){
			"reviseDraft": m.reviseDraft, "reviseContent": m.reviseContent, "publish": m.publish, "publish again": m.publish,
			"retire": m.retire, "discard": m.discard, "retireOnDiscontinue": m.retireOnDiscontinue, "persist": m.persist,
			"": m.check,
		})
	})
}

// TestCreateProp: Create answers the first failing rule (id, item, then the body) and otherwise
// returns DRAFT content at revision 1 and version 1 holding a copy of the body.
func TestCreateProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		b, defect := drawBody(t)
		id := ID(rapid.SampledFrom([]string{"item-1", "", "bad id", strings.Repeat("a", shared.MaxID+1)}).Draw(t, "id"))
		item := rapid.SampledFrom([]ItemStatus{ItemUnknown, ItemActive, ItemDiscontinued}).Draw(t, "item")
		want := defect
		switch {
		case !shared.ValidID(string(id)):
			want = shared.ErrValidation
		case item == ItemUnknown:
			want = ErrUnknownCatalogItem
		case item == ItemDiscontinued:
			want = ErrItemDiscontinued
		}
		c, err := Create(id, b, item, tree, t0)
		if !wantError(t, "Create", err, want) {
			if c != nil {
				t.Fatalf("a refused Create returned content %+v", c)
			}
			return
		}
		if c.State() != StateDraft || c.Revision() != 1 || c.Version() != 1 || c.LoadedVersion() != 0 || c.PublishedRevision() != 0 || !bodyEqual(c.Body(), b) {
			t.Fatalf("created content = %+v", c.Snapshot())
		}
		if len(b.Bullets) > 0 {
			b.Bullets[0] = "mutated after Create"
			if c.Body().Bullets[0] == "mutated after Create" {
				t.Fatal("the aggregate shares the caller's slice")
			}
		}
	})
}

// TestValidURLProp: an absolute http(s) URL with a host, no padding and at most MaxURL bytes is
// valid; a relative one, another scheme, padding or an over-long URL is not.
func TestValidURLProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		host := rapid.StringMatching(`[a-z]{1,10}(\.[a-z]{2,6}){1,2}`).Draw(t, "host")
		path := rapid.StringMatching(`(/[a-z0-9]{1,8}){0,3}`).Draw(t, "path")
		scheme := rapid.SampledFrom([]string{"http", "https"}).Draw(t, "scheme")
		good := scheme + "://" + host + path
		if !validURL(good) {
			t.Fatalf("validURL(%q) = false", good)
		}
		for _, bad := range []string{
			"ftp://" + host + path, "//" + host + path, host + path, path, " " + good, good + " ", "",
			good + "/" + strings.Repeat("a", MaxURL), scheme + "://",
		} {
			if validURL(bad) {
				t.Fatalf("validURL(%q) = true", bad)
			}
		}
	})
}
