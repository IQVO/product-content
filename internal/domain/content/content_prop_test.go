package content

import (
	"slices"
	"strings"
	"testing"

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
