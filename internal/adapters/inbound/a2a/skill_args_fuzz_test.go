package a2a

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// fuzzSkills is the read-only agent over one seeded item ("item-1") and an empty category tree.
func fuzzSkills(t *testing.T) Deps {
	t.Helper()
	h := newHarness(t)
	h.draft("item-1", h.category("", "Bottles"))
	return h.a2aDeps()
}

// FuzzGetProductContentArgs: whatever the agent sends as the skill's arguments never panics the
// skill, never reaches an internal error (the fakes cannot fail), and an answer exists only for the
// one stored item: a blank id is invalid-argument, an over-long or NUL id is not-found.
func FuzzGetProductContentArgs(f *testing.F) {
	for _, s := range []string{
		``, `{}`, `{"catalogItemId":"item-1"}`, `{"catalogItemId":"item-2"}`, `{"catalogItemId":" "}`,
		`{"catalogItemId":"item\u00001"}`, `{"catalogItemId":1}`, `{"catalogItemId":"item-1","x":1}`, `{"CATALOGITEMID":"item-1"}`,
		`null`, `[]`, `{"catalogItemId":"item-1"}}`,
	} {
		f.Add([]byte(s))
	}
	f.Add([]byte(`{"catalogItemId":"` + strings.Repeat("x", maxIDLength+1) + `"}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		res, p := fuzzSkills(t).getProductContent(context.Background(), raw)
		if p != nil {
			if p.Status != http.StatusBadRequest && p.Status != http.StatusNotFound {
				t.Fatalf("args %q: problem %+v, want a 400 or 404", raw, p)
			}
			wantGuard(t, raw, p)
			return
		}
		pc := res.dto.ProductContent
		if res.dto.CategoryTree != nil || pc == nil || pc.CatalogItemID != "item-1" {
			t.Fatalf("args %q answered %+v, want the content of item-1 only", raw, res.dto)
		}
		var args getProductContentArgs
		if err := decodeStrict(raw, &args); err != nil || args.CatalogItemID != "item-1" {
			t.Fatalf("args %q answered but decode says %+v (%v)", raw, args, err)
		}
	})
}

// FuzzListCategoriesArgs: list_categories takes no arguments, so it answers exactly when the
// arguments are absent or one JSON value that holds no field.
func FuzzListCategoriesArgs(f *testing.F) {
	for _, s := range []string{``, `{}`, ` `, `null`, `{"a":1}`, `[]`, `{}}`, `{} {}`, "\f"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		res, p := fuzzSkills(t).listCategories(context.Background(), raw)
		var empty struct{}
		dec := json.NewDecoder(bytes.NewReader(bytes.TrimSpace(raw)))
		dec.DisallowUnknownFields()
		strictOK := len(bytes.TrimSpace(raw)) == 0 || (dec.Decode(&empty) == nil && !dec.More() && json.Valid(raw))
		if strictOK != (p == nil) {
			t.Fatalf("args %q: problem %+v, strict-decodable %v", raw, p, strictOK)
		}
		if p == nil && (res.dto.CategoryTree == nil || len(res.dto.CategoryTree.Categories) != 1) {
			t.Fatalf("args %q answered %+v, want the one seeded category", raw, res.dto)
		}
		if p != nil && p.Status != http.StatusBadRequest {
			t.Fatalf("args %q: problem %+v, want 400", raw, p)
		}
	})
}

// wantGuard: when the arguments decode, an id that is blank is the invalid-argument problem and
// one that can never name a resource (over 128 bytes, or a NUL) is the guard's not-found answer,
// which is given before the repository is reached.
func wantGuard(t *testing.T, raw []byte, p *problem) {
	t.Helper()
	var args getProductContentArgs
	if decodeStrict(raw, &args) != nil {
		return
	}
	id := args.CatalogItemID
	switch {
	case strings.TrimSpace(id) == "":
		if p.Type != problemBase+slugInvalidArgument {
			t.Fatalf("blank id %q answered %+v", id, p)
		}
	case len(id) > maxIDLength || strings.ContainsRune(id, 0):
		if p.Type != problemBase+slugNotFound || p.Detail != "no product content matches the catalogItemId" {
			t.Fatalf("unnameable id %q answered %+v, want the guard's not-found", id, p)
		}
	}
}
