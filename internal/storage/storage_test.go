package storage

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCleanRel(t *testing.T) {
	valid := map[string]string{
		"":             "",
		".":            "",
		"a":            "a",
		"a/b":          "a/b",
		"a//b":         "a/b",
		"./a/./b":      "a/b",
		"a/../b":       "b",
		"a/b/..":       "a",
		"a/b/":         "a/b",
		"mit leer.txt": "mit leer.txt",
	}
	for in, want := range valid {
		got, err := CleanRel(in)
		if err != nil {
			t.Errorf("CleanRel(%q) Fehler: %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("CleanRel(%q) = %q, erwartet %q", in, got, want)
		}
	}

	invalid := []string{
		"..",
		"../x",
		"a/../../x",
		"/etc/passwd",
		"//server/share",
		`a\b`,
		`..\x`,
		`C:\Windows`,
		"C:/Windows",
		"c:",
		"a/\x00b",
		".hidden",
		"a/.hidden",
		"a/b.",
		"a/b ",
		"a:b",
		"a*b",
		"a<b",
		" ",
		"a/ /b",
	}
	for _, in := range invalid {
		if _, err := CleanRel(in); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("CleanRel(%q) = %v, erwartet ErrInvalidPath", in, err)
		}
	}
}

func TestValidateName(t *testing.T) {
	for _, name := range []string{"a", "Bericht 2026.pdf", "ordner-1", "ümlaut.txt", "a.b", "_x"} {
		if err := ValidateName(name); err != nil {
			t.Errorf("ValidateName(%q) unerwarteter Fehler: %v", name, err)
		}
	}
	for _, name := range []string{"", ".", "..", ".geheim", "ende.", "ende ", " a", "a/b", `a\b`, "a:b", "a\x00b", "a\nb"} {
		if err := ValidateName(name); !errors.Is(err, ErrInvalidName) {
			t.Errorf("ValidateName(%q) = %v, erwartet ErrInvalidName", name, err)
		}
	}
}

func TestSafeJoinStaysInRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "shared")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}

	got, err := SafeJoin(root, "")
	if err != nil || got != absRoot {
		t.Fatalf("SafeJoin(root, \"\") = %q, %v; erwartet %q", got, err, absRoot)
	}
	got, err = SafeJoin(root, "a/b.txt")
	want := filepath.Join(absRoot, "a", "b.txt")
	if err != nil || got != want {
		t.Fatalf("SafeJoin(root, a/b.txt) = %q, %v; erwartet %q", got, err, want)
	}
	rel, err := filepath.Rel(absRoot, got)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		t.Fatalf("Ziel liegt nicht im Wurzelordner: %q", rel)
	}

	for _, escape := range []string{"../x", "..", "a/../../x", "/etc/passwd", `..\x`, "a/../..", "C:/Windows/x", "a/\x00b"} {
		if _, err := SafeJoin(root, escape); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("SafeJoin(root, %q) = %v, erwartet ErrInvalidPath", escape, err)
		}
	}
}

func TestSymlinksAreRejected(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "linkdir")); err != nil {
		t.Skipf("Symlinks sind auf diesem System nicht verfügbar: %v", err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(root, "linkfile")); err != nil {
		t.Fatalf("Datei-Symlink konnte nicht angelegt werden: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "normal.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	linkRoot := filepath.Join(t.TempDir(), "linkroot")
	if err := os.Symlink(root, linkRoot); err != nil {
		t.Fatalf("Wurzel-Symlink konnte nicht angelegt werden: %v", err)
	}

	for _, rel := range []string{"linkdir", "linkdir/secret.txt", "linkfile"} {
		if _, err := SafeJoin(root, rel); !errors.Is(err, ErrSymlink) {
			t.Errorf("SafeJoin(root, %q) = %v, erwartet ErrSymlink", rel, err)
		}
	}
	if _, err := SafeJoin(linkRoot, "normal.txt"); !errors.Is(err, ErrSymlink) {
		t.Errorf("SafeJoin(linkRoot, normal.txt) = %v, erwartet ErrSymlink", err)
	}

	if _, _, err := Open(root, "linkfile"); !errors.Is(err, ErrSymlink) {
		t.Errorf("Open(linkfile) = %v, erwartet ErrSymlink", err)
	}
	if _, _, err := Open(root, "linkdir/secret.txt"); !errors.Is(err, ErrSymlink) {
		t.Errorf("Open(linkdir/secret.txt) = %v, erwartet ErrSymlink", err)
	}

	entries, err := List(root, "")
	if err != nil {
		t.Fatalf("List(root): %v", err)
	}
	if len(entries) != 1 || entries[0].Name != "normal.txt" {
		t.Fatalf("List(root) = %+v, erwartet nur normal.txt", entries)
	}

	if _, err := Upload(root, "linkdir", "neu.txt", strings.NewReader("x"), 10); !errors.Is(err, ErrSymlink) {
		t.Errorf("Upload durch Symlink = %v, erwartet ErrSymlink", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "neu.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Upload hat außerhalb des Wurzelordners geschrieben")
	}
	if err := Mkdir(root, "linkdir", "neu"); !errors.Is(err, ErrSymlink) {
		t.Errorf("Mkdir durch Symlink = %v, erwartet ErrSymlink", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "neu")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Mkdir hat außerhalb des Wurzelordners angelegt")
	}
	if err := Delete(root, "linkdir"); !errors.Is(err, ErrSymlink) {
		t.Errorf("Delete(linkdir) = %v, erwartet ErrSymlink", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "secret.txt")); err != nil {
		t.Errorf("Delete hat das Ziel des Symlinks verändert: %v", err)
	}
	if err := Rename(root, "linkdir", "woanders"); !errors.Is(err, ErrSymlink) {
		t.Errorf("Rename(linkdir) = %v, erwartet ErrSymlink", err)
	}
}

func TestFileOperations(t *testing.T) {
	root := t.TempDir()

	size, err := Upload(root, "", "hallo.txt", strings.NewReader("hallo"), 1024)
	if err != nil || size != 5 {
		t.Fatalf("Upload = %d, %v; erwartet 5", size, err)
	}
	f, info, err := Open(root, "hallo.txt")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	data, _ := io.ReadAll(f)
	_ = f.Close()
	if string(data) != "hallo" || info.Size() != 5 {
		t.Fatalf("Inhalt = %q, Größe = %d", data, info.Size())
	}

	// Erneutes Hochladen ersetzt die Datei atomar.
	if _, err := Upload(root, "", "hallo.txt", strings.NewReader("neu"), 1024); err != nil {
		t.Fatalf("Upload ersetzen: %v", err)
	}
	f, _, _ = Open(root, "hallo.txt")
	data, _ = io.ReadAll(f)
	_ = f.Close()
	if string(data) != "neu" {
		t.Fatalf("Nach dem Ersetzen: %q", data)
	}

	// Zu große Datei lässt die vorhandene Datei unverändert.
	if _, err := Upload(root, "", "hallo.txt", strings.NewReader("zu groß"), 3); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("Upload zu groß = %v, erwartet ErrTooLarge", err)
	}
	f, _, _ = Open(root, "hallo.txt")
	data, _ = io.ReadAll(f)
	_ = f.Close()
	if string(data) != "neu" {
		t.Fatalf("Datei wurde bei zu großem Upload verändert: %q", data)
	}
	if entries, _ := List(root, ""); len(entries) != 1 {
		t.Fatalf("Temporärdateien sind sichtbar geblieben: %+v", entries)
	}

	if err := Mkdir(root, "", "Ordner"); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if err := Mkdir(root, "", "Ordner"); !errors.Is(err, ErrExists) {
		t.Errorf("Mkdir doppelt = %v, erwartet ErrExists", err)
	}
	if err := Mkdir(root, "fehlt", "X"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Mkdir ohne Elternordner = %v, erwartet ErrNotFound", err)
	}
	if err := Mkdir(root, "", "../ausbruch"); !errors.Is(err, ErrInvalidName) {
		t.Errorf("Mkdir mit ungültigem Namen = %v, erwartet ErrInvalidName", err)
	}
	if _, err := Upload(root, "", "Ordner", strings.NewReader("x"), 10); !errors.Is(err, ErrExists) {
		t.Errorf("Upload auf Ordner = %v, erwartet ErrExists", err)
	}
	if _, err := Upload(root, "fehlt", "x.txt", strings.NewReader("x"), 10); !errors.Is(err, ErrNotFound) {
		t.Errorf("Upload ohne Elternordner = %v, erwartet ErrNotFound", err)
	}

	entries, err := List(root, "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != 2 || entries[0].Name != "Ordner" || !entries[0].IsDir || entries[1].Name != "hallo.txt" || entries[1].Size != 3 {
		t.Fatalf("List(root) = %+v", entries)
	}
	if _, err := List(root, "hallo.txt"); !errors.Is(err, ErrNotDir) {
		t.Errorf("List(Datei) = %v, erwartet ErrNotDir", err)
	}
	if err := Mkdir(root, "hallo.txt", "kind"); !errors.Is(err, ErrNotDir) {
		t.Errorf("Mkdir unter Datei = %v, erwartet ErrNotDir", err)
	}
	if _, _, err := Open(root, "hallo.txt/kind"); !errors.Is(err, ErrNotDir) {
		t.Errorf("Open unter Datei = %v, erwartet ErrNotDir", err)
	}
	if _, err := List(root, "fehlt"); !errors.Is(err, ErrNotFound) {
		t.Errorf("List(fehlt) = %v, erwartet ErrNotFound", err)
	}

	if err := Mkdir(root, "Ordner", "Unter"); err != nil {
		t.Fatalf("Mkdir Unter: %v", err)
	}
	if _, err := Upload(root, "Ordner/Unter", "tief.txt", strings.NewReader("tief"), 10); err != nil {
		t.Fatalf("Upload tief: %v", err)
	}
	if entries, err := List(root, "Ordner/Unter"); err != nil || len(entries) != 1 || entries[0].Name != "tief.txt" {
		t.Fatalf("List(Ordner/Unter) = %+v, %v", entries, err)
	}

	if err := Rename(root, "hallo.txt", "welt.txt"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if _, _, err := Open(root, "hallo.txt"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Open(alter Name) = %v, erwartet ErrNotFound", err)
	}
	if f, _, err := Open(root, "welt.txt"); err != nil {
		t.Errorf("Open(neuer Name): %v", err)
	} else {
		_ = f.Close()
	}
	if err := Rename(root, "welt.txt", "Ordner"); !errors.Is(err, ErrExists) {
		t.Errorf("Rename auf vorhandenen Namen = %v, erwartet ErrExists", err)
	}
	if err := Rename(root, "fehlt", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Rename(fehlt) = %v, erwartet ErrNotFound", err)
	}
	if err := Rename(root, "welt.txt", "../x"); !errors.Is(err, ErrInvalidName) {
		t.Errorf("Rename mit ungültigem Namen = %v, erwartet ErrInvalidName", err)
	}
	if _, _, err := Open(root, "Ordner"); !errors.Is(err, ErrNotFile) {
		t.Errorf("Open(Ordner) = %v, erwartet ErrNotFile", err)
	}

	if err := Delete(root, ""); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("Delete(root) = %v, erwartet ErrInvalidPath", err)
	}
	if err := Delete(root, "Ordner"); err != nil {
		t.Fatalf("Delete(Ordner): %v", err)
	}
	if _, _, err := Open(root, "Ordner/Unter/tief.txt"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Datei im gelöschten Ordner ist noch da")
	}
	if err := Delete(root, "Ordner"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Delete doppelt = %v, erwartet ErrNotFound", err)
	}

	size, exists, err := DirSize(root)
	if err != nil || !exists || size != 3 {
		t.Fatalf("DirSize = %d, %v, %v; erwartet 3, true", size, exists, err)
	}
	if err := Delete(root, "welt.txt"); err != nil {
		t.Fatalf("Delete(welt.txt): %v", err)
	}
	size, exists, err = DirSize(root)
	if err != nil || !exists || size != 0 {
		t.Fatalf("DirSize(leer) = %d, %v, %v; erwartet 0, true", size, exists, err)
	}
}

func TestPrivateFolders(t *testing.T) {
	dataDir := t.TempDir()
	if err := EnsureBase(dataDir); err != nil {
		t.Fatalf("EnsureBase: %v", err)
	}
	for _, name := range []string{"berta", "anton"} {
		if _, err := EnsurePrivate(dataDir, name); err != nil {
			t.Fatalf("EnsurePrivate(%s): %v", name, err)
		}
		if _, err := Upload(filepath.Join(PrivateBase(dataDir), name), "", "a.txt", strings.NewReader("x"), 10); err != nil {
			t.Fatalf("Upload in privaten Ordner: %v", err)
		}
	}
	names, err := PrivateFolders(dataDir)
	if err != nil {
		t.Fatalf("PrivateFolders: %v", err)
	}
	if len(names) != 2 || names[0] != "anton" || names[1] != "berta" {
		t.Fatalf("PrivateFolders = %v", names)
	}
	if _, err := PrivateRoot(dataDir, ".."); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("PrivateRoot(..) = %v, erwartet ErrInvalidPath", err)
	}
	root, err := PrivateRoot(dataDir, "berta")
	if err != nil {
		t.Fatalf("PrivateRoot: %v", err)
	}
	if err := DeleteRoot(root); err != nil {
		t.Fatalf("DeleteRoot: %v", err)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Privater Ordner ist nach DeleteRoot noch da")
	}
}
