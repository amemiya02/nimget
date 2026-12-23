//go:build !windows

package testfixture

import "testing"

// RequireOrdinaryFile checks nothing outside Windows.
func RequireOrdinaryFile(*testing.T, string) {}
