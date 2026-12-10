package curlimport

import (
	"fmt"
	"strings"
	"testing"

	"github.com/amemiya02/nimget/internal/proptest"
)

// Property tests converting Assumption 3.5 (cURL importer POSIX/Windows quoting,
// CRLF continuations, ANSI-C escapes, header injection, multi-cookie joining).

func TestPropCurlImport_QuotingCRLFMultiCookieAndHeaderInjection(t *testing.T) {
	// Guards Assumption 3.5.
	proptest.Check(t, "curlimport.quoting_crlf_cookies_injection", 200, func(g *proptest.Gen) error {
		targetURL := g.HTTPURL()
		c1 := "a=" + g.AlphaNum(4, 10)
		c2 := "b=" + g.AlphaNum(4, 10)

		// 1. POSIX single-quoted strings containing ^" must stay in POSIX mode (not misclassified as cmd).
		hdrVal := `token^"` + g.AlphaNum(4, 10)
		posixCmd := fmt.Sprintf("curl '%s' -H 'X-Weird: %s' -b '%s' -b '%s'", targetURL, hdrVal, c1, c2)
		req, err := Parse(posixCmd)
		if err != nil {
			return fmt.Errorf("POSIX Parse failed on %q: %w", posixCmd, err)
		}
		if req.URL != targetURL {
			return fmt.Errorf("POSIX URL=%q want %q", req.URL, targetURL)
		}
		if req.Headers["X-Weird"] != hdrVal {
			return fmt.Errorf("POSIX X-Weird=%q want %q", req.Headers["X-Weird"], hdrVal)
		}
		if req.Headers["Cookie"] != c1+"; "+c2 {
			return fmt.Errorf("multi -b Cookie=%q want %q", req.Headers["Cookie"], c1+"; "+c2)
		}

		// 2. Windows cmd CRLF continuation (^\r\n) must parse identically.
		winCmd := fmt.Sprintf("curl ^\"%s^\" ^\r\n  -H ^\"X-Mode: win^\" ^\r\n  -b ^\"%s^\"", targetURL, c1)
		wreq, err := Parse(winCmd)
		if err != nil {
			return fmt.Errorf("Windows CRLF Parse failed: %w", err)
		}
		if wreq.URL != targetURL || wreq.Headers["X-Mode"] != "win" || wreq.Headers["Cookie"] != c1 {
			return fmt.Errorf("Windows CRLF mismatch: %+v", wreq)
		}

		// 3. ANSI-C $'\xZZ' with non-hex digits must NOT emit a NUL byte.
		ansiCmd := fmt.Sprintf("curl '%s' -H $'X-Raw: \\xZZ%s'", targetURL, g.AlphaNum(2, 6))
		areq, err := Parse(ansiCmd)
		if err != nil {
			return fmt.Errorf("ANSI-C Parse failed: %w", err)
		}
		if strings.ContainsRune(areq.Headers["X-Raw"], '\x00') {
			return fmt.Errorf("ANSI-C \\xZZ emitted NUL byte: %q", areq.Headers["X-Raw"])
		}

		// 4. CR/LF/NUL injected via ANSI-C escapes in any header value must be rejected.
		inj := proptest.OneOf(g, `\r`, `\n`, `\x00`)
		badCmd := fmt.Sprintf("curl '%s' -H $'X-Inj: ok%sEvil: 1'", targetURL, inj)
		if _, err := Parse(badCmd); err == nil {
			return fmt.Errorf("expected CR/LF/NUL header injection %q to be rejected", badCmd)
		}
		return nil
	})
}
