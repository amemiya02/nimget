package batch

import (
	"fmt"
	"strings"
	"testing"

	"github.com/amemiya02/nimget/internal/proptest"
)

// Property tests converting Assumption 3.6 (batch URL expansion vs IPv6 hosts,
// single-token {uuid} templates, and MaxURLs bounds).

func TestPropBatch_IPv6AndBraceUUIDPreservedAndRangesBounded(t *testing.T) {
	// Guards Assumption 3.6.
	proptest.Check(t, "batch.ipv6_uuid_and_bounds", 200, func(g *proptest.Gen) error {
		// 1. Single-token {uuid} without comma is never expanded or errored.
		uuid := g.AlphaNum(8, 12) + "-" + g.AlphaNum(4, 8)
		u := fmt.Sprintf("https://%s/files/{%s}/download.bin", g.Host(), uuid)
		if Is(u) {
			return fmt.Errorf("single-token brace %q wrongly reported as batch pattern", u)
		}
		got, err := Expand(u)
		if err != nil || len(got) != 1 || got[0] != u {
			return fmt.Errorf("Expand(%q) = %v, %v; want literal", u, got, err)
		}

		// 2. IPv6 authority brackets are preserved verbatim even when path has batch ranges.
		ipv6 := proptest.OneOf(g, "[::1]", "[2001:db8::1]", "[fe80::1]")
		port := proptest.OneOf(g, "", ":8080", ":443")
		start := g.IntRange(1, 5)
		end := start + g.IntRange(1, 5)
		pat := fmt.Sprintf("http://%s%s/part-[%02d-%02d].bin", ipv6, port, start, end)
		if !Is(pat) {
			return fmt.Errorf("expected Is(%q) == true", pat)
		}
		expanded, err := Expand(pat)
		if err != nil {
			return fmt.Errorf("Expand(%q) failed: %w", pat, err)
		}
		wantLen := end - start + 1
		if len(expanded) != wantLen {
			return fmt.Errorf("Expand(%q) len=%d want %d", pat, len(expanded), wantLen)
		}
		prefix := fmt.Sprintf("http://%s%s/part-", ipv6, port)
		for i, item := range expanded {
			want := fmt.Sprintf("%s%02d.bin", prefix, start+i)
			if item != want {
				return fmt.Errorf("expanded[%d] = %q, want %q", i, item, want)
			}
		}

		// 3. Pure IPv6 URL without batch groups is not a batch pattern and expands to itself.
		plainV6 := fmt.Sprintf("http://%s%s/%s.zip", ipv6, port, g.AlphaNum(3, 8))
		if Is(plainV6) {
			return fmt.Errorf("plain IPv6 URL %q wrongly reported as batch", plainV6)
		}
		if res, err := Expand(plainV6); err != nil || len(res) != 1 || res[0] != plainV6 {
			return fmt.Errorf("Expand(%q) = %v, %v", plainV6, res, err)
		}

		// 4. Patterns exceeding MaxURLs always fail rather than OOMing.
		huge := fmt.Sprintf("https://%s/[1-200]/[1-200].bin", g.Host())
		if _, err := Expand(huge); err == nil || !strings.Contains(err.Error(), "more than") {
			return fmt.Errorf("expected MaxURLs error for %q, got %v", huge, err)
		}
		return nil
	})
}
