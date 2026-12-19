package users

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func TestValidateUsername(t *testing.T) {
	valid := []string{"ab", "a1", "a-b", "a_b", "a.b", "admin", "12345678901234567890123456789012"}
	for _, name := range valid {
		if err := ValidateUsername(name); err != nil {
			t.Errorf("ValidateUsername(%q) = %v, erwartet nil", name, err)
		}
	}
	invalid := []string{"", "a", "A", "Admin", ".ab", "a/b", `a\b`, "a b", "a@b", "äb", "123456789012345678901234567890123", "ab\n", "-"}
	for _, name := range invalid {
		if err := ValidateUsername(name); !errors.Is(err, ErrInvalidUsername) {
			t.Errorf("ValidateUsername(%q) = %v, erwartet ErrInvalidUsername", name, err)
		}
		// Auch bei ungültigem Namen liefert Create denselben Fehler.
	}
}

func TestValidatePassword(t *testing.T) {
	if err := ValidatePassword("12345678"); err != nil {
		t.Errorf("8 Zeichen sollten gültig sein: %v", err)
	}
	if err := ValidatePassword("äöüäöüäö"); err != nil {
		t.Errorf("8 Zeichen (8 Runen, 16 Byte) sollten gültig sein: %v", err)
	}
	for _, pw := range []string{"", "1234567", "kurz", "äöüäöüä", strings.Repeat("a", 73)} {
		if err := ValidatePassword(pw); !errors.Is(err, ErrInvalidPassword) {
			t.Errorf("ValidatePassword(len=%d) = %v, erwartet ErrInvalidPassword", len(pw), err)
		}
	}
}

func TestStoreLifecycle(t *testing.T) {
	dir := t.TempDir()
	store := NewStore()

	if has, err := store.HasUsers(dir); err != nil || has {
		t.Fatalf("HasUsers(leer) = %v, %v", has, err)
	}
	if _, err := store.CreateFirst(dir, "x", "geheim123"); !errors.Is(err, ErrInvalidUsername) {
		t.Errorf("CreateFirst mit ungültigem Namen = %v", err)
	}
	if _, err := store.CreateFirst(dir, "admin", "kurz"); !errors.Is(err, ErrInvalidPassword) {
		t.Errorf("CreateFirst mit kurzem Passwort = %v", err)
	}

	admin, err := store.CreateFirst(dir, "admin", "geheim123")
	if err != nil {
		t.Fatalf("CreateFirst: %v", err)
	}
	if admin.Role != RoleAdmin {
		t.Fatalf("Erster Benutzer hat Rolle %q, erwartet admin", admin.Role)
	}
	if _, err := store.CreateFirst(dir, "zweiter", "geheim123"); !errors.Is(err, ErrUsersExist) {
		t.Errorf("Zweiter CreateFirst = %v, erwartet ErrUsersExist", err)
	}
	if has, err := store.HasUsers(dir); err != nil || !has {
		t.Fatalf("HasUsers = %v, %v", has, err)
	}

	berta, err := store.Create(dir, "berta", "geheim123", "user")
	if err != nil || berta.Role != RoleUser {
		t.Fatalf("Create berta = %+v, %v", berta, err)
	}
	if _, err := store.Create(dir, "berta", "geheim123", "user"); !errors.Is(err, ErrUserExists) {
		t.Errorf("Doppelter Benutzer = %v, erwartet ErrUserExists", err)
	}
	if _, err := store.Create(dir, "carl", "geheim123", "chef"); !errors.Is(err, ErrInvalidRole) {
		t.Errorf("Ungültige Rolle = %v, erwartet ErrInvalidRole", err)
	}
	// Ohne Rolle wird "user" verwendet, sobald Benutzer existieren.
	carl, err := store.Create(dir, "carl", "geheim123", "")
	if err != nil || carl.Role != RoleUser {
		t.Fatalf("Create carl ohne Rolle = %+v, %v", carl, err)
	}

	// Datei prüfen: 0600, kein Klartext, bcrypt mit Kosten >= 10.
	path := filepath.Join(dir, "users.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("users.json fehlt: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("Dateimodus = %o, erwartet 600", info.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "geheim123") {
		t.Fatalf("users.json enthält das Klartext-Passwort")
	}
	var stored userFile
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatalf("users.json ungültig: %v", err)
	}
	if len(stored.Users) != 3 {
		t.Fatalf("users.json enthält %d Benutzer, erwartet 3", len(stored.Users))
	}
	for _, u := range stored.Users {
		cost, err := bcrypt.Cost([]byte(u.PasswordHash))
		if err != nil {
			t.Fatalf("Hash von %s ungültig: %v", u.Username, err)
		}
		if cost < 10 {
			t.Errorf("bcrypt-Kosten von %s = %d, erwartet mindestens 10", u.Username, cost)
		}
		if !strings.HasPrefix(u.PasswordHash, "$2") {
			t.Errorf("Hash von %s ist kein bcrypt-Hash", u.Username)
		}
	}

	// Keine Temporärdateien zurücklassen.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".users-") {
			t.Errorf("Temporärdatei zurückgelassen: %s", e.Name())
		}
	}

	// Anmeldung.
	if u, err := store.Authenticate(dir, "admin", "geheim123"); err != nil || u.Username != "admin" {
		t.Errorf("Authenticate admin = %+v, %v", u, err)
	}
	if _, err := store.Authenticate(dir, "admin", "falsch123"); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("Authenticate falsches Passwort = %v", err)
	}
	if _, err := store.Authenticate(dir, "gibtsnicht", "geheim123"); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("Authenticate unbekannter Benutzer = %v", err)
	}

	// Passwort setzen.
	if _, err := store.SetPassword(dir, "berta", "kurz"); !errors.Is(err, ErrInvalidPassword) {
		t.Errorf("SetPassword kurz = %v", err)
	}
	if _, err := store.SetPassword(dir, "niemand", "neuespass1"); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("SetPassword unbekannt = %v", err)
	}
	if _, err := store.SetPassword(dir, "berta", "neuespass1"); err != nil {
		t.Fatalf("SetPassword: %v", err)
	}
	if _, err := store.Authenticate(dir, "berta", "geheim123"); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("Altes Passwort funktioniert noch")
	}
	if _, err := store.Authenticate(dir, "berta", "neuespass1"); err != nil {
		t.Errorf("Neues Passwort funktioniert nicht: %v", err)
	}

	// Löschen und letzter Admin.
	if _, err := store.Delete(dir, "admin"); !errors.Is(err, ErrLastAdmin) {
		t.Errorf("Letzter Admin löschen = %v, erwartet ErrLastAdmin", err)
	}
	if _, err := store.Delete(dir, "niemand"); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("Unbekannten Benutzer löschen = %v", err)
	}
	if _, err := store.Create(dir, "admin2", "geheim123", "admin"); err != nil {
		t.Fatalf("Create admin2: %v", err)
	}
	deleted, err := store.Delete(dir, "admin")
	if err != nil || deleted.Username != "admin" {
		t.Fatalf("Delete admin = %+v, %v", deleted, err)
	}
	if _, err := store.Get(dir, "admin"); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("Gelöschter Benutzer ist noch da")
	}
	list, err := store.List(dir)
	if err != nil || len(list) != 3 {
		t.Fatalf("List = %+v, %v", list, err)
	}
}

func TestFirstUserBecomesAdminWithCreate(t *testing.T) {
	dir := t.TempDir()
	store := NewStore()
	u, err := store.Create(dir, "erster", "geheim123", "user")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if u.Role != RoleAdmin {
		t.Fatalf("Erster Benutzer hat Rolle %q, erwartet admin", u.Role)
	}
	u2, err := store.Create(dir, "zweiter", "geheim123", "user")
	if err != nil || u2.Role != RoleUser {
		t.Fatalf("Zweiter Benutzer = %+v, %v", u2, err)
	}
}
