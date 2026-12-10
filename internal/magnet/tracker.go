package magnet

import (
	"context"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/tracker"
)

// Own discovery contexts per attempt so network requests stop before the
// torrent is dropped, including when other tasks still use the client.
func discover(ctx context.Context, client *torrent.Client, tor *torrent.Torrent, hints []string, hashes []metainfo.Hash, dhtReady <-chan struct{}) func() {
	ctx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	for _, hint := range hints {
		for _, hash := range hashes {
			workers.Go(func() { announce(ctx, client, tor, hint, hash) })
		}
	}
	for _, server := range client.DhtServers() {
		if server, ok := server.(torrent.AnacrolixDhtServerWrapper); ok {
			for _, hash := range hashes {
				workers.Go(func() { lookupDHT(ctx, server.Server, tor, hash, dhtReady) })
			}
		}
	}
	return func() {
		cancel()
		workers.Wait()
	}
}

func announce(ctx context.Context, client *torrent.Client, tor *torrent.Torrent, hint string, hash metainfo.Hash) {
	peerTracker, err := tracker.NewClient(hint, tracker.NewClientOpts{Slogger: slog.New(slog.DiscardHandler)})
	if err != nil {
		return
	}
	defer peerTracker.Close()
	req := tracker.AnnounceRequest{
		InfoHash: hash, PeerId: client.PeerID(), Port: uint16(client.LocalPort()),
		NumWant: 100, Left: -1, Event: tracker.Started,
	}
	for ctx.Err() == nil {
		if info := tor.Info(); info != nil {
			if manifest, err := readManifest(info); err == nil {
				req.Downloaded = verifiedBytes(tor, manifest)
				req.Left = manifest.Total - req.Downloaded
			}
		}
		attempt, cancel := context.WithTimeout(ctx, tracker.DefaultTrackerAnnounceTimeout)
		reply, err := peerTracker.Announce(attempt, req, tracker.AnnounceOpt{})
		cancel()
		next := time.Minute
		if err == nil && ctx.Err() == nil {
			req.Event = tracker.None
			next = max(30*time.Second, time.Duration(reply.Interval)*time.Second)
			addDiscoveredPeers(tor, torrent.PeerSourceTracker, len(reply.Peers), func(i int) (net.IP, int, []byte) {
				p := reply.Peers[i]
				return p.IP, p.Port, p.ID
			})
		}
		if !sleepContext(ctx, next) {
			return
		}
	}
}

func addDiscoveredPeers(tor *torrent.Torrent, source torrent.PeerSource, count int, peerAt func(int) (net.IP, int, []byte)) {
	peers := make([]torrent.PeerInfo, 0, min(count, 200))
	for i := range count {
		ip, port, id := peerAt(i)
		addr := validPeerAddress(ip, port)
		if addr == nil {
			continue
		}
		p := torrent.PeerInfo{Addr: addr, Source: source}
		copy(p.Id[:], id)
		peers = append(peers, p)
		if len(peers) == cap(peers) {
			break
		}
	}
	tor.AddPeers(peers)
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	select {
	case <-ctx.Done():
		timer.Stop()
		return false
	case <-timer.C:
		return true
	}
}

func validPeerAddress(rawIP net.IP, port int) *net.TCPAddr {
	ip, ok := netip.AddrFromSlice(rawIP)
	ip = ip.Unmap()
	if !ok || ip.IsUnspecified() || ip.IsMulticast() || port < 1 || port > 65535 {
		return nil
	}
	return &net.TCPAddr{IP: ip.AsSlice(), Port: port}
}
