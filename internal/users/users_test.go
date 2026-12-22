package users

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func testHash(t *testing.T, password string) string {
	t.Helper()
	h, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	return string(h)
}

func writeFile(t *testing.T, path string, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func testList(t *testing.T) File {
	t.Helper()
	return File{
		Version:       1,
		AdminUsername: "alice",
		Users: []User{
			{
				Username:     "alice",
				Role:         RoleAdmin,
				PasswordHash: testHash(t, "geheim123"),
				Modules:      []string{"*"},
				CreatedAt:    "2026-12-21T12:00:00Z",
				UpdatedAt:    "2026-12-21T12:00:00Z",
			},
			{
				Username:     "bob",
				Role:         RoleUser,
				PasswordHash: testHash(t, "geheim123"),
				Modules:      []string{"file-cloud"},
				CreatedAt:    "2026-12-21T12:00:00Z",
				UpdatedAt:    "2026-12-21T12:00:00Z",
			},
			{
				Username:     "carol",
				Role:         RoleUser,
				PasswordHash: testHash(t, "geheim123"),
				Modules:      []string{"notes"},
				CreatedAt:    "2026-12-21T12:00:00Z",
				UpdatedAt:    "2026-12-21T12:00:00Z",
			},
			{
				Username:     "dave",
				Role:         RoleUser,
				PasswordHash: testHash(t, "geheim123"),
				Modules:      []string{},
				CreatedAt:    "2026-12-21T12:00:00Z",
				UpdatedAt:    "2026-12-21T12:00:00Z",
			},
			{
				Username:     "erin",
				Role:         RoleUser,
				PasswordHash: testHash(t, "geheim123"),
				Modules:      []string{"*"},
				CreatedAt:    "2026-12-21T12:00:00Z",
				UpdatedAt:    "2026-12-21T12:00:00Z",
			},
		},
	}
}

func saveList(t *testing.T, path string, f File) {
	t.Helper()
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, string(data))
}

func TestValidateUsername(t *testing.T) {
	valid := []string{"a", "ab", "a1", "a-b", "a_b", "_x", "alice", strings.Repeat("a", 32)}
	for _, name := range valid {
		if err := ValidateUsername(name); err != nil {
			t.Errorf("ValidateUsername(%q) = %v, erwartet nil", name, err)
		}
	}
	invalid := []string{"", "A", "Admin", "1a", "-a", ".ab", "a.b", "a/b", "a b", "äb", strings.Repeat("a", 33)}
	for _, name := range invalid {
		if err := ValidateUsername(name); err == nil {
			t.Errorf("ValidateUsername(%q) = nil, erwartet Fehler", name)
		}
	}
}

func TestLoadValidAndFind(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.json")
	saveList(t, path, testList(t))

	store := NewStore(path)
	f, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(f.Users) != 5 {
		t.Fatalf("Benutzer = %d, erwartet 5", len(f.Users))
	}
	u, err := store.Find("bob")
	if err != nil || u.Username != "bob" || u.Role != RoleUser {
		t.Fatalf("Find bob = %+v, %v", u, err)
	}
	if _, err := store.Find("niemand"); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("Find unbekannt = %v, erwartet ErrUserNotFound", err)
	}
	if NewStore("").Path() != DefaultPath {
		t.Errorf("Standardpfad = %q, erwartet %q", NewStore("").Path(), DefaultPath)
	}
}

func TestAuthenticateAllowed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.json")
	saveList(t, path, testList(t))
	store := NewStore(path)

	// Richtiges Passwort und erlaubtes Modul.
	u, err := store.Authenticate("bob", "geheim123")
	if err != nil || u.Username != "bob" {
		t.Fatalf("Authenticate bob = %+v, %v", u, err)
	}
	if _, err := store.Authenticate("alice", "geheim123"); err != nil {
		t.Fatalf("Authenticate admin: %v", err)
	}
	// Falsches Passwort und unbekannter Benutzer ergeben denselben Fehler.
	if _, err := store.Authenticate("bob", "falsch123"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("falsches Passwort = %v, erwartet ErrInvalidCredentials", err)
	}
	if _, err := store.Authenticate("niemand", "geheim123"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("unbekannter Benutzer = %v, erwartet ErrInvalidCredentials", err)
	}
	if _, err := store.Authenticate("bob", ""); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("leeres Passwort = %v, erwartet ErrInvalidCredentials", err)
	}
}

func TestAuthenticateModules(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.json")
	saveList(t, path, testList(t))
	store := NewStore(path)

	// Rolle user ohne file-cloud: Anmeldung abgelehnt mit eigenem Fehler.
	for _, name := range []string{"carol", "dave"} {
		if _, err := store.Authenticate(name, "geheim123"); !errors.Is(err, ErrNoAccess) {
			t.Errorf("Authenticate %s = %v, erwartet ErrNoAccess", name, err)
		}
	}
	// Falsches Passwort verrät nicht den fehlenden Zugriff.
	if _, err := store.Authenticate("carol", "falsch123"); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("Authenticate carol falsch = %v, erwartet ErrInvalidCredentials", err)
	}
	// Rolle user mit "*" ist in file-cloud Administrator.
	erin, err := store.Authenticate("erin", "geheim123")
	if err != nil {
		t.Fatalf("Authenticate erin: %v", err)
	}
	if !erin.IsAdmin() || !erin.Allowed(ModuleID) {
		t.Errorf("Erin mit * sollte Admin sein: %+v", erin)
	}
	// Rolle admin ohne "*" ist ebenfalls Administrator.
	admin := User{Username: "x", Role: RoleAdmin, Modules: []string{}}
	if !admin.IsAdmin() || !admin.Allowed(ModuleID) {
		t.Errorf("Admin-Rolle ohne Module sollte Admin sein: %+v", admin)
	}
	// Normale Benutzer sind keine Administratoren.
	if u, _ := store.Find("bob"); u.IsAdmin() {
		t.Errorf("bob sollte kein Admin sein: %+v", u)
	}
}

func TestAuthenticateEmptyAndWeakHash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.json")
	weak, err := bcrypt.GenerateFromPassword([]byte("geheim123"), 9)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, `{
  "version": 1,
  "admin_username": "alice",
  "users": [
    {"username":"alice","role":"admin","password_hash":"`+testHash(t, "geheim123")+`","modules":["*"],"created_at":"2026-12-21T12:00:00Z","updated_at":"2026-12-21T12:00:00Z"},
    {"username":"leer","role":"user","password_hash":"","modules":["file-cloud"],"created_at":"2026-12-21T12:00:00Z","updated_at":"2026-12-21T12:00:00Z"},
    {"username":"fehlt","role":"user","modules":["file-cloud"],"created_at":"2026-12-21T12:00:00Z","updated_at":"2026-12-21T12:00:00Z"},
    {"username":"schwach","role":"user","password_hash":"`+string(weak)+`","modules":["file-cloud"],"created_at":"2026-12-21T12:00:00Z","updated_at":"2026-12-21T12:00:00Z"}
  ]
}`)
	store := NewStore(path)
	for _, name := range []string{"leer", "fehlt", "schwach"} {
		if _, err := store.Authenticate(name, "geheim123"); !errors.Is(err, ErrInvalidCredentials) {
			t.Errorf("Authenticate %s = %v, erwartet ErrInvalidCredentials", name, err)
		}
	}
	if _, err := store.Authenticate("alice", "geheim123"); err != nil {
		t.Fatalf("Authenticate alice: %v", err)
	}
}

func TestLoadInvalidAndMissing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "users.json")
	store := NewStore(path)

	// Fehlende Datei: Fehler, keine leere Liste.
	if _, err := store.Load(); !errors.Is(err, ErrUnavailable) {
		t.Errorf("fehlende Datei = %v, erwartet ErrUnavailable", err)
	}
	if _, err := store.Authenticate("alice", "geheim123"); err == nil || errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("Anmeldung ohne Datei = %v, erwartet Dateifehler", err)
	}

	admin := `{"username":"alice","role":"admin","password_hash":"` + testHash(t, "geheim123") + `","modules":["*"],"created_at":"2026-12-21T12:00:00Z","updated_at":"2026-12-21T12:00:00Z"}`
	cases := map[string]string{
		"kein JSON":                    `nope`,
		"falsche Version":              `{"version":2,"admin_username":"alice","users":[` + admin + `]}`,
		"unbekanntes Feld":             `{"version":1,"admin_username":"alice","extra":true,"users":[` + admin + `]}`,
		"unbekanntes Feld im Benutzer": `{"version":1,"admin_username":"alice","users":[{"username":"alice","role":"admin","password_hash":"x","modules":["*"],"created_at":"a","updated_at":"a","extra":1}]}`,
		"users fehlt":                  `{"version":1,"admin_username":"alice"}`,
		"ungültige Rolle":              `{"version":1,"admin_username":"alice","users":[{"username":"alice","role":"chef","password_hash":"x","modules":["*"],"created_at":"a","updated_at":"a"}]}`,
		"ungültiger Name":              `{"version":1,"admin_username":"alice","users":[{"username":"Alice","role":"admin","password_hash":"x","modules":["*"],"created_at":"a","updated_at":"a"}]}`,
		"doppelter Name":               `{"version":1,"admin_username":"alice","users":[` + admin + `,` + admin + `]}`,
		"modules fehlt":                `{"version":1,"admin_username":"alice","users":[{"username":"alice","role":"admin","password_hash":"x","created_at":"a","updated_at":"a"}]}`,
		"admin fehlt":                  `{"version":1,"admin_username":"bob","users":[` + admin + `]}`,
		"admin ist user":               `{"version":1,"admin_username":"alice","users":[{"username":"alice","role":"user","password_hash":"x","modules":["file-cloud"],"created_at":"a","updated_at":"a"}]}`,
		"falsches Modul":               `{"version":1,"admin_username":"alice","users":[{"username":"alice","role":"admin","password_hash":"x","modules":["FILE CLOUD"],"created_at":"a","updated_at":"a"}]}`,
	}
	for name, content := range cases {
		writeFile(t, path, content)
		if _, err := store.Load(); !errors.Is(err, ErrInvalidFile) {
			t.Errorf("%s: Load = %v, erwartet ErrInvalidFile", name, err)
		}
		if _, err := store.Authenticate("alice", "geheim123"); !errors.Is(err, ErrInvalidFile) {
			t.Errorf("%s: Authenticate = %v, erwartet ErrInvalidFile", name, err)
		}
	}
}

func TestLiveReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.json")
	saveList(t, path, testList(t))
	store := NewStore(path)

	if _, err := store.Authenticate("bob", "geheim123"); err != nil {
		t.Fatalf("Authenticate bob: %v", err)
	}

	// Modul entziehen: Anmeldung wird sofort abgelehnt.
	f := testList(t)
	for i := range f.Users {
		if f.Users[i].Username == "bob" {
			f.Users[i].Modules = []string{"notes"}
			f.Users[i].UpdatedAt = "2026-12-21T13:00:00Z"
		}
	}
	saveList(t, path, f)
	if _, err := store.Authenticate("bob", "geheim123"); !errors.Is(err, ErrNoAccess) {
		t.Fatalf("Authenticate bob nach Entzug = %v, erwartet ErrNoAccess", err)
	}

	// Benutzer löschen: Anmeldung wird abgelehnt.
	f = File{Version: 1, AdminUsername: "alice", Users: []User{f.Users[0]}}
	saveList(t, path, f)
	if _, err := store.Authenticate("bob", "geheim123"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("Authenticate gelöschter bob = %v, erwartet ErrInvalidCredentials", err)
	}
}
