package manager

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"syscall"
	"testing"

	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/httporigin"
	"github.com/amemiya02/nimget/internal/logging"
)

// net/http reports a dropped HTTP/2 stream with an unexported error type.
func TestDroppedHTTP2StreamIsTransient(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte("start"))
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	resp, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if _, err := io.ReadAll(resp.Body); resp.ProtoMajor != 2 || !transient(err) {
		t.Fatalf("HTTP/%d body ended with %v, want a transient HTTP/2 failure", resp.ProtoMajor, err)
	}
}

// Only failures that can pass by themselves may keep a download waiting.
func TestTransientFailures(t *testing.T) {
	request := func(err error) error {
		return logging.HTTPError(&url.Error{Op: "Get", URL: "https://a.test/f", Err: err})
	}
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"refused":            {request(&net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}), true},
		"reset mid-body":     {fmt.Errorf("segment 3: %w", &net.OpError{Op: "read", Err: syscall.ECONNRESET}), true},
		"no such host":       {request(&net.OpError{Op: "dial", Err: &net.DNSError{IsNotFound: true}}), true},
		"response timeout":   {request(os.ErrDeadlineExceeded), true},
		"no answer":          {request(io.EOF), true},
		"stalled":            {download.ErrStalled, true},
		"short body":         {io.ErrUnexpectedEOF, true},
		"server unavailable": {&httporigin.StatusError{Code: 503}, true},
		"too many requests":  {&httporigin.StatusError{Code: 429}, true},
		"forbidden":          {&httporigin.StatusError{Code: 403}, false},
		"not found":          {&httporigin.StatusError{Code: 404}, false},
		"bad redirect":       {request(errors.New("failed to parse Location header")), false},
		"bad certificate":    {request(&tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}), false},
		"TLS alert":          {request(&net.OpError{Op: "remote error", Err: tls.AlertError(40)}), false},
		"disk full":          {&os.PathError{Op: "write", Err: syscall.ENOSPC}, false},
		"checksum":           {errors.New("checksum mismatch"), false},
	} {
		if got := transient(tc.err); got != tc.want {
			t.Errorf("%s: transient = %v, want %v", name, got, tc.want)
		}
	}
}
