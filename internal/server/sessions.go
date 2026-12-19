package server

import (
	"crypto/rand"
	"encoding/base64"
	"sync"
	"time"
)

const (
	sessionCookieName = "filecloud_session"
	defaultSessionTTL = 12 * time.Hour
)

type session struct {
	Username string
	DataDir  string
	CSRF     string
	LastSeen time.Time
}

// sessionStore hält alle Sitzungen im Speicher. Nach einem Neustart sind
// alle Sitzungen beendet.
type sessionStore struct {
	mu          sync.Mutex
	sessions    map[string]*session
	ttl         time.Duration
	now         func() time.Time
	lastCleanup time.Time
}

func newSessionStore(ttl time.Duration, now func() time.Time) *sessionStore {
	return &sessionStore{
		sessions: make(map[string]*session),
		ttl:      ttl,
		now:      now,
	}
}

func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (s *sessionStore) Create(dataDir, username string) (string, session, error) {
	token, err := randomToken()
	if err != nil {
		return "", session{}, err
	}
	csrf, err := randomToken()
	if err != nil {
		return "", session{}, err
	}
	now := s.now()
	sess := &session{
		Username: username,
		DataDir:  dataDir,
		CSRF:     csrf,
		LastSeen: now,
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cleanupLocked(now, len(s.sessions) >= 1000)
	s.sessions[token] = sess
	return token, *sess, nil
}

// Get liefert eine gültige Sitzung und verlängert ihre Lebensdauer.
func (s *sessionStore) Get(token string) (session, bool) {
	if token == "" {
		return session{}, false
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[token]
	if !ok {
		return session{}, false
	}
	if now.Sub(sess.LastSeen) >= s.ttl {
		delete(s.sessions, token)
		return session{}, false
	}
	sess.LastSeen = now
	out := *sess
	s.cleanupLocked(now, false)
	return out, true
}

func (s *sessionStore) Delete(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, token)
}

// DeleteUser beendet alle Sitzungen eines Benutzers im angegebenen Datenordner.
func (s *sessionStore) DeleteUser(dataDir, username string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for token, sess := range s.sessions {
		if sess.Username == username && sess.DataDir == dataDir {
			delete(s.sessions, token)
		}
	}
}

func (s *sessionStore) cleanupLocked(now time.Time, force bool) {
	if !force && now.Sub(s.lastCleanup) < time.Minute {
		return
	}
	for token, sess := range s.sessions {
		if now.Sub(sess.LastSeen) >= s.ttl {
			delete(s.sessions, token)
		}
	}
	s.lastCleanup = now
}
