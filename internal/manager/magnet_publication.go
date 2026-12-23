package manager

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/amemiya02/nimget/internal/diskspace"
	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/magnet"
	"github.com/amemiya02/nimget/internal/partialfile"
	"github.com/amemiya02/nimget/internal/quarantine"
)

type magnetOutputError struct {
	reason string
	cause  error
}

func (e *magnetOutputError) Error() string {
	return e.reason + " " + e.cause.Error() + ". Retry after checking the save folder."
}
func (e *magnetOutputError) Unwrap() error { return e.cause }

func publicationError(err error) error {
	if err == nil {
		return nil
	}
	return &magnetOutputError{"Could not publish the verified magnet output.", err}
}

// publishMagnet seals the staged bytes and records the intent to move them.
// From then on only reconciliation may choose a final path or complete it.
func (m *Manager) publishMagnet(ctx context.Context, t *task, root *os.Root, stage download.MagnetObject, name string, manifest magnet.Manifest, sourceURL string) error {
	seal := sealMagnetFile
	if stage.Directory {
		seal = sealMagnetDirectory
	}
	if err := seal(ctx, root, &stage, manifest, sourceURL); err != nil {
		return publicationError(err)
	}
	item, err := m.recordPublication(ctx, t, root, stage, name)
	if err != nil {
		return publicationError(err)
	}
	m.publicationCheckpoint(download.MagnetPublicationRecorded, item)
	// Once the intent exists, finish the local move independently of a
	// shutdown or network-policy cancellation.
	return publicationError(m.reconcilePublication(context.WithoutCancel(ctx), t, root, true))
}

func (m *Manager) recordPublication(ctx context.Context, t *task, root *os.Root, stage download.MagnetObject, name string) (download.Item, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	item := t.view()
	if err := ctx.Err(); err != nil {
		return item, err
	}
	if err := m.checkMagnetRoot(item, root, stage.RootID); err != nil {
		return item, err
	}
	source := *item.Magnet
	source.Stage, source.Publication = &stage, &download.MagnetPublication{BaseName: name}
	item.Magnet, item.UpdatedAt = &source, m.opts.Now().UTC()
	if err := m.repo.UpdateMagnetCheckpoint(ctx, item); err != nil {
		return item, err
	}
	m.commit(item, false)
	return item, nil
}

func sealMagnetFile(ctx context.Context, root *os.Root, stage *download.MagnetObject, manifest magnet.Manifest, source string) error {
	file, actual, err := partialfile.OpenRooted(root, stage.Name, true, false)
	if err != nil {
		return err
	}
	defer file.Close()
	if actual != stagedObject(stage) {
		return errors.New("the staged file changed")
	}
	digest, err := manifest.VerifySingleFile(ctx, file)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	diskspace.Seal(file)
	if err := quarantine.MarkRooted(root, file, stage.Name, source); err != nil {
		return err
	}
	stage.Size, stage.Digest = manifest.Total, digest
	return errors.Join(file.Sync(), partialfile.SyncRoot(root))
}

func stagedObject(stage *download.MagnetObject) partialfile.Object {
	return partialfile.Object{ID: stage.ID, Directory: stage.Directory}
}

func (m *Manager) checkMagnetRoot(item download.Item, root *os.Root, expected string) error {
	dir, err := m.confineMagnetDirectory(item.Directory)
	if err != nil {
		return err
	}
	if !samePath(root.Name(), dir) {
		return errors.New("the magnet save directory changed")
	}
	opened, err := partialfile.RootIdentity(root)
	if err != nil {
		return err
	}
	current, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer current.Close()
	id, err := partialfile.RootIdentity(current)
	if err != nil {
		return err
	}
	if opened != expected || id != expected {
		return errors.New("the magnet save directory changed")
	}
	return nil
}

func (m *Manager) openMagnetRoot(dir string) (*os.Root, error) {
	confined, err := m.confineMagnetDirectory(dir)
	if err != nil {
		return nil, err
	}
	return os.OpenRoot(confined)
}

// startPublication finishes a move that an earlier run recorded, ahead of any
// network work. The caller holds m.mu.
func (m *Manager) startPublication(ctx context.Context, t *task) error {
	item := t.item
	item.Status, item.Phase, item.UpdatedAt = download.StatusRunning, "", m.opts.Now().UTC()
	clearFailure(&item)
	if err := m.update(ctx, item); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	m.claim(t, &job{cancel: cancel, local: true})
	m.wg.Go(func() {
		err := m.recoverPublication(ctx, t)
		m.finish(t, err, ctx.Err() != nil)
	})
	return nil
}

// recoverPublication runs as the task's job.
func (m *Manager) recoverPublication(ctx context.Context, t *task) error {
	root, err := m.openMagnetRoot(m.itemOf(t).Directory)
	if err != nil {
		return publicationError(err)
	}
	defer root.Close()
	return publicationError(m.reconcilePublication(ctx, t, root, false))
}

func (m *Manager) itemOf(t *task) download.Item {
	m.mu.Lock()
	defer m.mu.Unlock()
	return t.view()
}

func hasMagnetPublication(item download.Item) bool {
	return item.Magnet != nil && item.Magnet.Publication != nil
}

// reconcilePublication handles both sides of the move. A recorded identity
// can match exactly one location and the saved bytes must agree; sealed means
// this run has just verified them. It runs as the task's job.
func (m *Manager) reconcilePublication(ctx context.Context, t *task, root *os.Root, sealed bool) error {
	item := m.itemOf(t)
	stage := item.Magnet.Stage
	if stage == nil || stage.ID == "" || stage.Digest == "" ||
		!samePath(filepath.Dir(item.Destination), root.Name()) || samePath(stage.Name, filepath.Base(item.Destination)) {
		return errors.New("the saved publication record is inconsistent")
	}
	if err := m.checkMagnetRoot(item, root, stage.RootID); err != nil {
		return err
	}
	conflict := errors.New("the staged and final paths do not establish ownership of the verified output")
	expected := stagedObject(stage)
	for range 10000 {
		destName := filepath.Base(item.Destination)
		staged, stageMissing, err := inspectPublicationLeaf(root, stage.Name)
		if err != nil {
			return err
		}
		dest, destMissing, err := inspectPublicationLeaf(root, destName)
		if err != nil {
			return err
		}
		switch {
		case stageMissing && dest == expected:
			if err := verifyMagnetObject(ctx, root, destName, stage); err != nil {
				return err
			}
			return m.completePublication(ctx, t, root, destName)
		case staged != expected || dest == expected:
			return conflict
		}

		if !sealed {
			if err := verifyMagnetObject(ctx, root, stage.Name, stage); err != nil {
				return err
			}
			sealed = true
		}
		if !destMissing {
			if item, err = m.changePublicationName(ctx, t, root.Name()); err != nil {
				return err
			}
			continue
		}
		if err := partialfile.MoveRooted(root, stage.Name, destName, expected); errors.Is(err, os.ErrExist) {
			continue
		} else if err != nil {
			return fmt.Errorf("move verified output: %w", err)
		}
		m.publicationCheckpoint(download.MagnetPublicationMoved, item)
		dest, err = partialfile.InspectRooted(root, destName)
		if err != nil {
			return err
		}
		if dest != expected {
			return conflict
		}
		if stage.Directory {
			// The contents were verified before the move; check only that no
			// file joined or left the folder since.
			tree, err := openVerifiedTree(root, destName, stage)
			if err != nil {
				return err
			}
			_ = tree.Close()
		}
		return m.completePublication(ctx, t, root, destName)
	}
	return errors.New("no free destination for the magnet")
}

func inspectPublicationLeaf(root *os.Root, name string) (partialfile.Object, bool, error) {
	object, err := partialfile.InspectRooted(root, name)
	if errors.Is(err, os.ErrNotExist) {
		return object, true, nil
	}
	return object, false, err
}

func verifyFileDigest(ctx context.Context, f *os.File, size int64, expectedDigest string) error {
	digest, err := magnet.FileDigest(ctx, f, size)
	if err != nil {
		return err
	}
	if digest != expectedDigest {
		return errors.New("the download file contents changed")
	}
	return nil
}

func verifyMagnetObject(ctx context.Context, root *os.Root, name string, expected *download.MagnetObject) error {
	if expected.Directory {
		return verifyMagnetDirectory(ctx, root, name, expected)
	}
	f, actual, err := partialfile.OpenRooted(root, name, false, false)
	if err != nil {
		return err
	}
	defer f.Close()
	if actual != stagedObject(expected) {
		return errors.New("the download file was replaced")
	}
	return verifyFileDigest(ctx, f, expected.Size, expected.Digest)
}

// changePublicationName records the next free name after the current one was
// taken on disk.
func (m *Manager) changePublicationName(ctx context.Context, t *task, dir string) (download.Item, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	item := t.view()
	dest, err := m.magnetDestination(item.ID, dir, item.Magnet.Publication.BaseName)
	if err != nil {
		return item, err
	}
	item.Destination, item.Name, item.UpdatedAt = dest, filepath.Base(dest), m.opts.Now().UTC()
	if err := m.repo.UpdateMagnetCheckpoint(ctx, item); err != nil {
		return item, err
	}
	m.commit(item, false)
	return item, nil
}

func (m *Manager) completePublication(ctx context.Context, t *task, root *os.Root, name string) error {
	if err := partialfile.SyncRoot(root); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	item := t.view()
	if err := m.checkMagnetRoot(item, root, item.Magnet.Stage.RootID); err != nil {
		return err
	}
	source := *item.Magnet
	output := *source.Stage
	output.Name = name
	source.Output, source.Stage, source.Publication = &output, nil, nil
	source.Metadata = []byte{}
	item.Magnet = &source
	item.Status, item.Phase = download.StatusCompleted, ""
	item.Completed, item.UpdatedAt = item.Total, m.opts.Now().UTC()
	clearFailure(&item)
	if err := m.repo.UpdateMagnetCheckpoint(ctx, item); err != nil {
		return err
	}
	m.commit(item, true)
	return nil
}

func (m *Manager) publicationCheckpoint(step download.MagnetPublicationStep, item download.Item) {
	if checkpoint := m.opts.MagnetPublicationCheckpoint; checkpoint != nil {
		checkpoint(step, item)
	}
}

func (m *Manager) removeMagnetFiles(ctx context.Context, item download.Item) error {
	if item.Magnet == nil {
		return nil
	}
	object := item.Magnet.Stage
	if item.Status == download.StatusCompleted {
		object = item.Magnet.Output
		if object == nil {
			return &fileCleanupError{
				context: "download deleted, but its files were kept",
				cause:   errors.New("the saved record does not establish ownership"),
			}
		}
	}
	if object == nil {
		return nil
	}
	remove := func() error {
		root, err := m.openMagnetRoot(item.Directory)
		if err != nil {
			return err
		}
		defer root.Close()
		if err := m.checkMagnetRoot(item, root, object.RootID); err != nil {
			return err
		}
		return removeMagnetObject(ctx, root, object)
	}
	if err := remove(); err != nil {
		return &fileCleanupError{context: "download deleted, but its files were kept", cause: err}
	}
	return nil
}

func removeMagnetObject(ctx context.Context, root *os.Root, object *download.MagnetObject) error {
	slotName := ".nimget-cleanup-" + rand.Text()
	if err := partialfile.MkdirPrivate(root, slotName); err != nil {
		return err
	}
	slot, slotObject, err := partialfile.OpenRootedDirectory(root, slotName)
	if err != nil {
		return err
	}
	// A nonempty slot holds preserved data and must stay available.
	defer partialfile.RemovePrivateDirectory(root, slotName, slotObject)
	defer slot.Close()

	var entryErr error
	err = removeMagnetLeaf(root, object.Name, slot, "output", stagedObject(object), func() error {
		if object.Directory {
			entryErr = removeMagnetDirectoryEntries(ctx, slot, "output", object)
			// A nonempty directory will be restored even when its only
			// remaining entries were unknown to the original manifest.
			return nil
		}
		if object.Digest != "" {
			return verifyMagnetObject(ctx, slot, "output", object)
		}
		return nil
	})
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return errors.Join(entryErr, err)
}

// Never unlink through the original name after a separate ownership check.
// The exclusive move may pick up a replacement, so check the moved leaf and
// restore it by exclusive move if it does not belong to the task.
func removeMagnetLeaf(parent *os.Root, name string, slot *os.Root, held string, expected partialfile.Object, verify func() error) error {
	check := func(root *os.Root, leaf string) error {
		actual, err := partialfile.InspectRooted(root, leaf)
		if err != nil {
			return err
		}
		if expected.ID == "" || actual != expected {
			return errors.New("a download entry was replaced")
		}
		return nil
	}
	if err := check(parent, name); err != nil {
		return err
	}
	if err := partialfile.RenameRooted(parent, name, slot, held); err != nil {
		return err
	}
	err := check(slot, held)
	if err == nil {
		err = verify()
	}
	if err == nil {
		err = slot.Remove(held)
	}
	if err == nil {
		return nil
	}
	if restore := partialfile.RenameRooted(slot, held, parent, name); restore != nil {
		return errors.Join(err, fmt.Errorf("entry kept at %q: %w", filepath.Join(slot.Name(), held), restore))
	}
	return err
}
