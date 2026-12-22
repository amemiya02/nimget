package manager

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"

	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/hls"
	"github.com/amemiya02/nimget/internal/httporigin"
	"golang.org/x/net/http2"
)

func classifyFailure(err error) download.Failure {
	var request *url.Error
	var response *httporigin.StatusError
	var magnetErr *download.MagnetError
	var outputErr *magnetOutputError
	switch {
	case errors.As(err, &response) && (response.Code == http.StatusUnauthorized || response.Code == http.StatusForbidden):
		return download.FailureAuthorization
	case errors.Is(err, download.ErrDiskSpace), diskFull(err):
		return download.FailureDiskSpace
	case errors.Is(err, fs.ErrPermission):
		return download.FailureFilesystemPermission
	case errors.As(err, &magnetErr):
		return magnetErr.Reason
	case errors.As(err, &outputErr):
		return download.FailureMagnetPublication
	case errors.Is(err, download.ErrWebPage):
		return download.FailureWebPage
	case connectionLost(err), errors.As(err, &request):
		return download.FailureNetwork
	case errors.Is(err, hls.ErrLive), errors.Is(err, hls.ErrUnsupported), errors.Is(err, download.ErrUnsupportedMedia):
		return download.FailureUnsupportedMedia
	default:
		return ""
	}
}

// connectionLost reports a dropped, refused or stalled connection, as opposed
// to a server that answered with something unusable, such as a bad redirect or
// certificate.
func connectionLost(err error) bool {
	var op *net.OpError
	var dns *net.DNSError
	var timeout net.Error
	var stream http2.StreamError // also matches the copy inside net/http
	return errors.Is(err, download.ErrStalled) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, context.DeadlineExceeded) ||
		// The server closed the connection instead of answering.
		errors.Is(err, io.EOF) ||
		errors.As(err, &stream) || errors.As(err, &dns) || (errors.As(err, &timeout) && timeout.Timeout()) ||
		// crypto/tls reports its alerts as these two operations.
		(errors.As(err, &op) && op.Op != "remote error" && op.Op != "local error")
}

// transient reports a failure that waiting may cure without the user.
func transient(err error) bool {
	var response *httporigin.StatusError
	if errors.As(err, &response) {
		switch response.Code {
		case http.StatusRequestTimeout, http.StatusTooManyRequests,
			http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		}
		return false
	}
	return connectionLost(err) || errors.Is(err, download.ErrWebPage)
}

// File names can be derived from credentials embedded in a source URL.
func taskDiagnostic(err error) string {
	var path *os.PathError
	var link *os.LinkError
	var output *magnetOutputError
	switch {
	case errors.As(err, &output):
		return output.Error()
	case errors.As(err, &path):
		return fmt.Sprintf("%s: %v", path.Op, path.Err)
	case errors.As(err, &link):
		return fmt.Sprintf("%s: %v", link.Op, link.Err)
	default:
		return err.Error()
	}
}
