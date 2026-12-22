package manager

import (
	"context"
	"errors"
	"fmt"

	"github.com/amemiya02/nimget/internal/download"
)

var errMagnetDuplicate = errors.New("torrent already has a download task")

func isMagnetOwner(item download.Item) bool {
	return item.Magnet != nil && item.Status != download.StatusCompleted && item.DuplicateOf == ""
}

func matchesMagnetClaim(item download.Item, claim download.TorrentIdentity) bool {
	if !isMagnetOwner(item) {
		return false
	}
	source := item.Magnet
	if source.Verified != nil {
		return source.Verified.Contains(claim)
	}
	// An unverified second claim could be false. Only deduplicate identical
	// claims until the metadata has proven their relationship.
	return source.TorrentIdentity == claim
}

// reconcileMagnetIdentity runs before payload storage can be opened. The
// manager lock makes this decision indivisible from submission and scheduling.
func (m *Manager) reconcileMagnetIdentity(ctx context.Context, t *task, verified download.TorrentIdentity) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	owner := t
	var matching []*task
	for _, other := range m.order {
		if !isMagnetOwner(other.item) || !verified.Contains(other.item.Magnet.TorrentIdentity) {
			continue
		}
		matching = append(matching, other)
		// Keep a prior reservation or verified owner, including work saved by
		// older versions that did not persist verified aliases separately.
		if owner.item.Destination == "" && owner.item.Magnet.Verified == nil && (other.item.Destination != "" || other.item.Magnet.Verified != nil) {
			owner = other
		}
	}
	if known := owner.item.Magnet.Verified; known != nil && *known == verified && len(matching) == 1 {
		return nil
	}
	now := m.opts.Now().UTC()
	changed := []download.Item{owner.view()}
	source := *owner.item.Magnet
	source.Verified = &verified
	changed[0].Magnet, changed[0].UpdatedAt = &source, now
	for _, other := range matching {
		if other == owner {
			continue
		}
		item := other.view()
		source := *item.Magnet
		source.DuplicateOf = owner.item.ID
		item.Magnet, item.DuplicateOf = &source, owner.item.ID
		item.Status, item.Phase, item.Recovery, item.UpdatedAt = download.StatusFailed, "", "", now
		clearFailure(&item)
		item.Error = fmt.Sprintf("This torrent already has a download task (%s).", owner.item.ID)
		changed = append(changed, item)
	}
	// Storing a duplicate as failed also stops its runner.
	if err := m.update(ctx, changed...); err != nil {
		return err
	}
	if owner != t {
		return errMagnetDuplicate
	}
	return nil
}
