package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/amemiya02/nimget/internal/proptest"
)

// Property tests converting Assumption 4.3 (loopback Host header DNS-rebinding guard
// accepting case-insensitive localhost and portless [::1], while rejecting non-loopback
// hosts and arbitrary browser Origin headers).

func TestPropAPI_GuardLoopbackHostAndOrigin(t *testing.T) {
	// Guards Assumption 4.3.
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	h := &Handler{token: "secret-token"}
	guarded := h.guard(inner, http.NotFoundHandler())

	proptest.Check(t, "api.guard_loopback_host_and_origin", 200, func(g *proptest.Gen) error {
		port := g.IntRange(1024, 65535)
		validHost := proptest.OneOf(g,
			"127.0.0.1",
			fmt.Sprintf("127.0.0.1:%d", port),
			"localhost",
			"LOCALHOST",
			fmt.Sprintf("LocalHost:%d", port),
			"[::1]",
			fmt.Sprintf("[::1]:%d", port),
		)
		req := httptest.NewRequest(http.MethodGet, "/v1/ping", nil)
		req.Host = validHost
		rec := httptest.NewRecorder()
		guarded.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			return fmt.Errorf("valid loopback Host %q rejected with %d", validHost, rec.Code)
		}

		// Browser Origin header on non-extension route must always be rejected (403).
		originReq := httptest.NewRequest(http.MethodGet, "/v1/ping", nil)
		originReq.Host = validHost
		originReq.Header.Set("Origin", "https://"+g.Host())
		originRec := httptest.NewRecorder()
		guarded.ServeHTTP(originRec, originReq)
		if originRec.Code != http.StatusForbidden {
			return fmt.Errorf("request with Origin %q got %d, want 403", originReq.Header.Get("Origin"), originRec.Code)
		}

		// Non-loopback Host headers (DNS rebinding) must always be rejected (403).
		evilHost := proptest.OneOf(g,
			g.Host(),
			fmt.Sprintf("%s:%d", g.Host(), port),
			"127.0.0.1.evil.test",
			"localhost.evil.test:8080",
			"192.168.1.10:51000",
			"[2001:db8::1]:51000",
			strings.ToUpper(g.Host()),
		)
		evilReq := httptest.NewRequest(http.MethodGet, "/v1/ping", nil)
		evilReq.Host = evilHost
		evilRec := httptest.NewRecorder()
		guarded.ServeHTTP(evilRec, evilReq)
		if evilRec.Code != http.StatusForbidden {
			return fmt.Errorf("non-loopback Host %q got %d, want 403", evilHost, evilRec.Code)
		}
		return nil
	})
}
