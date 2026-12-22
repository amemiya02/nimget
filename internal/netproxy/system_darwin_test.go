//go:build darwin

package netproxy

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A failed refresh must not turn into direct connections past the user's proxy.
func TestFailedRefreshKeepsTheKnownProxy(t *testing.T) {
	sys.cached.Store(nil)
	t.Cleanup(func() { sys.cached.Store(nil) })
	for _, key := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy"} {
		t.Setenv(key, "")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	scutil := func(script string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "scutil"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	proxy := Func(func() Config { return Config{} })
	req, _ := http.NewRequest(http.MethodGet, "https://example.com/file", nil)
	check := func(when string) {
		t.Helper()
		if u, err := proxy(req); err != nil || u == nil || u.Host != "proxy.example:3128" {
			t.Fatalf("%s: proxy = %v, %v", when, u, err)
		}
		if !Effective(Config{}) {
			t.Fatalf("%s: direct traffic is allowed", when)
		}
	}

	scutil("printf '<dictionary> {\\n  HTTPSEnable : 1\\n  HTTPSPort : 3128\\n  HTTPSProxy : proxy.example\\n}\\n'\n")
	check("first read")

	scutil("exit 1\n")
	stale := &cachedSystem{s: sys.cached.Load().s, at: time.Now().Add(-2 * cacheTTL)}
	sys.cached.Store(stale)
	check("stale read")
	for deadline := time.Now().Add(5 * time.Second); sys.cached.Load() == stale; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the settings were not refreshed")
		}
	}
	check("after a failed refresh")
}

func TestReadSystemDarwin(t *testing.T) {
	if _, err := readSystem(); err != nil {
		t.Fatalf("readSystem: %v", err)
	}

	sys.cached.Store(nil) // force a fresh read
	t.Cleanup(func() {
		sys.cached.Store(nil)
	})

	req, _ := http.NewRequest(http.MethodGet, "https://example.com/", nil)
	u, err := Func(func() Config { return Config{Mode: ModeSystem} })(req)
	if err != nil {
		t.Fatal(err)
	}
	if u != nil && u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5" {
		t.Errorf("unsupported proxy scheme in %v", u)
	}
	t.Logf("system proxy for https://example.com/: %v", u)
}
