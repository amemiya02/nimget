package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/httporigin"
	"github.com/amemiya02/nimget/internal/logging"
	"github.com/amemiya02/nimget/internal/proptest"
	"github.com/amemiya02/nimget/internal/transfer"
)

// Property tests converting historical engine bug fixes and implicit assumptions
// into permanent randomized invariants:
//   - e2ed671: accept 200 OK full responses to full-file ranges
//   - 99c286c: accept re-signed redirect URLs for the same path + strong ETag
//   - 913f05f / 16d6e14: verify ownership before discarding partial files
//   - 1d6e59c: deterministic capture attachmentProof boundaries
//   - 3971efd / 154f7dc: omit signed URLs from diagnostics & confine credentials
//   - 4365265 / ba1120b: checkpoint resumability & validator safety
//   - Assumptions 1.2 (work-stealing partition), 2.9 (free-space overflow), 3.1 (multi Content-Encoding)

func TestPropEngine_AcceptComplete200ToFullRange(t *testing.T) {
	// Guards commit e2ed671.
	proptest.Check(t, "engine.accept_200_full_range", 200, func(g *proptest.Gen) error {
		size := g.Int64Range(1, 64<<20)
		etag := `"` + g.AlphaNum(6, 16) + `"`
		finalURL, _ := url.Parse("https://cdn.example/file.bin")
		r := &rangedRun{
			info: probeInfo{
				size:        size,
				etag:        etag,
				sourceScope: sourceScope(finalURL),
				sourcePath:  sourcePath(finalURL),
			},
		}
		// Case 1: full range [0, size) with matching 200 OK and matching ETag -> accepted.
		hdr := http.Header{}
		hdr.Set("ETag", etag)
		resp := &http.Response{
			StatusCode:    http.StatusOK,
			ContentLength: size,
			Header:        hdr,
			Request:       &http.Request{URL: finalURL},
		}
		if aerr := r.validate(resp, 0, size, etag); aerr != nil {
			return fmt.Errorf("expected full-range 200 OK to pass, got %v", aerr)
		}
		// Case 2: non-zero start or shorter end with 200 OK -> rejected as ErrRangeUnsupported.
		if size > 1 {
			subStart := g.Int64Range(1, size-1)
			aerr := r.validate(resp, subStart, size, etag)
			if aerr == nil || !errors.Is(aerr, ErrRangeUnsupported) {
				return fmt.Errorf("expected ErrRangeUnsupported for partial range [%d,%d) receiving 200 OK, got %v", subStart, size, aerr)
			}
		}
		// Case 3: mismatched Content-Length on 200 OK -> rejected.
		wrongLen := *resp
		wrongLen.ContentLength = size + g.Int64Range(1, 1024)
		if aerr := r.validate(&wrongLen, 0, size, etag); aerr == nil {
			return fmt.Errorf("expected mismatched Content-Length on 200 OK to fail")
		}
		return nil
	})
}

func TestPropEngine_ResignedRedirectSamePathStrongETag(t *testing.T) {
	// Guards commit 99c286c.
	proptest.Check(t, "engine.resigned_redirect_same_path", 200, func(g *proptest.Gen) error {
		host := g.Host()
		pathSeg := "/" + g.AlphaNum(3, 12) + ".bin"
		origURL, _ := url.Parse(fmt.Sprintf("https://%s%s?sig=%s", host, pathSeg, g.AlphaNum(8, 20)))
		resignedURL, _ := url.Parse(fmt.Sprintf("https://%s%s?sig=%s", host, pathSeg, g.AlphaNum(8, 20)))
		otherPathURL, _ := url.Parse(fmt.Sprintf("https://%s/%s.bin?sig=%s", host, g.AlphaNum(13, 20), g.AlphaNum(8, 20)))

		size := g.Int64Range(1024, 10<<20)
		etag := `"` + g.AlphaNum(8, 16) + `"`
		r := &rangedRun{
			info: probeInfo{
				size:        size,
				etag:        etag,
				sourceScope: sourceScope(origURL),
				sourcePath:  sourcePath(origURL),
			},
		}
		mk206 := func(u *url.URL, hdrETag string) *http.Response {
			h := http.Header{"Content-Range": {fmt.Sprintf("bytes 0-%d/%d", size-1, size)}}
			if hdrETag != "" {
				h.Set("ETag", hdrETag)
			}
			return &http.Response{
				StatusCode:    http.StatusPartialContent,
				ContentLength: size,
				Header:        h,
				Request:       &http.Request{URL: u},
			}
		}
		if aerr := r.validate(mk206(resignedURL, etag), 0, size, etag); aerr != nil {
			return fmt.Errorf("same path + strong ETag should pass across re-signed query: %v", aerr)
		}
		if aerr := r.validate(mk206(otherPathURL, etag), 0, size, etag); aerr == nil || !errors.Is(aerr, ErrSourceChanged) {
			return fmt.Errorf("different path must fail with ErrSourceChanged, got %v", aerr)
		}
		if aerr := r.validate(mk206(resignedURL, `W/`+etag), 0, size, etag); aerr == nil || !errors.Is(aerr, ErrSourceChanged) {
			return fmt.Errorf("weak ETag on re-signed query must fail with ErrSourceChanged, got %v", aerr)
		}
		return nil
	})
}

func TestPropEngine_OwnershipRequiredBeforeDiscard(t *testing.T) {
	// Guards commits 913f05f, 16d6e14, 9ad59e0.
	dir := t.TempDir()
	proptest.Check(t, "engine.ownership_before_discard", 60, func(g *proptest.Gen) error {
		name := g.AlphaNum(6, 12) + ".bin"
		dest := filepath.Join(dir, name)
		part, meta := dest+".part", dest+".part.meta"
		ownerID := "task-" + g.AlphaNum(8, 12)
		otherID := "other-" + g.AlphaNum(8, 12)
		payload := g.Bytes(16, 256)

		e, err := New(Config{ResumeKey: ownerID})
		if err != nil {
			return err
		}
		j := &job{engine: e, url: g.HTTPURL(), dest: dest, part: part, meta: meta, identity: ownerID}
		f, _, err := j.createPartial(checkpoint{Version: checkpointVersion, Identity: ownerID, Size: int64(len(payload))})
		if err != nil {
			return err
		}
		_, _ = f.Write(payload)
		_ = f.Close()

		// Foreign identity must NEVER discard the partial file.
		if err := removePartial(part, meta, otherID, false); err == nil {
			return fmt.Errorf("removePartial succeeded with foreign identity %q vs owner %q", otherID, ownerID)
		}
		// The owner keeps the saved bytes too where the source must be validated.
		if err := removePartial(part, meta, ownerID, true); !errors.Is(err, download.ErrRestartRequired) {
			return fmt.Errorf("removing saved bytes = %v; want ErrRestartRequired", err)
		}
		got, err := os.ReadFile(part)
		if err != nil || !bytes.Equal(got, payload) {
			return fmt.Errorf("partial file modified after a rejected discard")
		}
		// True owner cleanly discards it.
		if err := removePartial(part, meta, ownerID, false); err != nil {
			return fmt.Errorf("owner discard failed: %v", err)
		}
		if _, err := os.Stat(part); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("part still exists after owner discard")
		}
		return nil
	})
}

func TestPropEngine_AttachmentProofBoundaries(t *testing.T) {
	// Guards commit 1d6e59c.
	proptest.Check(t, "engine.attachment_proof", 200, func(g *proptest.Gen) error {
		rawURL := "https://" + g.Host() + "/" + g.AlphaNum(4, 10) + ".zip"
		u, _ := url.Parse(rawURL)
		etag := `"` + g.AlphaNum(6, 12) + `"`
		size := g.Int64Range(1, 1<<30)
		base := probeInfo{
			size:        size,
			etag:        etag,
			sourceScope: sourceScope(u),
			disposition: `attachment; filename="` + g.AlphaNum(4, 10) + `.zip"`,
			contentType: "application/octet-stream",
		}
		p1 := base.attachmentProof(rawURL)
		if p1 == "" {
			return fmt.Errorf("valid attachment response returned empty proof")
		}
		if p2 := base.attachmentProof(rawURL); p1 != p2 {
			return fmt.Errorf("proof not deterministic: %q != %q", p1, p2)
		}
		// HTML, HLS, DASH, inline disposition, missing ETag, or redirected scope MUST return "".
		badCases := []probeInfo{
			func() probeInfo { c := base; c.contentType = "text/html; charset=utf-8"; return c }(),
			func() probeInfo { c := base; c.contentType = "application/vnd.apple.mpegurl"; return c }(),
			func() probeInfo { c := base; c.contentType = "application/dash+xml"; return c }(),
			func() probeInfo { c := base; c.disposition = "inline"; return c }(),
			func() probeInfo { c := base; c.etag = ""; return c }(),
			func() probeInfo { c := base; c.sourceScope = "different-scope"; return c }(),
		}
		for idx, bc := range badCases {
			if got := bc.attachmentProof(rawURL); got != "" {
				return fmt.Errorf("bad case %d produced non-empty proof %q", idx, got)
			}
		}
		return nil
	})
}

func TestPropEngine_SignedURLsAndOriginConfinement(t *testing.T) {
	// Guards commits 3971efd & 154f7dc.
	proptest.Check(t, "engine.origin_and_diagnostics", 200, func(g *proptest.Gen) error {
		secretToken := "tok_" + g.Hex(12)
		hostA := g.Host()
		hostB := hostA + ".other"
		uA, _ := url.Parse(fmt.Sprintf("https://%s/dl?sig=%s", hostA, secretToken))
		uB, _ := url.Parse(fmt.Sprintf("https://%s/dl?sig=%s", hostB, secretToken))

		// Diagnostic sanitizer must NEVER expose secret query token or URL.
		sanitized := logging.HTTPError(&url.Error{Op: "Get", URL: uA.String(), Err: errors.New("connection reset")})
		if strings.Contains(sanitized.Error(), secretToken) || strings.Contains(sanitized.Error(), hostA) {
			return fmt.Errorf("HTTPError leaked URL/token: %q", sanitized.Error())
		}

		// Cross-origin Restrict must strip Authorization, Cookie, and custom headers.
		req, _ := http.NewRequest(http.MethodGet, uB.String(), nil)
		req.Header.Set("Authorization", "Bearer "+secretToken)
		req.Header.Set("Cookie", "sid="+secretToken)
		req.Header.Set("X-Custom-Secret", secretToken)
		req.Header.Set("User-Agent", "nimget/1.0")
		httporigin.Restrict(req, uA)
		if req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" || req.Header.Get("X-Custom-Secret") != "" {
			return fmt.Errorf("cross-origin Restrict leaked sensitive headers: %v", req.Header)
		}
		if req.Header.Get("User-Agent") != "nimget/1.0" {
			return fmt.Errorf("Restrict stripped User-Agent")
		}

		// Bounce-back redirect A -> B -> A must STILL strip credentials.
		client := httporigin.Client(&http.Client{})
		reqOrig, _ := http.NewRequest(http.MethodGet, uA.String(), nil)
		reqMid, _ := http.NewRequest(http.MethodGet, uB.String(), nil)
		reqBack, _ := http.NewRequest(http.MethodGet, uA.String(), nil)
		reqBack.Header.Set("Authorization", "Bearer "+secretToken)
		reqBack.Header.Set("Cookie", "sid="+secretToken)
		if err := client.CheckRedirect(reqBack, []*http.Request{reqOrig, reqMid}); err != nil {
			return err
		}
		if reqBack.Header.Get("Authorization") != "" || reqBack.Header.Get("Cookie") != "" {
			return fmt.Errorf("bounce-back redirect A->B->A leaked credentials: %v", reqBack.Header)
		}
		return nil
	})
}

func TestPropEngine_IdentityEncodingMultiHeader(t *testing.T) {
	// Guards Assumption 3.1.
	proptest.Check(t, "engine.identity_encoding_multi_header", 200, func(g *proptest.Gen) error {
		n := g.IntRange(1, 4)
		var hdrs []string
		hasNonIdentity := false
		for range n {
			tok := proptest.OneOf(g, "identity", "IDENTITY", " ", "gzip", "br", "deflate", "zstd", "identity, gzip")
			hdrs = append(hdrs, tok)
			if strings.Contains(tok, "gzip") || strings.Contains(tok, "br") || strings.Contains(tok, "deflate") || strings.Contains(tok, "zstd") {
				hasNonIdentity = true
			}
		}
		resp := &http.Response{Header: http.Header{"Content-Encoding": hdrs}}
		err := transfer.IdentityEncoding(resp)
		if hasNonIdentity && err == nil {
			return fmt.Errorf("IdentityEncoding accepted non-identity headers %v", hdrs)
		}
		if !hasNonIdentity && err != nil {
			return fmt.Errorf("IdentityEncoding rejected pure identity headers %v: %v", hdrs, err)
		}
		return nil
	})
}

func TestPropEngine_WorkStealingPartitionInvariant(t *testing.T) {
	// Guards Assumption 1.2 and commits ba1120b / 4365265.
	proptest.Check(t, "engine.work_stealing_partition", 200, func(g *proptest.Gen) error {
		const minSplit = int64(256 << 10)
		size := g.Int64Range(minSplit, 32<<20)
		conns := g.IntRange(1, 16)
		sched := newScheduler([]interval{{Start: 0, End: size}}, minSplit, conns)

		var active []*segment
		var covered []interval
		steps := g.IntRange(5, 40)
		for range steps {
			if len(active) < conns && g.Bool() {
				if seg := sched.next(); seg != nil {
					active = append(active, seg)
				}
			}
			if len(active) == 0 {
				continue
			}
			idx := g.IntN(len(active))
			seg := active[idx]
			cursor, n := seg.window(minSplit)
			if n > 0 {
				adv := g.Int64Range(1, n)
				// Proof invariant: cursor+adv must never exceed seg.end even after arbitrary steals.
				if cursor+adv > seg.end.Load() {
					return fmt.Errorf("steal cut through active window [%d, %d), end=%d", cursor, cursor+adv, seg.end.Load())
				}
				seg.advance(adv)
				covered = append(covered, interval{Start: cursor, End: cursor + adv})
			}
			if g.IntN(3) == 0 || n == 0 {
				sched.release(seg)
				active = append(active[:idx], active[idx+1:]...)
			}
		}
		for _, seg := range active {
			sched.release(seg)
		}
		rem := sched.remaining()
		all := append(covered, rem...)
		var total int64
		for _, iv := range all {
			if iv.Start < 0 || iv.End > size || iv.Start >= iv.End {
				return fmt.Errorf("invalid interval %+v for size %d", iv, size)
			}
			total += iv.End - iv.Start
		}
		if total != size {
			return fmt.Errorf("partition total=%d != size=%d", total, size)
		}
		return nil
	})
}

func TestPropEngine_FreeSpaceOverflowGuard(t *testing.T) {
	// Guards Assumption 2.9.
	dir := t.TempDir()
	j := &job{part: filepath.Join(dir, "x.part")}
	proptest.Check(t, "engine.freespace_overflow", 100, func(g *proptest.Gen) error {
		size := math.MaxInt64 - g.Int64Range(0, freeSpaceMargin-1)
		err := j.checkFreeSpace(size)
		if !errors.Is(err, ErrInsufficientSpace) {
			return fmt.Errorf("size %d bypassed free-space overflow guard: err=%v", size, err)
		}
		return nil
	})
}

func TestPropEngine_SingleStreamInlineChecksumMatchesFile(t *testing.T) {
	// Verifies our inline single-stream checksum optimization matches SHA-256 across random payloads.
	proptest.Check(t, "engine.single_inline_checksum", 25, func(g *proptest.Gen) error {
		data := g.Bytes(0, 64<<10)
		sum := sha256.Sum256(data)
		wantHex := hex.EncodeToString(sum[:])

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
			_, _ = w.Write(data)
		}))
		defer ts.Close()

		e, err := New(Config{Connections: 1, Checksum: "sha256:" + wantHex})
		if err != nil {
			return err
		}
		dest := filepath.Join(t.TempDir(), "out.bin")
		if err := e.Download(context.Background(), ts.URL+"/f", dest, nil); err != nil {
			return fmt.Errorf("valid checksum download failed: %v", err)
		}
		got, err := os.ReadFile(dest)
		if err != nil || !bytes.Equal(got, data) {
			return fmt.Errorf("downloaded bytes differ from source")
		}
		return nil
	})
}
