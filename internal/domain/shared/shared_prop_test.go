package shared

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"pgregory.net/rapid"
)

// TestValidIDProp: 1..MaxID characters from A-Z a-z 0-9 . _ : - starting with a letter or digit are
// valid; empty, over-long, a leading separator, or any other character (space, slash, non-ASCII,
// control) is not.
func TestValidIDProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		id := rapid.StringMatching(`[A-Za-z0-9][A-Za-z0-9._:-]{0,63}`).Draw(t, "id")
		if !ValidID(id) {
			t.Fatalf("ValidID(%q) = false", id)
		}
		stray := rapid.SampledFrom([]string{" ", "/", "é", "\x00", "\n", "\x7f", "+", "日"}).Draw(t, "stray")
		at := rapid.IntRange(0, len(id)).Draw(t, "at")
		for _, bad := range []string{
			"", id + strings.Repeat("a", MaxID), id[:at] + stray + id[at:], "." + id, "-" + id, "_" + id, ":" + id,
		} {
			if ValidID(bad) {
				t.Fatalf("ValidID(%q) = true", bad)
			}
		}
	})
}

// TestValidTextNProp: trimmed, non-blank text without control characters is valid up to the limit
// counted in characters (not bytes); padding, blank, a control character or one character over is not.
func TestValidTextNProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		limit := rapid.IntRange(1, 30).Draw(t, "limit")
		runes := rapid.SliceOfN(rapid.SampledFrom([]rune("aZ09 .é日🙂")), 1, limit).Draw(t, "runes")
		s := strings.Trim(string(runes), " ")
		if s == "" {
			t.Skip()
		}
		if !ValidTextN(s, limit) {
			t.Fatalf("ValidTextN(%q, %d) = false (%d characters, %d bytes)", s, limit, utf8.RuneCountInString(s), len(s))
		}
		if ValidTextN(s+strings.Repeat("a", limit), limit) {
			t.Fatalf("ValidTextN accepted more than %d characters", limit)
		}
		ctl := rapid.SampledFrom([]string{"\x00", "\x1f", "\n", "\t", "\x7f"}).Draw(t, "ctl")
		for _, bad := range []string{"", " ", " " + s, s + " ", s + ctl, ctl + s, s + ctl + s} {
			if ValidTextN(bad, limit+2*len(s)+2) {
				t.Fatalf("ValidTextN(%q) = true", bad)
			}
		}
	})
}

// TestUTCProp: UTC keeps the instant to the microsecond, is idempotent, always answers in UTC and
// keeps the zero time zero.
func TestUTCProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		at := time.Unix(rapid.Int64Range(0, 4_000_000_000).Draw(t, "sec"), rapid.Int64Range(0, 999_999_999).Draw(t, "nsec")).
			In(time.FixedZone("x", rapid.IntRange(-12, 12).Draw(t, "hours")*3600))
		got := UTC(at)
		if got.Location() != time.UTC || !got.Equal(UTC(got)) || got.Nanosecond()%1000 != 0 {
			t.Fatalf("UTC(%v) = %v", at, got)
		}
		if d := at.Sub(got); d < 0 || d >= time.Microsecond {
			t.Fatalf("UTC(%v) = %v moved the instant by %v", at, got, d)
		}
	})
	if !UTC(time.Time{}).IsZero() {
		t.Fatal("UTC of the zero time is not zero")
	}
}
