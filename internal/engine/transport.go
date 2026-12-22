package engine

import (
	"crypto/tls"
	"net"
	"net/http"
	"net/url"
	"time"
)

type proxyFunc = func(*http.Request) (*url.URL, error)

func newTransport(proxy proxyFunc) *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = proxy
	transport.DisableCompression = true
	transport.MaxIdleConnsPerHost = 16
	transport.ReadBufferSize = 256 << 10
	transport.WriteBufferSize = 32 << 10
	return transport
}

func newProbeClient(proxy proxyFunc) *http.Client {
	return &http.Client{Transport: newTransport(proxy)}
}

func newSegmentClient(workers int, proxy proxyFunc) *http.Client {
	workers = max(workers, 1)
	transport := newTransport(proxy)
	transport.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	transport.TLSClientConfig = &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"http/1.1"},
	}
	transport.ForceAttemptHTTP2 = false
	transport.MaxConnsPerHost = workers
	transport.MaxIdleConnsPerHost = workers
	return &http.Client{Transport: transport}
}
