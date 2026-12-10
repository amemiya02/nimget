package hls

import (
	"bufio"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/amemiya02/nimget/internal/proptest"
)

// Property tests converting historical HLS bug fixes and implicit assumptions
// into permanent randomized invariants:
//   - 9ad59e0 / 913f05f / 16d6e14: work directory ownership & symlink rejection
//   - Assumption 3.4: AES-CBC PKCS#7 round-trip (both in-place and streaming),
//     non-finite EXTINF rejection, int64 BYTERANGE/MEDIA-SEQUENCE/RESOLUTION overflow,
//     case-insensitive Content-Range unit parsing.

func TestPropHLS_CBCDecryptInPlaceAndStreamingEquivalence(t *testing.T) {
	// Proves AES-128-CBC PKCS#7 equivalence across random keys, IVs, lengths, and chunk splits.
	proptest.Check(t, "hls.cbc_roundtrip_and_padding", 200, func(g *proptest.Gen) error {
		key := g.Bytes(16, 16)
		iv := g.Bytes(16, 16)
		plain := g.Bytes(0, 64<<10)

		block, err := aes.NewCipher(key)
		if err != nil {
			return err
		}
		pad := aes.BlockSize - (len(plain) % aes.BlockSize)
		padded := make([]byte, len(plain)+pad)
		copy(padded, plain)
		for i := len(plain); i < len(padded); i++ {
			padded[i] = byte(pad)
		}
		ciphertext := make([]byte, len(padded))
		cipher.NewCBCEncrypter(block, iv).CryptBlocks(ciphertext, padded)

		// 1. In-place decryption path.
		buf := append([]byte(nil), ciphertext...)
		n, err := decryptInPlace(block, iv, buf)
		if err != nil {
			return fmt.Errorf("decryptInPlace failed on valid ciphertext (plainLen=%d): %v", len(plain), err)
		}
		if !bytes.Equal(buf[:n], plain) {
			return fmt.Errorf("decryptInPlace mismatch (plainLen=%d)", len(plain))
		}

		// 2. Streaming cbcDecryptSink path with randomized arbitrary chunk boundaries.
		tmp, err := os.CreateTemp(t.TempDir(), "cbc-*")
		if err != nil {
			return err
		}
		defer tmp.Close()
		bw := bufio.NewWriterSize(tmp, hlsBufferSize)
		dec := newCBCDecryptSinkWithBlock(tmp, bw, block, iv)
		defer dec.release()

		for off := 0; off < len(ciphertext); {
			step := g.IntRange(1, max(1, len(ciphertext)/4))
			end := min(len(ciphertext), off+step)
			if _, err := dec.Write(ciphertext[off:end]); err != nil {
				return fmt.Errorf("cbcDecryptSink.Write: %v", err)
			}
			off = end
		}
		if err := dec.finish(); err != nil {
			return fmt.Errorf("cbcDecryptSink.finish: %v", err)
		}
		got, err := os.ReadFile(tmp.Name())
		if err != nil {
			return err
		}
		if !bytes.Equal(got, plain) {
			return fmt.Errorf("cbcDecryptSink mismatch (got=%d want=%d)", len(got), len(plain))
		}

		// 3. Corrupted final block padding must fail.
		corrupt := append([]byte(nil), ciphertext...)
		if len(corrupt) >= 2*aes.BlockSize {
			corrupt[len(corrupt)-aes.BlockSize-1] ^= 0xff // flips last padding byte after CBC XOR
			if _, err := decryptInPlace(block, iv, corrupt); err == nil {
				return fmt.Errorf("decryptInPlace accepted corrupted padding byte")
			}
		}
		return nil
	})
}

func TestPropHLS_PlaylistRejectsNonFiniteAndInt64Overflow(t *testing.T) {
	// Guards Assumption 3.4.
	base, _ := url.Parse("https://media.example/live/index.m3u8")
	proptest.Check(t, "hls.playlist_numeric_safety", 200, func(g *proptest.Gen) error {
		// Non-finite or negative EXTINF must always be rejected.
		badDur := proptest.OneOf(g, "NaN", "+Inf", "-Inf", "Inf", "-0.001", "-4.0")
		pl := fmt.Sprintf("#EXTM3U\n#EXTINF:%s,\nseg.ts\n#EXT-X-ENDLIST\n", badDur)
		if _, _, err := parsePlaylist([]byte(pl), base); err == nil {
			return fmt.Errorf("parsePlaylist accepted invalid EXTINF %q", badDur)
		}

		// Overflowing BYTERANGE n@off where off + n - 1 > MaxInt64 must be rejected.
		off := math.MaxInt64 - g.Int64Range(0, 1000)
		length := g.Int64Range(1002, 50000)
		plRange := fmt.Sprintf("#EXTM3U\n#EXTINF:4,\n#EXT-X-BYTERANGE:%d@%d\nseg.ts\n#EXT-X-ENDLIST\n", length, off)
		if _, _, err := parsePlaylist([]byte(plRange), base); err == nil {
			return fmt.Errorf("parsePlaylist accepted overflowing BYTERANGE %d@%d", length, off)
		}

		// Huge RESOLUTION must never overflow negative.
		w := math.MaxInt64 / g.Int64Range(2, 100)
		h := g.Int64Range(101, 1000)
		if area := resolutionArea(fmt.Sprintf("%dx%d", w, h)); area < 0 {
			return fmt.Errorf("resolutionArea(%dx%d) overflowed negative: %d", w, h, area)
		}
		return nil
	})
}

func TestPropHLS_RangeStartCaseInsensitive(t *testing.T) {
	// Guards Assumption 3.4.
	proptest.Check(t, "hls.range_start_case_insensitive", 200, func(g *proptest.Gen) error {
		start := g.Int64Range(0, 1<<40)
		end := start + g.Int64Range(0, 1<<20)
		total := end + g.Int64Range(1, 1<<20)
		unit := proptest.OneOf(g, "bytes", "BYTES", "Bytes", "bYtEs")
		hdr := fmt.Sprintf(" %s %d-%d/%d ", unit, start, end, total)
		got, ok := rangeStart(hdr)
		if !ok || got != start {
			return fmt.Errorf("rangeStart(%q) = (%d, %v), want (%d, true)", hdr, got, ok, start)
		}
		if _, ok := rangeStart(fmt.Sprintf("%s -5-10/20", unit)); ok {
			return fmt.Errorf("rangeStart accepted negative start")
		}
		return nil
	})
}

func TestPropHLS_WorkDirRejectsForeignOwnerAndUnrecognizedFiles(t *testing.T) {
	// Guards commits 9ad59e0, 913f05f, 16d6e14.
	proptest.Check(t, "hls.workdir_safety", 50, func(g *proptest.Gen) error {
		dir := t.TempDir()
		work := filepath.Join(dir, "video.ts.hls")
		ownerA := workOwner("task-" + g.AlphaNum(6, 12))
		ownerB := workOwner("other-" + g.AlphaNum(6, 12))
		items := []item{{URI: "https://media.example/0.ts", Len: -1}}
		if err := prepareWorkDir(work, "https://media.example/index.m3u8", ownerA, Options{UserAgent: "nimget/1.0"}, items); err != nil {
			return err
		}
		// Foreign owner cannot remove ownerA's work dir.
		if err := removeWorkDir(work, ownerB); err == nil {
			return fmt.Errorf("foreign owner removed work dir")
		}
		// Placing a user file inside work prevents removal even by ownerA.
		userFile := filepath.Join(work, strings.ToLower(g.AlphaNum(4, 10))+".txt")
		if err := os.WriteFile(userFile, []byte("keep"), 0o600); err != nil {
			return err
		}
		if err := removeWorkDir(work, ownerA); err == nil {
			return fmt.Errorf("removeWorkDir deleted work dir containing user file %s", userFile)
		}
		if _, err := os.Stat(userFile); err != nil {
			return fmt.Errorf("user file lost: %v", err)
		}
		return nil
	})
}
