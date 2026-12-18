package content

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/IQVO/product-content/internal/domain/shared"
)

// FuzzRestoreContent: any snapshot either restores to content that keeps the stored-row rules
// (PUBLISHED is complete and published, only RETIRED has a reason and a retirement instant, the
// published revision never passes the revision) and restores again to itself, or is refused as an
// invalid snapshot. A restored aggregate takes every command without panicking.
func FuzzRestoreContent(f *testing.F) {
	f.Add(uint8(0), uint8(0), int8(1), int8(0), int8(1), false, false, "text", "cat-bottles", true)
	f.Add(uint8(1), uint8(0), int8(2), int8(1), int8(3), true, false, "text", "cat-bottles", true)
	f.Add(uint8(2), uint8(1), int8(1), int8(1), int8(2), true, true, "text", "", false)
	f.Add(uint8(2), uint8(2), int8(1), int8(0), int8(2), false, true, "", "cat-cups", true)
	f.Add(uint8(0), uint8(0), int8(1), int8(2), int8(1), true, false, "text", "cat-bottles", true)
	f.Add(uint8(1), uint8(0), int8(2), int8(1), int8(3), true, false, "text", "cat-bottles", false)
	f.Add(uint8(1), uint8(0), int8(1), int8(2), int8(3), true, false, "text", "cat-bottles", true)
	f.Add(uint8(9), uint8(9), int8(-1), int8(-1), int8(0), true, true, " ", "bad id", false)
	f.Fuzz(func(t *testing.T, state, reason uint8, rev, pubRev, version int8, hasPub, hasRet bool, desc, category string, primary bool) {
		states := []State{StateDraft, StatePublished, StateRetired, "BOGUS"}
		reasons := []RetiredReason{"", ReasonManual, ReasonDiscarded, ReasonDiscontinued, "BOGUS"}
		s := Snapshot{
			ID: "item-1", State: states[int(state)%len(states)], RetiredReason: reasons[int(reason)%len(reasons)],
			Body:     Body{Description: desc, PrimaryCategoryID: category},
			Revision: int(rev), PublishedRevision: int(pubRev), Version: int64(version), CreatedAt: t0, UpdatedAt: t1,
		}
		role := RoleGallery
		if primary {
			role = RolePrimary
		}
		s.Body.Media = []Media{{MediaID: "med-1", URL: "https://x.example/a", AltText: "a", Role: role}}
		if hasPub {
			s.PublishedAt = t1
		}
		if hasRet {
			s.RetiredAt = t2
		}
		c, err := Restore(s)
		if err != nil {
			if !errors.Is(err, shared.ErrInvalidSnapshot) {
				t.Fatalf("Restore error %v does not wrap ErrInvalidSnapshot", err)
			}
			return
		}
		checkRestored(t, c)
	})
}

// checkRestored asserts the stored-row rules on content that Restore accepted, that the restore is
// stable, and that every command runs on it.
func checkRestored(t *testing.T, c *ProductContent) {
	t.Helper()
	if c.Revision() < 1 || c.Version() < 1 || c.PublishedRevision() < 0 || c.PublishedRevision() > c.Revision() || c.LoadedVersion() != c.Version() ||
		!retirementConsistent(c) || (c.PublishedRevision() > 0) == c.PublishedAt().IsZero() {
		t.Fatalf("restored an inconsistent row: %+v", c.Snapshot())
	}
	published := c.State() == StatePublished
	if published && (!complete(c.Body()) || c.PublishedRevision() < 1) || c.State() == StateDraft && c.PublishedRevision() != 0 {
		t.Fatalf("restored a %s row that breaks its lifecycle rules: %+v", c.State(), c.Snapshot())
	}
	back, err := Restore(c.Snapshot())
	if err != nil || !reflect.DeepEqual(back.Snapshot(), c.Snapshot()) {
		t.Fatalf("restore is not stable: %v", err)
	}
	checkCommandsRun(t, c)
}

// retirementConsistent: only RETIRED content has a reason and a retirement instant.
func retirementConsistent(c *ProductContent) bool {
	retired := c.State() == StateRetired
	return (c.RetiredReason() != "") == retired && c.RetiredAt().IsZero() != retired
}

// checkCommandsRun runs every command on restored content: none panics and the policy retires it.
func checkCommandsRun(t *testing.T, c *ProductContent) {
	t.Helper()
	_ = c.ReviseDraft(Body{}, tree, t2)
	_ = c.ReviseContent(completeBody(), tree, t2)
	_, _ = c.Publish(ItemActive, tree, t2)
	c.RetireOnDiscontinue(t2)
	if c.State() != StateRetired {
		t.Fatalf("RetireOnDiscontinue left the content %s", c.State())
	}
}

// FuzzValidURL: whatever the string, validURL never panics, and a URL it accepts is padding-free,
// within MaxURL bytes, and an absolute http or https URL with a host.
func FuzzValidURL(f *testing.F) {
	for _, s := range []string{"https://a.example/x", "http://a", "ftp://a/b", "//a/b", "/a", "", " https://a", "https://", "https://a b", "HTTP://A", "https://a/" + strings.Repeat("x", MaxURL)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if !validURL(s) {
			return
		}
		lower := strings.ToLower(s)
		if len(s) > MaxURL || s != strings.TrimSpace(s) || (!strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://")) || len(s) <= len("http://") {
			t.Fatalf("validURL accepted %q", s)
		}
	})
}
