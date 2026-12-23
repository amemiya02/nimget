package manager

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/amemiya02/nimget/internal/diskspace"
	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/magnet"
	"github.com/amemiya02/nimget/internal/partialfile"
	"github.com/amemiya02/nimget/internal/quarantine"
	"golang.org/x/text/unicode/norm"
)

func openMagnetDirectoryStage(root *os.Root, stage *download.MagnetObject, manifest magnet.Manifest, entries []download.MagnetEntry, space *magnetSpace, untouched string) (magnet.StagedPayload, *download.MagnetObject, bool, error) {
	rootID, err := partialfile.RootIdentity(root)
	if err != nil {
		return nil, nil, false, err
	}
	if stage != nil {
		if rootID != stage.RootID || !stage.Directory {
			return nil, nil, false, errors.New("the magnet save directory or staging record changed")
		}
		tree, err := openMagnetTree(root, stage.Name, stage)
		if err == nil {
			if err := tree.checkLayout(); err != nil || !sameMagnetEntries(entries, stage.Entries) {
				_ = tree.Close()
				return nil, nil, false, errors.Join(errors.New("the staged magnet directory changed"), err)
			}
			missing, err := tree.missing()
			if err = errors.Join(err, space.claim(missing)); err != nil {
				_ = tree.Close()
				return nil, nil, false, err
			}
			return directoryStorage(manifest, tree, stage.Entries, stage.Name == untouched), stage, false, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, nil, false, err
		}
	}
	if err := space.claim(space.total); err != nil {
		return nil, nil, false, err
	}
	name := ".nimget-magnet-" + rand.Text() + ".part"
	if err := root.Mkdir(name, 0o700); err != nil {
		return nil, nil, false, err
	}
	child, actual, err := partialfile.OpenRootedDirectory(root, name)
	if err != nil {
		return nil, nil, false, err
	}
	stage = &download.MagnetObject{RootID: rootID, Name: name, ID: actual.ID, Directory: true, Entries: entries}
	tree := newMagnetTree(child, entries)
	if err := errors.Join(tree.create(entries, space), partialfile.SyncRoot(root)); err != nil {
		_ = tree.Close()
		_ = removeMagnetObject(context.Background(), root, stage)
		return nil, nil, false, err
	}
	return directoryStorage(manifest, tree, entries, true), stage, true, nil
}

func directoryStorage(manifest magnet.Manifest, tree *magnetTree, entries []download.MagnetEntry, untouched bool) magnet.StagedPayload {
	return magnet.NewDirectoryStorage(manifest, tree.openFile, func() error {
		return tree.sync(entries)
	}, tree.Close, !untouched)
}

func sameMagnetEntries(a, b []download.MagnetEntry) bool {
	if len(a) != len(b) {
		return false
	}
	for i, entry := range a {
		if other := b[i]; entry.Path != other.Path || entry.Size != other.Size || entry.Directory != other.Directory {
			return false
		}
	}
	return true
}

func openMagnetTree(root *os.Root, name string, expected *download.MagnetObject) (*magnetTree, error) {
	child, actual, err := partialfile.OpenRootedDirectory(root, name)
	if err != nil {
		return nil, err
	}
	if actual != stagedObject(expected) {
		child.Close()
		return nil, errors.New("the download directory was replaced")
	}
	return newMagnetTree(child, expected.Entries), nil
}

func (t *magnetTree) checkLayout() error {
	if len(t.entries) == 0 {
		return errors.New("download directory ownership is unavailable")
	}
	// A mismatch in either direction prevents publishing a tree containing
	// files or directories added to the staging area by another process.
	var seen int
	var check func(root *os.Root, prefix string) error
	check = func(root *os.Root, prefix string) error {
		listing, err := root.Open(".")
		if err != nil {
			return err
		}
		files, err := listing.ReadDir(-1)
		_ = listing.Close()
		if err != nil {
			return err
		}
		for _, file := range files {
			rel := prefix + file.Name()
			entry := t.entries[rel]
			if entry.ID == "" {
				// HFS+/SMB may return NFD names for NFC torrent entries.
				if nfc := norm.NFC.String(rel); nfc != rel {
					entry = t.entries[nfc]
					if entry.ID != "" {
						rel = nfc
					}
				}
			}
			if entry.ID == "" {
				return errors.New("the download directory layout changed")
			}
			if entry.Directory {
				child, actual, err := partialfile.OpenRootedDirectory(root, file.Name())
				if err != nil {
					return err
				}
				if actual.ID != entry.ID || !actual.Directory {
					_ = child.Close()
					return errors.New("the download directory layout changed")
				}
				seen++
				err = check(child, rel+"/")
				_ = child.Close()
				if err != nil {
					return err
				}
				continue
			}
			actual, err := partialfile.InspectRooted(root, file.Name())
			if err != nil {
				return err
			}
			if actual.ID != entry.ID || actual.Directory {
				return errors.New("the download directory layout changed")
			}
			seen++
		}
		return nil
	}
	if err := check(t.root, ""); err != nil {
		return err
	}
	if seen != len(t.entries) {
		return errors.New("the download directory layout changed")
	}
	return nil
}

func magnetManifestDigest(entries []download.MagnetEntry) string {
	encoded, _ := json.Marshal(entries) // Entries contain only primitive values.
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

func sealMagnetDirectory(ctx context.Context, root *os.Root, stage *download.MagnetObject, manifest magnet.Manifest, source string) error {
	tree, err := openMagnetTree(root, stage.Name, stage)
	if err != nil {
		return err
	}
	defer tree.Close()
	if err := tree.checkLayout(); err != nil {
		return err
	}
	verified := make(map[string]string, len(stage.Entries))
	if err := manifest.VerifyDirectory(ctx, func(file magnet.PayloadFile, verify func(*os.File) (string, error)) error {
		rel := strings.Join(file.Path, "/")
		return tree.visit(rel, func(parent *os.Root, leaf string) (err error) {
			f, err := tree.openLeaf(parent, leaf, tree.entries[rel], true)
			if err != nil {
				return err
			}
			defer func() { err = errors.Join(err, f.Close()) }()
			digest, err := verify(f)
			if err != nil {
				return err
			}
			diskspace.Seal(f)
			if err := quarantine.MarkRooted(parent, f, leaf, source); err != nil {
				return err
			}
			verified[rel] = digest
			return f.Sync()
		})
	}); err != nil {
		return err
	}
	stage.Entries = append([]download.MagnetEntry(nil), stage.Entries...)
	for i := range stage.Entries {
		stage.Entries[i].Digest = verified[stage.Entries[i].Path]
	}
	stage.Size, stage.Digest = manifest.Total, magnetManifestDigest(stage.Entries)
	return errors.Join(tree.sync(stage.Entries), partialfile.SyncRoot(root))
}

// openVerifiedTree opens an output directory that still holds exactly the
// recorded files and folders. It does not read their contents.
func openVerifiedTree(root *os.Root, name string, expected *download.MagnetObject) (*magnetTree, error) {
	if expected.Digest != magnetManifestDigest(expected.Entries) {
		return nil, errors.New("the saved download directory manifest is inconsistent")
	}
	tree, err := openMagnetTree(root, name, expected)
	if err != nil {
		return nil, err
	}
	if err := tree.checkLayout(); err != nil {
		_ = tree.Close()
		return nil, err
	}
	return tree, nil
}

func verifyMagnetDirectory(ctx context.Context, root *os.Root, name string, expected *download.MagnetObject) error {
	tree, err := openVerifiedTree(root, name, expected)
	if err != nil {
		return err
	}
	defer tree.Close()
	files := make([]download.MagnetEntry, 0, len(expected.Entries))
	for _, entry := range expected.Entries {
		if !entry.Directory {
			files = append(files, entry)
		}
	}
	if len(files) <= 1 {
		for _, entry := range files {
			if err := tree.visit(entry.Path, func(parent *os.Root, leaf string) error {
				return tree.verifyLeaf(ctx, parent, leaf, entry)
			}); err != nil {
				return err
			}
		}
		return nil
	}
	// Hash files in parallel.
	vctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	ch := make(chan download.MagnetEntry)
	var wg sync.WaitGroup
	workers := min(max(1, runtime.GOMAXPROCS(0)), len(files))
	for range workers {
		wg.Go(func() {
			for entry := range ch {
				if vctx.Err() != nil {
					return
				}
				if err := tree.visit(entry.Path, func(parent *os.Root, leaf string) error {
					return tree.verifyLeaf(vctx, parent, leaf, entry)
				}); err != nil {
					cancel(err)
					return
				}
			}
		})
	}
feed:
	for _, entry := range files {
		select {
		case ch <- entry:
		case <-vctx.Done():
			break feed
		}
	}
	close(ch)
	wg.Wait()
	return context.Cause(vctx)
}

func (t *magnetTree) verifyLeaf(ctx context.Context, parent *os.Root, leaf string, entry download.MagnetEntry) error {
	file, err := t.openLeaf(parent, leaf, entry, false)
	if err != nil {
		return err
	}
	defer file.Close()
	return verifyFileDigest(ctx, file, entry.Size, entry.Digest)
}

func removeMagnetDirectoryEntries(ctx context.Context, slot *os.Root, name string, object *download.MagnetObject) error {
	tree, err := openMagnetTree(slot, name, object)
	if err != nil {
		return err
	}
	var cleanupErr error
	for i := len(object.Entries) - 1; i >= 0; i-- {
		if err := ctx.Err(); err != nil {
			cleanupErr = errors.Join(cleanupErr, err)
			break
		}
		entry := object.Entries[i]
		if entry.ID == "" {
			continue
		}
		if entry.Directory {
			tree.evictDir(entry.Path)
		}
		err := tree.visit(entry.Path, func(parent *os.Root, leaf string) error {
			held := "entry-" + strconv.Itoa(i)
			expected := partialfile.Object{ID: entry.ID, Directory: entry.Directory}
			return removeMagnetLeaf(parent, leaf, slot, held, expected, func() error {
				if entry.Digest != "" {
					return tree.verifyLeaf(ctx, slot, held, entry)
				}
				return nil
			})
		})
		if !errors.Is(err, os.ErrNotExist) && cleanupErr == nil {
			cleanupErr = err
		}
	}
	return errors.Join(cleanupErr, tree.Close())
}
