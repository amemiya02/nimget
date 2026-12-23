//go:build !windows && !darwin

package power

// KeepAwake does nothing: only the CLI runs here, mostly on servers.
func KeepAwake(string) (release func(), err error) { return func() {}, nil }
