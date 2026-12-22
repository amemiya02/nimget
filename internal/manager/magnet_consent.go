package manager

import "github.com/amemiya02/nimget/internal/download"

// proxied is only called for a magnet that lacks consent, because finding the
// system proxy is not free.
func magnetProxyBlocked(item download.Item, proxied func() bool) bool {
	return item.SourceKind == download.SourceMagnet && !item.DirectConnectionAllowed && proxied()
}

func queuedMagnetPhase(item download.Item, proxied func() bool) download.Phase {
	if item.SourceKind != download.SourceMagnet || item.Status != download.StatusQueued {
		return item.Phase
	}
	if !hasMagnetPublication(item) && magnetProxyBlocked(item, proxied) {
		return download.PhaseProxyBlocked
	}
	return ""
}
