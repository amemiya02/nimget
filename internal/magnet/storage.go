package magnet

import (
	"context"
	"errors"
	"io"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
)

type fileStorage struct {
	recheck    bool        // the payload may hold pieces already
	touched    atomic.Bool // a byte came, or a failed read hid what is there
	file       payloadIO
	writeError chan error
	mu         sync.Mutex
	completed  []storage.Completion
}

type payloadIO interface {
	io.ReaderAt
	io.WriterAt
	Sync() error
	Close() error
}

// StagedPayload stays open until the torrent has stopped all payload access.
type StagedPayload interface {
	storage.ClientImpl
	WriteErrors() <-chan error
	Checkpoint() error
	// Untouched reports that the payload holds no piece: it was new, or a
	// check of every piece found none, and it got no byte since.
	Untouched() bool
	Close() error
}

func newPieceStorage(file payloadIO, recheck bool) StagedPayload {
	return &fileStorage{file: file, recheck: recheck, writeError: make(chan error, 1)}
}

func (s *fileStorage) WriteErrors() <-chan error { return s.writeError }
func (s *fileStorage) Checkpoint() error         { return s.file.Sync() }
func (s *fileStorage) Close() error              { return s.file.Close() }

func (s *fileStorage) Untouched() bool {
	if s.touched.Load() {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.recheck || len(s.completed) != 0 && !slices.ContainsFunc(s.completed, func(c storage.Completion) bool {
		return !c.Ok || c.Complete
	})
}

func (s *fileStorage) OpenTorrent(_ context.Context, info *metainfo.Info, _ metainfo.Hash) (storage.TorrentImpl, error) {
	if s.file == nil {
		return storage.TorrentImpl{}, errors.New("torrent storage requires a validated manifest")
	}
	s.completed = make([]storage.Completion, info.NumPieces())
	return storage.TorrentImpl{Piece: func(piece metainfo.Piece) storage.PieceImpl {
		return filePiece{storage: s, piece: piece}
	}}, nil
}

type filePiece struct {
	storage *fileStorage
	piece   metainfo.Piece
}

func (p filePiece) ReadAt(b []byte, off int64) (int, error) {
	limit := p.piece.Length()
	if off < 0 || off >= limit {
		return 0, io.EOF
	}
	part := b[:min(int64(len(b)), limit-off)]
	n, err := p.storage.file.ReadAt(part, p.piece.Offset()+off)
	if err != nil && !errors.Is(err, io.EOF) {
		p.storage.touched.Store(true)
	}
	if err == nil && len(part) < len(b) {
		err = io.EOF
	}
	return n, err
}

func (p filePiece) WriteAt(b []byte, off int64) (int, error) {
	if off < 0 || int64(len(b)) > p.piece.Length()-off {
		return 0, io.ErrShortWrite
	}
	p.storage.touched.Store(true)
	n, err := p.storage.file.WriteAt(b, p.piece.Offset()+off)
	if err != nil {
		select {
		case p.storage.writeError <- err:
		default:
		}
	}
	return n, err
}

func (p filePiece) setComplete(complete bool) error {
	s := p.storage
	s.mu.Lock()
	s.completed[p.piece.Index()] = storage.Completion{Ok: true, Complete: complete}
	s.mu.Unlock()
	return nil
}

func (p filePiece) MarkComplete() error    { return p.setComplete(true) }
func (p filePiece) MarkNotComplete() error { return p.setComplete(false) }

func (p filePiece) Completion() storage.Completion {
	s := p.storage
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.recheck {
		return storage.Completion{Ok: true, Complete: s.completed[p.piece.Index()].Complete}
	}
	return s.completed[p.piece.Index()]
}
