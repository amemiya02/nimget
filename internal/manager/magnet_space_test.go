package manager

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/magnet"
	"github.com/amemiya02/nimget/internal/partialfile"
	"github.com/amemiya02/nimget/internal/testfixture"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

// A stage claims what its files lack on the disk. It used to claim the size less
// the verified bytes, which start at zero with every attempt, so a magnet that
// was refused once for lack of space wanted room for all of it from then on.
func TestStagedMagnetClaimsOnlyWhatItsFilesLack(t *testing.T) {
	const size = 8 << 20
	manifest := magnet.Manifest{Name: "album", Directory: true, Total: size, Files: []magnet.PayloadFile{
		{Path: []string{"notes.txt"}, Size: 1 << 10},
		{Path: []string{"disc", "movie.bin"}, Size: size - 1<<10, Offset: 1 << 10},
	}}
	type stageFunc func(root *os.Root, stage *download.MagnetObject, space *magnetSpace) (*download.MagnetObject, bool, error)
	for name, tc := range map[string]struct {
		open stageFunc
		big  string // the file that takes nearly all the space
	}{
		"file": {func(root *os.Root, stage *download.MagnetObject, space *magnetSpace) (*download.MagnetObject, bool, error) {
			payload, stage, fresh, err := openMagnetStage(root, stage, manifest, space, "")
			if err == nil {
				err = payload.Close()
			}
			return stage, fresh, err
		}, ""},
		"directory": {func(root *os.Root, stage *download.MagnetObject, space *magnetSpace) (*download.MagnetObject, bool, error) {
			entries, err := magnetDirectoryEntries(manifest)
			if err != nil {
				return nil, false, err
			}
			payload, stage, fresh, err := openMagnetDirectoryStage(root, stage, manifest, entries, space, "")
			if err == nil {
				err = payload.Close()
			}
			return stage, fresh, err
		}, filepath.Join("disc", "movie.bin")},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			attempt := func(stage *download.MagnetObject) (int64, *download.MagnetObject, bool, error) {
				space := &magnetSpace{dir: dir, total: size, job: new(job)}
				stage, fresh, err := tc.open(root, stage, space)
				if space.release != nil {
					space.release()
				}
				return space.missing.Load(), stage, fresh, err
			}
			_, stage, fresh, err := attempt(nil)
			if err != nil || !fresh {
				t.Fatalf("new stage: fresh=%v, %v", fresh, err)
			}
			file, err := os.OpenFile(filepath.Join(dir, stage.Name, tc.big), os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := file.WriteAt(bytes.Repeat([]byte{7}, size*3/4), 0); err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(file.Sync(), file.Close()); err != nil {
				t.Fatal(err)
			}

			for range 2 { // the attempt after a refusal wants no more than the one before
				missing, _, fresh, err := attempt(stage)
				if err != nil || fresh {
					t.Fatalf("resumed stage: fresh=%v, %v", fresh, err)
				}
				if missing > size/4+size/16 {
					t.Fatalf("a stage with three quarters of its bytes claims %d of %d", missing, size)
				}
			}

			// Without the saved files, all of it is missing again.
			if err := os.RemoveAll(filepath.Join(dir, stage.Name)); err != nil {
				t.Fatal(err)
			}
			free := testfixture.FillDisk(t, dir)
			if _, _, _, err := attempt(stage); !errors.Is(err, download.ErrDiskSpace) {
				t.Fatalf("a lost stage on a full disk = %v; want ErrDiskSpace", err)
			}
			if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
				t.Fatalf("a refused stage left %v behind (%v)", left, err)
			}
			free()
			if _, _, fresh, err := attempt(stage); err != nil || !fresh {
				t.Fatalf("replaced stage: fresh=%v, %v", fresh, err)
			}
		})
	}
}

// A stage that could not be created used to stay behind, because the file that
// failed was not yet recorded as its own. The files before it have their space
// by then, so the claim must not count them any more.
func TestFailedMagnetStageLeavesNothing(t *testing.T) {
	const size = 512 << 10
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	manifest := magnet.Manifest{Name: "album", Directory: true, Total: 2 * size, Files: []magnet.PayloadFile{
		{Path: []string{"a.bin"}, Size: size},
		{Path: []string{"disc", "b.bin"}, Size: size, Offset: size},
	}}
	entries, err := magnetDirectoryEntries(manifest)
	if err != nil {
		t.Fatal(err)
	}
	entries[len(entries)-1].Size = -1 // no file system can do that
	space := &magnetSpace{dir: dir, total: manifest.Total, job: new(job)}
	if _, _, _, err := openMagnetDirectoryStage(root, nil, manifest, entries, space, ""); err == nil {
		t.Fatal("the stage was created")
	}
	space.release()
	if missing := space.missing.Load(); missing > size+size/8 {
		t.Errorf("%d bytes claimed after one of two files of %d bytes got its space", missing, size)
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("left behind: %v, %v", left, err)
	}
}

// Earlier versions left a stage empty until its first byte came.
func TestEmptyMagnetStageGetsItsSpace(t *testing.T) {
	const size = 4 << 20
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	rootID, err := partialfile.RootIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	const name = ".nimget-magnet-old.part"
	file, object, err := partialfile.OpenRooted(root, name, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	space := &magnetSpace{dir: dir, total: size, job: new(job)}
	stage := &download.MagnetObject{RootID: rootID, Name: name, ID: object.ID}
	payload, _, fresh, err := openMagnetStage(root, stage, magnet.Manifest{Total: size}, space, "")
	if err != nil || fresh {
		t.Fatalf("fresh=%v, %v", fresh, err)
	}
	defer payload.Close()
	if info, err := root.Stat(name); err != nil || info.Size() != size {
		t.Fatalf("the resumed file: %v, %v", info, err)
	}
	if !payload.Untouched() {
		t.Error("an empty file is hashed in full")
	}
	released := false
	release := space.release
	space.release = func() { released = true; release() }
	(&magnetOutput{space: space}).close()
	if !released {
		t.Error("a magnet that ended still claims its space")
	}
}

// After a restart nobody knows whether the staged files hold pieces, so the
// first run checks them. Without a peer, the runs after it need no check.
func TestMagnetIsHashedOnceAfterARestart(t *testing.T) {
	m, root := newBatchManager(t, time.Second, nil)
	m.magnets = magnet.NewRunner(m.global, m.torrentUpload, magnet.Options{LoopbackOnly: true, StallTimeout: 2 * time.Second})
	payload := make([]byte, 2<<20)
	for i := range payload {
		payload[i] = 1 // zeros would match the empty file
	}
	info := metainfo.Info{Name: "film.bin", PieceLength: 256 << 10, Length: int64(len(payload))}
	if err := info.GeneratePieces(func(metainfo.FileInfo) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(payload)), nil
	}); err != nil {
		t.Fatal(err)
	}
	encoded, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	meta := metainfo.MetaInfo{InfoBytes: encoded}
	var metadata bytes.Buffer
	if err := meta.Write(&metadata); err != nil {
		t.Fatal(err)
	}
	item, err := m.addMagnet(t.Context(), download.Request{URL: "magnet:?xt=urn:btih:" + meta.HashInfoBytes().HexString(), Directory: root})
	if err != nil {
		t.Fatal(err)
	}
	task := m.tasks[item.ID]
	if err := m.checkpointMagnetMetadata(task, metadata.Bytes()); err != nil {
		t.Fatal(err)
	}
	for _, run := range []string{"first", "after a restart"} {
		task.untouched = ""
		task.job = new(job)
		stored, err := m.repo.Get(t.Context(), item.ID)
		if err != nil {
			t.Fatal(err)
		}
		var stall *download.MagnetError
		if err := m.runMagnet(t.Context(), task, stored); !errors.As(err, &stall) || stall.Reason != download.FailureMagnetPeersStalled {
			t.Fatalf("%s: %v", run, err)
		}
		if stage := task.item.Magnet.Stage; stage == nil || task.untouched != stage.Name {
			t.Errorf("%s: untouched = %q, staged %+v", run, task.untouched, stage)
		}
	}
}

// A magnet that found no peer has nothing to hash when it runs again, however
// large it is.
func TestMagnetWithoutAByteIsNotHashed(t *testing.T) {
	m, root := newBatchManager(t, time.Second, nil)
	for name, manifest := range map[string]magnet.Manifest{
		"file":      {Name: "film.bin", Total: 2 << 20, Files: []magnet.PayloadFile{{Path: []string{"film.bin"}, Size: 2 << 20}}},
		"directory": {Name: "album", Directory: true, Total: 2 << 20, Files: []magnet.PayloadFile{{Path: []string{"a.bin"}, Size: 2 << 20}}},
	} {
		item, err := m.addMagnet(t.Context(), download.Request{
			URL: "magnet:?xt=urn:btih:" + strings.Repeat(map[string]string{"file": "a", "directory": "b"}[name], 40), Directory: root,
		})
		if err != nil {
			t.Fatal(err)
		}
		task := m.tasks[item.ID]
		task.job = new(job)
		var entries []download.MagnetEntry
		if manifest.Directory {
			if entries, err = magnetDirectoryEntries(manifest); err != nil {
				t.Fatal(err)
			}
		}
		for _, untouched := range []bool{true, true, false} {
			out, payload, err := m.prepareMagnet(t.Context(), task, manifest.Name, manifest, entries, []byte("metadata"))
			if err != nil {
				t.Fatal(err)
			}
			if payload.Untouched() != untouched {
				t.Errorf("%s: untouched = %v", name, !untouched)
			}
			task.untouched = map[bool]string{true: out.stage.Name}[untouched && task.untouched == ""]
			_ = payload.Close()
			out.close()
		}
	}
}
