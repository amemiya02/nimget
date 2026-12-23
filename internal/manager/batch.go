package manager

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/httporigin"
	"github.com/amemiya02/nimget/internal/magnet"
)

// batchProbes is how many servers a batch asks for file names at once.
const batchProbes = 8

// AddAll queues reqs in their order and reports the outcome of each, also in
// order. It asks several servers for file names at once, and one that did not
// answer only once, so dead links do not hold up the others.
func (m *Manager) AddAll(ctx context.Context, reqs []download.Request, report func(download.Item, error)) {
	var silent sync.Map // servers that did not answer
	ask := m.inspectWithin(m.opts.InspectTimeout)
	inspect := func(ctx context.Context, rawURL string, headers http.Header) (download.Remote, error) {
		if _, ok := silent.Load(serverOf(rawURL)); ok {
			return download.Remote{}, download.ErrStalled
		}
		remote, err := ask(ctx, rawURL, headers)
		// A request error means no response. Its URL is where the redirects led.
		var request *url.Error
		if connectionLost(err) && errors.As(err, &request) {
			silent.Store(serverOf(request.URL), nil)
		}
		return remote, err
	}

	type placed struct {
		placement
		err error
	}
	f := new(folders)
	ready := make([]chan placed, len(reqs))
	for i := range ready {
		ready[i] = make(chan placed, 1)
	}
	var next atomic.Int64
	var workers sync.WaitGroup
	defer workers.Wait()
	for range min(batchProbes, len(reqs)) {
		workers.Go(func() {
			for i := next.Add(1) - 1; i < int64(len(reqs)); i = next.Add(1) - 1 {
				var p placed
				if !magnet.IsLink(strings.TrimSpace(reqs[i].URL)) {
					p.placement, p.err = m.place(ctx, f, reqs[i], inspect, "")
				}
				ready[i] <- p
			}
		})
	}
	for i, req := range reqs {
		p := <-ready[i]
		var item download.Item
		err := p.err
		switch {
		case err != nil:
		case magnet.IsLink(strings.TrimSpace(req.URL)):
			item, err = m.addMagnet(ctx, req)
		default:
			item, err = m.enqueue(ctx, f, p.placement, m.create)
		}
		report(item, err)
	}
}

// serverOf names the server of rawURL. Another port of its host is another server.
func serverOf(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return httporigin.Key(u)
}
