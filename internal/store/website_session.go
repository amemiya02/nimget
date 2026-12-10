package store

import (
	"errors"

	"github.com/amemiya02/nimget/internal/download"
)

func (s *SQLite) encodeWebsiteSession(session *download.WebsiteSession) (string, error) {
	if session == nil {
		return "", nil
	}
	if s.sealer == nil {
		return "", errors.New("no website session sealer")
	}
	return s.sealJSON(session)
}

func (s *SQLite) decodeWebsiteSession(sealed string) (*download.WebsiteSession, error) {
	if sealed == "" || s.sealer == nil {
		return nil, nil
	}
	session, ok, err := openJSON[download.WebsiteSession](s, sealed, func(error) error {
		return errors.New("invalid stored website session")
	})
	if err != nil || !ok {
		return nil, err
	}
	return &session, nil
}
