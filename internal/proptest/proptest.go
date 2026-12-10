// Package proptest provides a lightweight, deterministic property-based test
// runner and generators for verifying invariants across randomized inputs.
package proptest

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"testing"
)

// DefaultTrials is the default number of randomized trials per property.
const DefaultTrials = 200

// Gen produces deterministic pseudo-random test values for one trial.
type Gen struct {
	rng *rand.Rand
}

func newGen(seed1, seed2 uint64) *Gen {
	return &Gen{rng: rand.New(rand.NewPCG(seed1, seed2))}
}

// Check runs prop for trials deterministic pseudo-random trials, failing with
// the exact trial index and seed on any violation. Override the base seed with
// NIMGET_PROPTEST_SEED=<uint64> to fuzz fresh distributions.
func Check(t *testing.T, name string, trials int, prop func(*Gen) error) {
	t.Helper()
	if trials <= 0 {
		trials = DefaultTrials
	}
	baseSeed := uint64(0x9e3779b97f4a7c15)
	if env := os.Getenv("NIMGET_PROPTEST_SEED"); env != "" {
		if parsed, err := strconv.ParseUint(env, 10, 64); err == nil {
			baseSeed = parsed
		}
	}
	sum := sha256.Sum256([]byte(name))
	nameSeed := uint64(sum[0])<<56 | uint64(sum[1])<<48 | uint64(sum[2])<<40 | uint64(sum[3])<<32 |
		uint64(sum[4])<<24 | uint64(sum[5])<<16 | uint64(sum[6])<<8 | uint64(sum[7])
	for trial := range trials {
		g := newGen(baseSeed^nameSeed, uint64(trial)+1)
		if err := prop(g); err != nil {
			t.Fatalf("property %q failed on trial %d (seed=%d): %v", name, trial, baseSeed, err)
		}
	}
}

func (g *Gen) Bool() bool              { return g.rng.IntN(2) == 1 }
func (g *Gen) IntN(n int) int          { return g.rng.IntN(n) }
func (g *Gen) IntRange(lo, hi int) int { return lo + g.rng.IntN(hi-lo+1) }
func (g *Gen) Int64Range(lo, hi int64) int64 {
	if lo >= hi {
		return lo
	}
	return lo + int64(g.rng.Uint64N(uint64(hi-lo)+1))
}

func OneOf[T any](g *Gen, xs ...T) T {
	return xs[g.rng.IntN(len(xs))]
}

func (g *Gen) Bytes(minLen, maxLen int) []byte {
	n := g.IntRange(minLen, maxLen)
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(g.rng.Uint32())
	}
	return b
}

func (g *Gen) Hex(nBytes int) string {
	b := make([]byte, nBytes)
	for i := range b {
		b[i] = byte(g.rng.Uint32())
	}
	return hex.EncodeToString(b)
}

func (g *Gen) StringFrom(alphabet string, minLen, maxLen int) string {
	n := g.IntRange(minLen, maxLen)
	var b strings.Builder
	b.Grow(n)
	for range n {
		b.WriteByte(alphabet[g.rng.IntN(len(alphabet))])
	}
	return b.String()
}

func (g *Gen) AlphaNum(minLen, maxLen int) string {
	const alpha = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	return g.StringFrom(alpha, minLen, maxLen)
}

func (g *Gen) Host() string {
	labels := g.IntRange(2, 3)
	parts := make([]string, labels)
	for i := range parts {
		parts[i] = strings.ToLower(g.StringFrom("abcdefghijklmnopqrstuvwxyz0123456789", 2, 8))
	}
	return strings.Join(parts, ".")
}

func (g *Gen) PathSegment() string {
	return g.StringFrom("abcdefghijklmnopqrstuvwxyz0123456789-_.", 1, 16)
}

func (g *Gen) HTTPURL() string {
	scheme := OneOf(g, "http", "https")
	host := g.Host()
	seg := g.AlphaNum(1, 12)
	ext := OneOf(g, ".bin", ".zip", ".mp4", ".pdf", "")
	if g.Bool() {
		return fmt.Sprintf("%s://%s/%s%s?token=%s", scheme, host, seg, ext, g.AlphaNum(8, 24))
	}
	return fmt.Sprintf("%s://%s/%s%s", scheme, host, seg, ext)
}

func (g *Gen) WindowsReserved() string {
	return OneOf(g, "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$",
		"COM0", "COM1", "COM9", "LPT0", "LPT1", "LPT9", "COM¹", "LPT²", "con", "aux")
}
