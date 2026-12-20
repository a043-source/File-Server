package server

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

const (
	sessionCookieName  = "filecloud_session"
	defaultSessionTTL  = 12 * time.Hour
	sessionsFileName   = "sessions.json"
	sessionTouchMinGap = time.Minute
)

type session struct {
	Username string
	DataDir  string
	CSRF     string
	LastSeen time.Time
}

// storedSession ist der Eintrag in sessions.json. Der Schlüssel in der Datei
// ist der SHA-256-Hash des Sitzungs-Tokens; das Token selbst wird nicht
// gespeichert.
type storedSession struct {
	Username string    `json:"username"`
	CSRF     string    `json:"csrf"`
	LastSeen time.Time `json:"last_seen"`
}

type sessionFile struct {
	Sessions map[string]storedSession `json:"sessions"`
}

// sessionStore hält alle Sitzungen im Speicher und schreibt sie in
// <Datenordner>/sessions.json. Dadurch bleiben Anmeldungen nach einem
// Neustart oder einem Modul-Update erhalten.
type sessionStore struct {
	mu          sync.Mutex
	sessions    map[string]*session // Schlüssel: Token-Hash
	ttl         time.Duration
	now         func() time.Time
	lastCleanup time.Time
	logger      *log.Logger
}

func newSessionStore(ttl time.Duration, now func() time.Time) *sessionStore {
	return newStoredSessionStore(ttl, now, nil)
}

func newStoredSessionStore(ttl time.Duration, now func() time.Time, logger *log.Logger) *sessionStore {
	return &sessionStore{
		sessions: make(map[string]*session),
		ttl:      ttl,
		now:      now,
		logger:   logger,
	}
}

func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func sessionsPath(dir string) string {
	return filepath.Join(dir, sessionsFileName)
}

func (s *sessionStore) logf(format string, args ...any) {
	if s.logger != nil {
		s.logger.Printf(format, args...)
	}
}

// loadLocked liest sessions.json eines Datenordners in den Speicher. Fehlt
// die Datei, ist das kein Fehler.
func (s *sessionStore) loadLocked(dir string) {
	data, err := os.ReadFile(sessionsPath(dir))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			s.logf("Sitzungen konnten nicht gelesen werden: %v", err)
		}
		return
	}
	var f sessionFile
	if err := json.Unmarshal(data, &f); err != nil {
		s.logf("sessions.json ist ungültig: %v", err)
		return
	}
	now := s.now()
	for key, stored := range f.Sessions {
		if key == "" || stored.Username == "" {
			continue
		}
		if now.Sub(stored.LastSeen) >= s.ttl {
			continue
		}
		if _, exists := s.sessions[key]; exists {
			continue
		}
		s.sessions[key] = &session{
			Username: stored.Username,
			DataDir:  dir,
			CSRF:     stored.CSRF,
			LastSeen: stored.LastSeen,
		}
	}
}

// saveLocked schreibt alle Sitzungen eines Datenordners atomar in
// sessions.json (Rechte 0600).
func (s *sessionStore) saveLocked(dir string) error {
	f := sessionFile{Sessions: make(map[string]storedSession)}
	for key, sess := range s.sessions {
		if sess.DataDir != dir {
			continue
		}
		f.Sessions[key] = storedSession{
			Username: sess.Username,
			CSRF:     sess.CSRF,
			LastSeen: sess.LastSeen,
		}
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writeSessionsAtomic(sessionsPath(dir), data, 0o600)
}

func writeSessionsAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".sessions-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	done := false
	defer func() {
		if !done {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	done = true
	_ = os.Chmod(path, perm)
	syncSessionsDir(dir)
	return nil
}

func syncSessionsDir(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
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
	s.loadLocked(dataDir)
	s.cleanupLocked(now, len(s.sessions) >= 1000)
	key := hashToken(token)
	s.sessions[key] = sess
	if err := s.saveLocked(dataDir); err != nil {
		delete(s.sessions, key)
		return "", session{}, err
	}
	return token, *sess, nil
}

// Get liefert eine gültige Sitzung und verlängert ihre Lebensdauer.
func (s *sessionStore) Get(dataDir, token string) (session, bool) {
	if token == "" {
		return session{}, false
	}
	now := s.now()
	key := hashToken(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[key]
	if !ok {
		s.loadLocked(dataDir)
		sess, ok = s.sessions[key]
	}
	if !ok {
		return session{}, false
	}
	if sess.DataDir != dataDir {
		return session{}, false
	}
	if now.Sub(sess.LastSeen) >= s.ttl {
		delete(s.sessions, key)
		if err := s.saveLocked(sess.DataDir); err != nil {
			s.logf("Sitzungen konnten nicht gespeichert werden: %v", err)
		}
		return session{}, false
	}
	// Die Datei wird höchstens einmal pro Minute aktualisiert, damit nicht
	// jede Anfrage auf die Platte schreibt.
	if now.Sub(sess.LastSeen) >= sessionTouchMinGap {
		sess.LastSeen = now
		if err := s.saveLocked(sess.DataDir); err != nil {
			s.logf("Sitzungen konnten nicht gespeichert werden: %v", err)
		}
	} else {
		sess.LastSeen = now
	}
	out := *sess
	s.cleanupLocked(now, false)
	return out, true
}

func (s *sessionStore) Delete(token string) {
	if token == "" {
		return
	}
	key := hashToken(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[key]
	if !ok {
		return
	}
	dir := sess.DataDir
	delete(s.sessions, key)
	if err := s.saveLocked(dir); err != nil {
		s.logf("Sitzungen konnten nicht gespeichert werden: %v", err)
	}
}

// DeleteUser beendet alle Sitzungen eines Benutzers im angegebenen Datenordner.
func (s *sessionStore) DeleteUser(dataDir, username string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked(dataDir)
	changed := false
	for key, sess := range s.sessions {
		if sess.Username == username && sess.DataDir == dataDir {
			delete(s.sessions, key)
			changed = true
		}
	}
	if !changed {
		return
	}
	if err := s.saveLocked(dataDir); err != nil {
		s.logf("Sitzungen konnten nicht gespeichert werden: %v", err)
	}
}

func (s *sessionStore) cleanupLocked(now time.Time, force bool) {
	if !force && now.Sub(s.lastCleanup) < time.Minute {
		return
	}
	dirty := map[string]bool{}
	for key, sess := range s.sessions {
		if now.Sub(sess.LastSeen) >= s.ttl {
			delete(s.sessions, key)
			dirty[sess.DataDir] = true
		}
	}
	s.lastCleanup = now
	dirs := make([]string, 0, len(dirty))
	for dir := range dirty {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	for _, dir := range dirs {
		if err := s.saveLocked(dir); err != nil {
			s.logf("Sitzungen konnten nicht gespeichert werden: %v", err)
		}
	}
}
