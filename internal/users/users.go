// Package users liest die gemeinsame Benutzerliste von OldPC2Cloud.
// Die Datei gehört OldPC2Cloud und wird von file-cloud nie verändert.
package users

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"

	"golang.org/x/crypto/bcrypt"
)

const (
	// DefaultPath ist der feste Pfad der gemeinsamen Benutzerliste.
	DefaultPath = "/var/lib/oldpc2cloud/users.json"
	// ModuleID ist der Modulname in der Liste.
	ModuleID = "file-cloud"
	// AllModules erlaubt alle Module.
	AllModules = "*"

	// CurrentVersion ist die unterstützte Schema-Version.
	CurrentVersion = 1

	maxFileBytes  = 1 << 20
	minBcryptCost = 10
)

// Rolle eines Benutzers in der gemeinsamen Liste.
type Role string

const (
	RoleAdmin Role = "admin"
	RoleUser  Role = "user"
)

var (
	ErrInvalidCredentials = errors.New("Anmeldung fehlgeschlagen")
	ErrNoAccess           = errors.New("Kein Zugriff auf dieses Modul")
	ErrUserNotFound       = errors.New("Benutzer nicht gefunden")
	ErrUnavailable        = errors.New("Benutzerliste nicht verfügbar")
	ErrInvalidFile        = errors.New("Benutzerliste ist ungültig")
)

var (
	usernamePattern = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	modulePattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,31}$`)
)

// User ist ein Konto aus der gemeinsamen Liste.
type User struct {
	Username     string   `json:"username"`
	Role         Role     `json:"role"`
	PasswordHash string   `json:"password_hash"`
	Modules      []string `json:"modules"`
	CreatedAt    string   `json:"created_at"`
	UpdatedAt    string   `json:"updated_at"`
}

// IsAdmin meldet, ob der Benutzer in file-cloud Administrator ist:
// role "admin" oder "*" in modules.
func (u User) IsAdmin() bool {
	return u.Role == RoleAdmin || containsModule(u.Modules, AllModules)
}

// Allowed meldet, ob der Benutzer auf das Modul zugreifen darf.
func (u User) Allowed(module string) bool {
	if u.IsAdmin() {
		return true
	}
	return containsModule(u.Modules, module)
}

func containsModule(modules []string, module string) bool {
	for _, m := range modules {
		if m == module {
			return true
		}
	}
	return false
}

// File ist der vollständige Inhalt von users.json.
type File struct {
	Version       int    `json:"version"`
	AdminUsername string `json:"admin_username"`
	Users         []User `json:"users"`
}

// Find liefert einen Benutzer aus der Liste.
func (f *File) Find(username string) (*User, bool) {
	if f == nil {
		return nil, false
	}
	for i := range f.Users {
		if f.Users[i].Username == username {
			return &f.Users[i], true
		}
	}
	return nil, false
}

// ValidateUsername prüft die Regeln für Benutzernamen.
func ValidateUsername(name string) error {
	if !usernamePattern.MatchString(name) {
		return fmt.Errorf("%w: ungültiger Benutzername", ErrInvalidFile)
	}
	return nil
}

// Validate prüft Schema und alle Einträge der Liste.
func (f *File) Validate() error {
	if f == nil {
		return fmt.Errorf("%w: Liste fehlt", ErrInvalidFile)
	}
	if f.Version != CurrentVersion {
		return fmt.Errorf("%w: Schema-Version %d wird nicht unterstützt", ErrInvalidFile, f.Version)
	}
	if f.Users == nil {
		return fmt.Errorf("%w: users fehlt", ErrInvalidFile)
	}
	seen := make(map[string]bool, len(f.Users))
	for i := range f.Users {
		u := &f.Users[i]
		if err := ValidateUsername(u.Username); err != nil {
			return fmt.Errorf("%w: Eintrag %d", ErrInvalidFile, i)
		}
		if seen[u.Username] {
			return fmt.Errorf("%w: Benutzername doppelt", ErrInvalidFile)
		}
		seen[u.Username] = true
		if u.Role != RoleAdmin && u.Role != RoleUser {
			return fmt.Errorf("%w: Rolle von %q ungültig", ErrInvalidFile, u.Username)
		}
		if u.Modules == nil {
			return fmt.Errorf("%w: modules von %q fehlt", ErrInvalidFile, u.Username)
		}
		for _, m := range u.Modules {
			if m != AllModules && !modulePattern.MatchString(m) {
				return fmt.Errorf("%w: Modul von %q ungültig", ErrInvalidFile, u.Username)
			}
		}
	}
	if f.AdminUsername != "" {
		u, ok := f.Find(f.AdminUsername)
		if !ok {
			return fmt.Errorf("%w: admin_username fehlt in der Liste", ErrInvalidFile)
		}
		if u.Role != RoleAdmin {
			return fmt.Errorf("%w: admin_username ist kein Administrator", ErrInvalidFile)
		}
	}
	return nil
}

// Load liest die Benutzerliste. Eine fehlende, unlesbare oder ungültige Datei
// ist ein Fehler; es gibt keinen Rückfall auf andere Daten.
func Load(path string) (*File, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if len(data) > maxFileBytes {
		return nil, fmt.Errorf("%w: Datei zu groß", ErrInvalidFile)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var f File
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidFile, err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, fmt.Errorf("%w: zusätzliche Daten", ErrInvalidFile)
	}
	if err := f.Validate(); err != nil {
		return nil, err
	}
	return &f, nil
}

// CheckPassword prüft ein Passwort gegen den bcrypt-Hash (Kosten >= 10).
// Ein leerer oder fehlender Hash ergibt immer false.
func CheckPassword(u User, password string) bool {
	if u.PasswordHash == "" || password == "" {
		return false
	}
	cost, err := bcrypt.Cost([]byte(u.PasswordHash))
	if err != nil || cost < minBcryptCost {
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)) == nil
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

// Store liest die gemeinsame Benutzerliste bei jedem Zugriff neu von der
// Platte. Änderungen in OldPC2Cloud wirken dadurch sofort.
type Store struct {
	path string
}

// NewStore erstellt einen Lesespeicher. Ein leerer Pfad bedeutet DefaultPath.
func NewStore(path string) *Store {
	path = strings.TrimSpace(path)
	if path == "" {
		path = DefaultPath
	}
	return &Store{path: path}
}

// Path liefert den Pfad der gelesenen Benutzerliste.
func (s *Store) Path() string {
	return s.path
}

// Load liest die Liste neu.
func (s *Store) Load() (*File, error) {
	return Load(s.path)
}

// Find liefert einen Benutzer aus der aktuellen Liste.
func (s *Store) Find(username string) (User, error) {
	f, err := s.Load()
	if err != nil {
		return User{}, err
	}
	u, ok := f.Find(username)
	if !ok {
		return User{}, ErrUserNotFound
	}
	return *u, nil
}

// Authenticate prüft Benutzername und Passwort gegen die aktuelle Liste und
// danach den Zugriff auf file-cloud.
func (s *Store) Authenticate(username, password string) (User, error) {
	f, err := s.Load()
	if err != nil {
		return User{}, err
	}
	u, ok := f.Find(username)
	if !ok {
		dummyCompare(password)
		return User{}, ErrInvalidCredentials
	}
	candidate := *u
	if candidate.PasswordHash == "" {
		dummyCompare(password)
		return User{}, ErrInvalidCredentials
	}
	if !CheckPassword(candidate, password) {
		return User{}, ErrInvalidCredentials
	}

	// Erneut lesen: Der Eintrag könnte sich während des bcrypt-Vergleichs
	// geändert haben.
	f, err = s.Load()
	if err != nil {
		return User{}, err
	}
	u, ok = f.Find(username)
	if !ok || u.PasswordHash != candidate.PasswordHash {
		return User{}, ErrInvalidCredentials
	}
	current := *u
	if !current.Allowed(ModuleID) {
		return current, ErrNoAccess
	}
	return current, nil
}
