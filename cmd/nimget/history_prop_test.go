package main

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/amemiya02/nimget/internal/magnet"
	"github.com/amemiya02/nimget/internal/proptest"
)

// Property tests converting historical CLI bug fixes and implicit assumptions:
//   - Assumption 3.9: parseSpeed rejects NaN, Inf, negative values, and int64 overflow
//   - 06091bf: CLI queue imports stay web-only and consistently identify magnet links

func TestPropCLI_ParseSpeedNeverOverflowsOrAcceptsNonFinite(t *testing.T) {
	// Guards Assumption 3.9.
	proptest.Check(t, "cli.parse_speed_bounds", 200, func(g *proptest.Gen) error {
		// 1. Non-finite, negative, or huge values MUST fail.
		bad := proptest.OneOf(g,
			"NaN", "nan", "Inf", "+Inf", "-Inf", "infinity",
			"-1", "-5M", "-0.5K",
			"1e30", "1e20G", "9999999999999999999G", "9223372036854775808",
			"abc", "10T", "M",
		)
		if v, err := parseSpeed(bad); err == nil {
			return fmt.Errorf("parseSpeed(%q) = %d, want error", bad, v)
		}

		// 2. Valid finite values within range produce exact non-negative int64.
		sfx := proptest.OneOf(g, "", "K", "M", "G", "k", "m", "g")
		var mult float64 = 1
		switch strings.ToUpper(sfx) {
		case "K":
			mult = 1024
		case "M":
			mult = 1024 * 1024
		case "G":
			mult = 1024 * 1024 * 1024
		}
		n := g.IntRange(0, 5000)
		expr := fmt.Sprintf("%d%s", n, sfx)
		got, err := parseSpeed(expr)
		if err != nil {
			return fmt.Errorf("parseSpeed(%q) failed: %w", expr, err)
		}
		want := int64(math.Round(float64(n) * mult))
		if got < 0 || got != want {
			return fmt.Errorf("parseSpeed(%q) = %d, want %d", expr, got, want)
		}
		return nil
	})
}

func TestPropCLI_MagnetImportGuardConsistent(t *testing.T) {
	// Guards commit 06091bf.
	proptest.Check(t, "cli.magnet_import_guard", 200, func(g *proptest.Gen) error {
		hash := g.Hex(40)
		m := "magnet:?xt=urn:btih:" + hash
		if !magnet.IsLink(m) {
			return fmt.Errorf("magnet.IsLink(%q) = false, want true", m)
		}
		web := g.HTTPURL()
		if magnet.IsLink(web) {
			return fmt.Errorf("magnet.IsLink(%q) = true, want false", web)
		}
		return nil
	})
}
