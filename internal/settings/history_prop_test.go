package settings

import (
	"fmt"
	"strings"
	"testing"

	"github.com/amemiya02/nimget/internal/netproxy"
	"github.com/amemiya02/nimget/internal/proptest"
)

// Property tests converting historical settings bug fixes:
//   - 2f69828: Masked/Unmask keeps site passwords attached to their own host/rule
//   - 16d6e14 / 97b5797: ValidateHeader and ValidateHeaderEdits validate header names case-insensitively

func TestPropSettings_MaskUnmaskHostBinding(t *testing.T) {
	// Guards commit 2f69828.
	proptest.Check(t, "settings.mask_unmask_host_binding", 200, func(g *proptest.Gen) error {
		h1 := g.Host()
		h2 := g.Host()
		for h2 == h1 {
			h2 = g.Host()
		}
		pw1 := "pw1-" + g.AlphaNum(4, 12)
		pw2 := "pw2-" + g.AlphaNum(4, 12)
		proxyPw := "ppw-" + g.AlphaNum(4, 12)
		stored := Default()
		stored.Proxy = netproxy.Config{Mode: netproxy.ModeManual, URL: fmt.Sprintf("http://u:%s@%s:8080", proxyPw, g.Host())}
		stored.Sites = []Site{
			{Host: h1, Username: "alice", Password: pw1},
			{Host: h2, Username: "bob", Password: pw2},
		}

		// 1. Masked() never leaks plaintext passwords.
		shown := stored.Masked()
		for _, s := range shown.Sites {
			if s.Password != Masked {
				return fmt.Errorf("expected site password to be Masked, got %q", s.Password)
			}
		}
		if strings.Contains(shown.Proxy.URL, proxyPw) {
			return fmt.Errorf("proxy password leaked in Masked(): %s", shown.Proxy.URL)
		}

		// 2. Round-trip Unmask restores exact passwords even if site order is swapped.
		swapped := shown
		swapped.Sites = []Site{shown.Sites[1], shown.Sites[0]}
		restored, err := swapped.Unmask(stored)
		if err != nil {
			return fmt.Errorf("Unmask swapped sites failed: %w", err)
		}
		if restored.Sites[0].Host != h2 || restored.Sites[0].Password != pw2 ||
			restored.Sites[1].Host != h1 || restored.Sites[1].Password != pw1 {
			return fmt.Errorf("passwords misaligned after swap: got %+v", restored.Sites)
		}
		if restored.Proxy.URL != stored.Proxy.URL {
			return fmt.Errorf("proxy URL not restored: got %q want %q", restored.Proxy.URL, stored.Proxy.URL)
		}

		// 3. Changing a masked rule's host to an unrelated host MUST fail rather than transferring credentials!
		hijack := shown
		hijack.Sites = append([]Site(nil), shown.Sites...)
		hijack.Sites[0].Host = "evil-" + g.Host()
		if _, err := hijack.Unmask(stored); err == nil {
			return fmt.Errorf("expected Unmask to reject moving Masked password onto unrelated host %q", hijack.Sites[0].Host)
		}
		return nil
	})
}

func TestPropSettings_HeaderValidationCaseInsensitive(t *testing.T) {
	// Guards commits 97b5797 and 16d6e14.
	proptest.Check(t, "settings.header_validation_case_insensitive", 200, func(g *proptest.Gen) error {
		// 1. ValidateHeader rejects invalid characters in names and CR/LF in values.
		badNameChar := proptest.OneOf(g, " ", ":", "\r", "\n", "\t")
		if err := ValidateHeader("X-Test"+badNameChar+"A", "ok"); err == nil {
			return fmt.Errorf("expected bad char %q in header name to be rejected", badNameChar)
		}
		badValChar := proptest.OneOf(g, "\r", "\n")
		if err := ValidateHeader("X-Test", "ok"+badValChar+"injected"); err == nil {
			return fmt.Errorf("expected control char %q in header value to be rejected", badValChar)
		}

		// 2. ValidateHeaderEdits rejects newly introduced case-insensitive duplicate header names.
		base := "X-" + g.AlphaNum(4, 10)
		alt := randomCase(g, base)
		if alt == base {
			alt = strings.ToLower(base)
			if alt == base {
				alt = strings.ToUpper(base)
			}
		}
		host := g.Host()
		prev := Default()
		next := Default()
		next.Sites = []Site{{Host: host, Headers: map[string]string{base: "v1", alt: "v2"}}}
		if err := next.ValidateHeaderEdits(prev); err == nil {
			return fmt.Errorf("expected ValidateHeaderEdits to reject case-colliding headers %q and %q", base, alt)
		}

		// 3. Unchanged grandfathered legacy collisions pass ValidateHeaderEdits, while modifying one fails.
		if err := next.ValidateHeaderEdits(next); err != nil {
			return fmt.Errorf("expected unchanged grandfathered collision to pass: %w", err)
		}
		modified := Default()
		modified.Sites = []Site{{Host: host, Headers: map[string]string{base: "v1-edited", alt: "v2"}}}
		if err := modified.ValidateHeaderEdits(next); err == nil {
			return fmt.Errorf("expected modified case-colliding headers to be rejected")
		}
		return nil
	})
}

func randomCase(g *proptest.Gen, s string) string {
	var b strings.Builder
	for _, r := range s {
		if g.Bool() {
			b.WriteString(strings.ToUpper(string(r)))
		} else {
			b.WriteString(strings.ToLower(string(r)))
		}
	}
	return b.String()
}
