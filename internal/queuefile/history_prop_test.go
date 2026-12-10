package queuefile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/proptest"
)

// Property tests converting historical queuefile bug fixes and implicit assumptions:
//   - 16d6e14: ExportSummary never leaks URLs, destinations, headers, or credentials
//   - 1d6e59c: Legacy v1 JSON queue files require explicit ImportLegacyURLs acknowledgement
//   - Assumption 3.7: UTF-8 BOM prefix on JSON and text lists is handled seamlessly

func TestPropQueuefile_ExportSummaryPrivacyAndSourcesRoundTrip(t *testing.T) {
	// Guards commit 16d6e14 and Assumption 3.7.
	proptest.Check(t, "queuefile.privacy_roundtrip_bom", 150, func(g *proptest.Gen) error {
		n := g.IntRange(1, 10)
		items := make([]download.Item, 0, n)
		var secretsToHide []string
		var expectedUnfinished []download.Item

		for i := range n {
			tok := "SECRET_" + g.AlphaNum(10, 18)
			destTok := "DEST_" + g.AlphaNum(10, 18)
			hdrTok := "HDR_" + g.AlphaNum(10, 18)
			status := proptest.OneOf(g,
				download.StatusQueued,
				download.StatusRunning,
				download.StatusPaused,
				download.StatusFailed,
				download.StatusCompleted,
			)
			it := download.Item{
				ID:          fmt.Sprintf("q-%d", i),
				URL:         fmt.Sprintf("https://user:%s@%s/path?token=%s", tok, g.Host(), tok),
				Destination: "/tmp/" + destTok + ".bin",
				Status:      status,
				Priority:    g.IntRange(-2, 2),
				Connections: g.IntRange(1, 16),
				SpeedLimit:  g.Int64Range(0, 10<<20),
				Checksum:    "sha256:" + strings.Repeat("a", 64),
				Headers:     map[string]string{"Authorization": "Bearer " + hdrTok},
			}
			items = append(items, it)
			secretsToHide = append(secretsToHide, tok, destTok, hdrTok)
			if status != download.StatusCompleted {
				expectedUnfinished = append(expectedUnfinished, it)
			}
		}

		// 1. ExportSummary MUST NOT leak any URL, destination, or header token; importing it returns ErrSummary.
		summary, err := ExportSummary(items)
		if err != nil {
			return fmt.Errorf("ExportSummary: %w", err)
		}
		for _, secret := range secretsToHide {
			if bytes.Contains(summary, []byte(secret)) {
				return fmt.Errorf("ExportSummary leaked secret %q", secret)
			}
		}
		if _, err := Import(summary); !errors.Is(err, ErrSummary) {
			return fmt.Errorf("Import(summary) = %v, want ErrSummary", err)
		}

		// 2. ExportSources omits completed items and headers, and round-trips identically with or without UTF-8 BOM.
		backup, err := ExportSources(items)
		if err != nil {
			return fmt.Errorf("ExportSources: %w", err)
		}
		for _, it := range items {
			if bytes.Contains(backup, []byte(it.Headers["Authorization"])) {
				return fmt.Errorf("ExportSources leaked Authorization header")
			}
		}
		withBOM := append([]byte{0xEF, 0xBB, 0xBF}, backup...)
		reqs, err := Import(withBOM)
		if err != nil {
			return fmt.Errorf("Import(BOM + backup): %w", err)
		}
		if len(reqs) != len(expectedUnfinished) {
			return fmt.Errorf("round-trip count=%d want %d", len(reqs), len(expectedUnfinished))
		}
		for i, want := range expectedUnfinished {
			got := reqs[i]
			if got.URL != want.URL || got.Destination != want.Destination || got.Checksum != want.Checksum ||
				got.Priority != want.Priority || got.Connections != want.Connections || got.SpeedLimit != want.SpeedLimit {
				return fmt.Errorf("entry %d mismatch: got %+v want %+v", i, got, want)
			}
		}
		return nil
	})
}

func TestPropQueuefile_LegacyV1RequiresExplicitAcknowledgement(t *testing.T) {
	// Guards commit 1d6e59c and Assumption 3.7.
	proptest.Check(t, "queuefile.legacy_v1_requires_ack", 100, func(g *proptest.Gen) error {
		n := g.IntRange(1, 5)
		reqs := make([]download.Request, n)
		for i := range n {
			reqs[i] = download.Request{URL: g.HTTPURL()}
		}
		payload, err := json.Marshal(file[download.Request]{Version: 1, Downloads: reqs})
		if err != nil {
			return err
		}
		if g.Bool() {
			payload = append([]byte{0xEF, 0xBB, 0xBF}, payload...)
		}
		if _, err := Import(payload); !errors.Is(err, ErrLegacyURLs) {
			return fmt.Errorf("Import(legacy v1) = %v, want ErrLegacyURLs", err)
		}
		got, err := ImportLegacyURLs(payload)
		if err != nil {
			return fmt.Errorf("ImportLegacyURLs failed: %w", err)
		}
		if len(got) != len(reqs) {
			return fmt.Errorf("legacy count=%d want %d", len(got), len(reqs))
		}
		return nil
	})
}
