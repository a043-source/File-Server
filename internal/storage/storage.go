// Package storage enthält alle Dateizugriffe. Jeder Zugriff prüft den
// relativen Pfad, bleibt im erlaubten Wurzelordner und lehnt Symlinks ab.
package storage

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	ErrInvalidPath = errors.New("ungültiger Pfad")
	ErrInvalidName = errors.New("ungültiger Name")
	ErrSymlink     = errors.New("Symlink nicht erlaubt")
	ErrNotFound    = errors.New("nicht gefunden")
	ErrExists      = errors.New("existiert bereits")
	ErrNotDir      = errors.New("kein Ordner")
	ErrNotFile     = errors.New("keine Datei")
	ErrTooLarge    = errors.New("Datei zu groß")
)

// Entry ist ein Eintrag in einer Dateiliste.
type Entry struct {
	Name     string    `json:"name"`
	IsDir    bool      `json:"is_dir"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
}

// ValidateName prüft einen einzelnen Datei- oder Ordnernamen.
// Punkte am Anfang, Pfadtrenner und Steuerzeichen sind nicht erlaubt.
func ValidateName(name string) error {
	if name == "" || name == "." || name == ".." {
		return ErrInvalidName
	}
	if len(name) > 255 || !utf8.ValidString(name) {
		return ErrInvalidName
	}
	if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".") {
		return ErrInvalidName
	}
	// Keine führenden oder abschließenden Leerzeichen.
	if strings.TrimSpace(name) != name {
		return ErrInvalidName
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return ErrInvalidName
		}
	}
	// Diese Zeichen sind auf Windows ungültig. Sie werden überall abgelehnt,
	// damit sich das Verhalten auf allen Systemen gleich anfühlt.
	if strings.ContainsAny(name, `/\:*?"<>|`) {
		return ErrInvalidName
	}
	return nil
}

// CleanRel reinigt einen relativen Pfad mit "/" als Trenner.
// "..", absolute Pfade, Backslashes und ungültige Segmente werden abgelehnt.
func CleanRel(p string) (string, error) {
	if strings.ContainsRune(p, '\x00') || strings.ContainsRune(p, '\\') {
		return "", ErrInvalidPath
	}
	if strings.HasPrefix(p, "/") {
		return "", ErrInvalidPath
	}
	if p == "" {
		return "", nil
	}
	cleaned := filepath.Clean(filepath.FromSlash(p))
	if cleaned == "." {
		return "", nil
	}
	if filepath.IsAbs(cleaned) || filepath.VolumeName(cleaned) != "" {
		return "", ErrInvalidPath
	}
	sep := string(filepath.Separator)
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+sep) {
		return "", ErrInvalidPath
	}
	for _, seg := range strings.Split(cleaned, sep) {
		if err := ValidateName(seg); err != nil {
			return "", ErrInvalidPath
		}
	}
	return filepath.ToSlash(cleaned), nil
}

func requireRel(rel string) (string, error) {
	clean, err := CleanRel(rel)
	if err != nil {
		return "", err
	}
	if clean == "" {
		return "", ErrInvalidPath
	}
	return clean, nil
}

// SafeJoin liefert den absoluten Zielpfad für rel unterhalb von root.
// Es prüft, dass der Pfad den Wurzelordner nicht verlässt, und lehnt
// Symlinks im Wurzelordner und in jeder vorhandenen Pfadkomponente ab.
func SafeJoin(root, rel string) (string, error) {
	clean, err := CleanRel(rel)
	if err != nil {
		return "", err
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	rootInfo, err := os.Lstat(rootAbs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", ErrNotFound
		}
		return "", err
	}
	if rootInfo.Mode()&os.ModeSymlink != 0 {
		return "", ErrSymlink
	}
	if !rootInfo.IsDir() {
		return "", ErrNotDir
	}

	target := filepath.Join(rootAbs, filepath.FromSlash(clean))
	relCheck, err := filepath.Rel(rootAbs, target)
	if err != nil {
		return "", ErrInvalidPath
	}
	sep := string(filepath.Separator)
	if relCheck == ".." || strings.HasPrefix(relCheck, ".."+sep) || filepath.IsAbs(relCheck) {
		return "", ErrInvalidPath
	}
	if clean == "" {
		return target, nil
	}

	segments := strings.Split(clean, "/")
	cur := rootAbs
	for i, seg := range segments {
		next := filepath.Join(cur, filepath.FromSlash(seg))
		info, err := os.Lstat(next)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				break
			}
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", ErrSymlink
		}
		// Eine Zwischenkomponente muss ein Ordner sein. So wird aus einem
		// Pfad wie "datei.txt/kind" sauber ErrNotDir statt eines rohen Fehlers.
		if i < len(segments)-1 && !info.IsDir() {
			return "", ErrNotDir
		}
		cur = next
	}
	return target, nil
}

// SharedRoot ist der gemeinsame Ordner.
func SharedRoot(dataDir string) string {
	return filepath.Join(dataDir, "cloud", "shared")
}

// PrivateBase ist der Elternordner aller privaten Ordner.
func PrivateBase(dataDir string) string {
	return filepath.Join(dataDir, "cloud", "private")
}

// PrivateRoot liefert den privaten Ordner einer Person.
func PrivateRoot(dataDir, username string) (string, error) {
	if err := ValidateName(username); err != nil {
		return "", ErrInvalidPath
	}
	return filepath.Join(PrivateBase(dataDir), username), nil
}

// EnsureBase legt cloud/shared und cloud/private an.
func EnsureBase(dataDir string) error {
	if err := os.MkdirAll(SharedRoot(dataDir), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(PrivateBase(dataDir), 0o700); err != nil {
		return err
	}
	return nil
}

// EnsurePrivate legt den privaten Ordner einer Person bei Bedarf an.
func EnsurePrivate(dataDir, username string) (string, error) {
	if err := EnsureBase(dataDir); err != nil {
		return "", err
	}
	base := PrivateBase(dataDir)
	root, err := SafeJoin(base, username)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(root)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return "", ErrSymlink
		}
		if !info.IsDir() {
			return "", ErrNotDir
		}
		return root, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := os.Mkdir(root, 0o700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return root, nil
		}
		return "", err
	}
	return root, nil
}

// List liefert die Einträge eines Ordners. Symlinks und versteckte
// Hilfsdateien werden nicht angezeigt.
func List(root, rel string) ([]Entry, error) {
	target, err := SafeJoin(root, rel)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, ErrSymlink
	}
	if !info.IsDir() {
		return nil, ErrNotDir
	}

	dirEntries, err := os.ReadDir(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	out := make([]Entry, 0, len(dirEntries))
	for _, de := range dirEntries {
		name := de.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		fi, err := de.Info()
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			continue
		}
		switch {
		case fi.IsDir():
			out = append(out, Entry{Name: name, IsDir: true, Size: 0, Modified: fi.ModTime().UTC()})
		case fi.Mode().IsRegular():
			out = append(out, Entry{Name: name, IsDir: false, Size: fi.Size(), Modified: fi.ModTime().UTC()})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		li, lj := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if li != lj {
			return li < lj
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func joinRel(dir, name string) string {
	if dir == "" {
		return name
	}
	return strings.TrimSuffix(filepath.ToSlash(dir), "/") + "/" + name
}

// Mkdir legt einen neuen Ordner name innerhalb von relDir an.
func Mkdir(root, relDir, name string) error {
	if err := ValidateName(name); err != nil {
		return ErrInvalidName
	}
	merged := joinRel(relDir, name)
	target, err := SafeJoin(root, merged)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(target); err == nil {
		return ErrExists
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	parent, err := SafeJoin(root, relDir)
	if err != nil {
		return err
	}
	pinfo, err := os.Lstat(parent)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ErrNotFound
		}
		return err
	}
	if !pinfo.IsDir() {
		return ErrNotDir
	}
	if err := os.Mkdir(target, 0o755); err != nil {
		if errors.Is(err, os.ErrExist) {
			return ErrExists
		}
		if errors.Is(err, os.ErrNotExist) {
			return ErrNotFound
		}
		return err
	}
	return nil
}

// Rename benennt eine Datei oder einen Ordner innerhalb desselben Ordners um.
func Rename(root, rel, newName string) error {
	if err := ValidateName(newName); err != nil {
		return ErrInvalidName
	}
	clean, err := requireRel(rel)
	if err != nil {
		return err
	}
	target, err := SafeJoin(root, clean)
	if err != nil {
		return err
	}
	srcInfo, err := os.Lstat(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ErrNotFound
		}
		return err
	}
	if srcInfo.Mode()&os.ModeSymlink != 0 {
		return ErrSymlink
	}
	if !srcInfo.IsDir() && !srcInfo.Mode().IsRegular() {
		return ErrInvalidPath
	}

	dir := filepath.ToSlash(filepath.Dir(filepath.FromSlash(clean)))
	merged := newName
	if dir != "." && dir != "" {
		merged = strings.TrimSuffix(dir, "/") + "/" + newName
	}
	newTarget, err := SafeJoin(root, merged)
	if err != nil {
		return err
	}
	if clean == merged {
		return nil
	}
	if dstInfo, err := os.Lstat(newTarget); err == nil {
		samePath := os.SameFile(srcInfo, dstInfo) && strings.EqualFold(filepath.Base(target), newName)
		if !samePath {
			return ErrExists
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(target, newTarget); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ErrNotFound
		}
		if errors.Is(err, os.ErrExist) {
			return ErrExists
		}
		return err
	}
	return nil
}

// Open öffnet eine reguläre Datei zum Lesen. Ordner und Symlinks werden abgelehnt.
func Open(root, rel string) (*os.File, os.FileInfo, error) {
	clean, err := requireRel(rel)
	if err != nil {
		return nil, nil, err
	}
	target, err := SafeJoin(root, clean)
	if err != nil {
		return nil, nil, err
	}
	info, err := os.Lstat(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, nil, ErrSymlink
	}
	if info.IsDir() {
		return nil, nil, ErrNotFile
	}
	if !info.Mode().IsRegular() {
		return nil, nil, ErrInvalidPath
	}

	f, err := os.Open(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, err
	}
	finfo, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !finfo.Mode().IsRegular() || !os.SameFile(info, finfo) {
		_ = f.Close()
		return nil, nil, ErrInvalidPath
	}
	return f, finfo, nil
}

// Upload speichert eine Datei name in relDir. Sie wird zuerst in eine
// Temporärdatei geschrieben und dann atomar umbenannt. Vorhandene Dateien
// werden ersetzt; ein vorhandener Ordner mit demselben Namen führt zu ErrExists.
func Upload(root, relDir, name string, src io.Reader, maxBytes int64) (int64, error) {
	if err := ValidateName(name); err != nil {
		return 0, ErrInvalidName
	}
	cleanDir, err := CleanRel(relDir)
	if err != nil {
		return 0, err
	}
	merged := joinRel(cleanDir, name)
	target, err := SafeJoin(root, merged)
	if err != nil {
		return 0, err
	}
	if err := checkUploadTarget(target); err != nil {
		return 0, err
	}
	parent := filepath.Dir(target)
	pinfo, err := os.Lstat(parent)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, ErrNotFound
		}
		return 0, err
	}
	if !pinfo.IsDir() {
		return 0, ErrNotDir
	}

	tmp, err := os.CreateTemp(parent, ".upload-*.tmp")
	if err != nil {
		return 0, err
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpName)
		}
	}()

	written, copyErr := io.Copy(tmp, io.LimitReader(src, maxBytes+1))
	if copyErr != nil {
		_ = tmp.Close()
		return 0, copyErr
	}
	if written > maxBytes {
		_ = tmp.Close()
		return 0, ErrTooLarge
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return 0, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return 0, err
	}
	if err := tmp.Close(); err != nil {
		return 0, err
	}

	// Kurz vor dem Umbenennen erneut prüfen, damit kein Symlink oder Ordner
	// an die Stelle der Datei getreten sein kann.
	target, err = SafeJoin(root, merged)
	if err != nil {
		return 0, err
	}
	if err := checkUploadTarget(target); err != nil {
		return 0, err
	}
	if err := os.Rename(tmpName, target); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, ErrNotFound
		}
		if errors.Is(err, os.ErrExist) {
			return 0, ErrExists
		}
		return 0, err
	}
	committed = true
	syncDir(parent)
	return written, nil
}

func checkUploadTarget(target string) error {
	info, err := os.Lstat(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return ErrSymlink
	}
	if info.IsDir() {
		return ErrExists
	}
	if !info.Mode().IsRegular() {
		return ErrInvalidPath
	}
	return nil
}

// Delete löscht eine Datei oder einen Ordner mit Inhalt. Der Wurzelordner
// selbst kann nicht gelöscht werden.
func Delete(root, rel string) error {
	clean, err := requireRel(rel)
	if err != nil {
		return err
	}
	target, err := SafeJoin(root, clean)
	if err != nil {
		return err
	}
	info, err := os.Lstat(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ErrNotFound
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return ErrSymlink
	}
	if err := os.RemoveAll(target); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// DeleteRoot löscht einen intern gebildeten Wurzelordner, zum Beispiel den
// privaten Ordner eines gelöschten Benutzers.
func DeleteRoot(root string) error {
	info, err := os.Lstat(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return ErrSymlink
	}
	if err := os.RemoveAll(root); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// DirSize summiert die Größe aller regulären Dateien unter root.
// Symlinks werden nicht verfolgt.
func DirSize(root string) (size int64, exists bool, err error) {
	info, err := os.Lstat(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, false, nil
		}
		return 0, false, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return 0, false, ErrSymlink
	}
	if !info.IsDir() {
		return 0, false, ErrNotDir
	}
	err = filepath.WalkDir(root, func(_ string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if fi.Mode().IsRegular() {
			size += fi.Size()
		}
		return nil
	})
	if err != nil {
		return 0, true, err
	}
	return size, true, nil
}

// PrivateFolders liefert die Namen aller vorhandenen privaten Ordner.
func PrivateFolders(dataDir string) ([]string, error) {
	entries, err := os.ReadDir(PrivateBase(dataDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []string{}, nil
		}
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") || e.Type()&os.ModeSymlink != 0 || !e.IsDir() {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

func syncDir(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}
