// Package users verwaltet Benutzer, Passwort-Hashes und users.json.
package users

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
)

// Rolle eines Benutzers.
type Role string

const (
	RoleAdmin Role = "admin"
	RoleUser  Role = "user"
)

var (
	ErrInvalidUsername    = errors.New("ungültiger Benutzername")
	ErrInvalidPassword    = errors.New("ungültiges Passwort")
	ErrInvalidRole        = errors.New("ungültige Rolle")
	ErrUserExists         = errors.New("Benutzer existiert bereits")
	ErrUserNotFound       = errors.New("Benutzer nicht gefunden")
	ErrInvalidCredentials = errors.New("Anmeldung fehlgeschlagen")
	ErrLastAdmin          = errors.New("letzter Administrator")
	ErrUsersExist         = errors.New("es gibt bereits Benutzer")
)

var usernamePattern = regexp.MustCompile(`^[a-z0-9_-][a-z0-9._-]{1,31}$`)

// User wird in users.json gespeichert. Ein Klartext-Passwort wird nie gespeichert.
type User struct {
	Username     string    `json:"username"`
	PasswordHash string    `json:"password_hash"`
	Role         Role      `json:"role"`
	CreatedAt    time.Time `json:"created_at"`
}

type userFile struct {
	Users []User `json:"users"`
}

// ValidateUsername prüft die Regeln für Benutzernamen.
func ValidateUsername(name string) error {
	if !usernamePattern.MatchString(name) {
		return ErrInvalidUsername
	}
	return nil
}

// ValidatePassword verlangt mindestens 8 Zeichen und höchstens 72 Bytes (bcrypt).
func ValidatePassword(password string) error {
	if utf8.RuneCountInString(password) < 8 || len(password) > 72 {
		return ErrInvalidPassword
	}
	return nil
}

// ValidateRole prüft die Rolle.
func ValidateRole(role string) error {
	if Role(role) != RoleAdmin && Role(role) != RoleUser {
		return ErrInvalidRole
	}
	return nil
}

// Store kapselt alle Zugriffe auf users.json.
type Store struct {
	mu sync.Mutex
}

// NewStore erstellt einen Benutzerspeicher.
func NewStore() *Store {
	return &Store{}
}

var (
	dummyOnce sync.Once
	dummyHash []byte
)

// dummyCompare verbraucht ähnlich viel Zeit wie ein echter Vergleich.
// Dadurch verrät die Antwortzeit nicht, ob ein Benutzername existiert.
func dummyCompare(password string) {
	dummyOnce.Do(func() {
		dummyHash, _ = bcrypt.GenerateFromPassword([]byte("nur-fuer-den-zeitausgleich"), bcrypt.DefaultCost)
	})
	_ = bcrypt.CompareHashAndPassword(dummyHash, []byte(password))
}

func filePath(dir string) string {
	return filepath.Join(dir, "users.json")
}

func load(dir string) (*userFile, error) {
	data, err := os.ReadFile(filePath(dir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &userFile{Users: []User{}}, nil
		}
		return nil, err
	}
	var f userFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("users.json ist ungültig: %w", err)
	}
	if f.Users == nil {
		f.Users = []User{}
	}
	return &f, nil
}

func save(dir string, f *userFile) error {
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writeFileAtomic(filePath(dir), data, 0o600)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".users-*.tmp")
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
	// fsync, damit der Inhalt vor dem Umbenennen sicher auf dem Datenträger ist.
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
	syncDir(dir)
	return nil
}

func syncDir(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}

func newUser(username, hash string, role Role) User {
	return User{
		Username:     username,
		PasswordHash: hash,
		Role:         role,
		CreatedAt:    time.Now().UTC(),
	}
}

func find(users []User, username string) int {
	for i := range users {
		if users[i].Username == username {
			return i
		}
	}
	return -1
}

// Create legt einen Benutzer an. Ist es der erste Benutzer, wird er automatisch Admin.
func (s *Store) Create(dir, username, password, role string) (User, error) {
	if err := ValidateUsername(username); err != nil {
		return User{}, err
	}
	if err := ValidatePassword(password); err != nil {
		return User{}, err
	}
	if role == "" {
		role = string(RoleUser)
	}
	if err := ValidateRole(role); err != nil {
		return User{}, err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return User{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := load(dir)
	if err != nil {
		return User{}, err
	}
	if find(f.Users, username) >= 0 {
		return User{}, ErrUserExists
	}
	if len(f.Users) == 0 {
		role = string(RoleAdmin)
	}
	u := newUser(username, string(hash), Role(role))
	f.Users = append(f.Users, u)
	if err := save(dir, f); err != nil {
		return User{}, err
	}
	return u, nil
}

// CreateFirst legt den ersten Administrator an. Es darf noch kein Benutzer existieren.
func (s *Store) CreateFirst(dir, username, password string) (User, error) {
	if err := ValidateUsername(username); err != nil {
		return User{}, err
	}
	if err := ValidatePassword(password); err != nil {
		return User{}, err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return User{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := load(dir)
	if err != nil {
		return User{}, err
	}
	if len(f.Users) > 0 {
		return User{}, ErrUsersExist
	}
	u := newUser(username, string(hash), RoleAdmin)
	f.Users = append(f.Users, u)
	if err := save(dir, f); err != nil {
		return User{}, err
	}
	return u, nil
}

// Authenticate prüft Benutzername und Passwort.
func (s *Store) Authenticate(dir, username, password string) (User, error) {
	s.mu.Lock()
	f, err := load(dir)
	if err != nil {
		s.mu.Unlock()
		return User{}, err
	}
	idx := find(f.Users, username)
	var candidate User
	if idx >= 0 {
		candidate = f.Users[idx]
	}
	s.mu.Unlock()

	if idx < 0 {
		dummyCompare(password)
		return User{}, ErrInvalidCredentials
	}
	if bcrypt.CompareHashAndPassword([]byte(candidate.PasswordHash), []byte(password)) != nil {
		return User{}, ErrInvalidCredentials
	}

	// Erneut prüfen: Der Benutzer könnte während des bcrypt-Vergleichs
	// gelöscht oder sein Passwort geändert worden sein.
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err = load(dir)
	if err != nil {
		return User{}, err
	}
	idx = find(f.Users, username)
	if idx < 0 || f.Users[idx].PasswordHash != candidate.PasswordHash {
		return User{}, ErrInvalidCredentials
	}
	return f.Users[idx], nil
}

// Get liefert einen Benutzer.
func (s *Store) Get(dir, username string) (User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := load(dir)
	if err != nil {
		return User{}, err
	}
	idx := find(f.Users, username)
	if idx < 0 {
		return User{}, ErrUserNotFound
	}
	return f.Users[idx], nil
}

// List liefert alle Benutzer.
func (s *Store) List(dir string) ([]User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := load(dir)
	if err != nil {
		return nil, err
	}
	out := make([]User, len(f.Users))
	copy(out, f.Users)
	return out, nil
}

// HasUsers meldet, ob mindestens ein Benutzer existiert.
func (s *Store) HasUsers(dir string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := load(dir)
	if err != nil {
		return false, err
	}
	return len(f.Users) > 0, nil
}

// SetPassword setzt ein neues Passwort.
func (s *Store) SetPassword(dir, username, password string) (User, error) {
	if err := ValidatePassword(password); err != nil {
		return User{}, err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return User{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := load(dir)
	if err != nil {
		return User{}, err
	}
	idx := find(f.Users, username)
	if idx < 0 {
		return User{}, ErrUserNotFound
	}
	f.Users[idx].PasswordHash = string(hash)
	if err := save(dir, f); err != nil {
		return User{}, err
	}
	return f.Users[idx], nil
}

// Delete löscht einen Benutzer. Der letzte Administrator darf nicht gelöscht werden.
func (s *Store) Delete(dir, username string) (User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := load(dir)
	if err != nil {
		return User{}, err
	}
	idx := find(f.Users, username)
	if idx < 0 {
		return User{}, ErrUserNotFound
	}
	target := f.Users[idx]
	if target.Role == RoleAdmin {
		admins := 0
		for _, u := range f.Users {
			if u.Role == RoleAdmin {
				admins++
			}
		}
		if admins <= 1 {
			return User{}, ErrLastAdmin
		}
	}
	f.Users = append(f.Users[:idx], f.Users[idx+1:]...)
	if err := save(dir, f); err != nil {
		return User{}, err
	}
	return target, nil
}
