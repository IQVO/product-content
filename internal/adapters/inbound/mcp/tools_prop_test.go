package mcp

import (
	"context"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/IQVO/product-content/internal/adapters/outbound/memory"
	"github.com/IQVO/product-content/internal/application/usecases"
	"github.com/IQVO/product-content/internal/domain/content"
)

var fuzzNow = time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)

// TestCheckItemIDClassifiesProp: a blank id is invalid-argument, one over 128 bytes or carrying a
// NUL is not-found, every other id passes. The ids are built per class, not derived from the rule.
func TestCheckItemIDClassifiesProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		switch rapid.IntRange(0, 3).Draw(t, "class") {
		case 0:
			blank := rapid.StringOfN(rapid.SampledFrom([]rune{' ', '\t', '\n', '\r'}), 0, 6, -1).Draw(t, "blank")
			wantToolError(t, checkItemID(blank), "invalid-argument")
		case 1:
			id := strings.Repeat("a", maxIDLength+rapid.IntRange(1, 40).Draw(t, "extra"))
			wantToolError(t, checkItemID(id), "not-found")
		case 2:
			pre := rapid.StringN(0, 20, -1).Draw(t, "pre")
			post := rapid.StringN(0, 20, -1).Draw(t, "post")
			wantToolError(t, checkItemID(pre+"x\x00"+post), "not-found")
		default:
			id := rapid.StringMatching(`[A-Za-z0-9][A-Za-z0-9._:-]{0,20}`).Draw(t, "id")
			if rapid.Bool().Draw(t, "atTheLimit") {
				id += strings.Repeat("z", maxIDLength-len(id))
			}
			if err := checkItemID(id); err != nil {
				t.Fatalf("checkItemID(%q) = %v, want nil", id, err)
			}
		}
	})
}

func wantToolError(t *rapid.T, err error, slug string) {
	t.Helper()
	if err == nil || !strings.HasPrefix(err.Error(), slug+": ") {
		t.Fatalf("error = %v, want slug %q", err, slug)
	}
}

// FuzzGetProductContentTool: any catalogItemId never panics the tool; it answers only for the one
// stored item, and every refusal is a typed tool error (invalid-argument or not-found), never an
// internal one.
func FuzzGetProductContentTool(f *testing.F) {
	for _, s := range []string{"item-1", "item-2", "", " ", "item\x00-1", strings.Repeat("x", maxIDLength+1), "ITEM-1", "item-1 "} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, id string) {
		clock := memory.NewClock(fuzzNow)
		s := memory.NewStore(clock)
		deps := usecases.Deps{
			Contents: s.Contents(), Categories: s.Categories(), Items: s.Items(), Inbox: s.Inbox(), Outbox: s.Outbox(),
			UoW: s.UnitOfWork(), Clock: clock, IDs: &memory.SequentialIDs{},
		}
		ctx := context.Background()
		meta := usecases.Meta{EventID: "ev-1", Type: "type.A", At: fuzzNow}
		if err := (usecases.Consumer{Deps: deps}).ApplyCatalogItemCreated(ctx, meta, usecases.CatalogItemCreated{CatalogItemID: "item-1"}); err != nil {
			t.Fatal(err)
		}
		if _, err := (usecases.CreateProductContent{Deps: deps}).Execute(ctx, usecases.ContentInput{CatalogItemID: content.ID("item-1")}); err != nil {
			t.Fatal(err)
		}
		d := Deps{GetProductContent: &usecases.GetProductContent{Deps: deps}, ListCategories: &usecases.ListCategories{Deps: deps}}
		view, err := d.getProductContent(ctx, catalogItemInput{CatalogItemID: id})
		if err == nil {
			if id != "item-1" || view.CatalogItemID != "item-1" {
				t.Fatalf("id %q answered %+v", id, view)
			}
			return
		}
		if !strings.HasPrefix(err.Error(), "invalid-argument: ") && !strings.HasPrefix(err.Error(), "not-found: ") {
			t.Fatalf("id %q: error %q is neither invalid-argument nor not-found", id, err)
		}
	})
}
