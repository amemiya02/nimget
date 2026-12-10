package main

import (
	"context"

	"github.com/amemiya02/nimget/internal/manager"
	"github.com/amemiya02/nimget/internal/pairing"
)

func (d *Desktop) ExtensionPairings() ([]pairing.Record, error) {
	return withManager(d, func(*manager.Manager) ([]pairing.Record, error) {
		return d.svc.ListExtensionPairings(context.Background())
	})
}

func (d *Desktop) ApproveExtensionPairing(id, code string) error {
	return d.do(func(*manager.Manager) error { return d.svc.ApproveExtensionPairing(context.Background(), id, code) })
}

func (d *Desktop) DenyExtensionPairing(id string) error {
	return d.do(func(*manager.Manager) error { return d.svc.DenyExtensionPairing(context.Background(), id) })
}

func (d *Desktop) RevokeExtensionPairing(id string) error {
	return d.do(func(*manager.Manager) error { return d.svc.RevokeExtensionPairing(context.Background(), id) })
}

func (d *Desktop) DeleteExtensionPairing(id string) error {
	return d.do(func(*manager.Manager) error { return d.svc.DeleteExtensionPairing(context.Background(), id) })
}
