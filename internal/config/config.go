// Package config lädt und prüft die Konfiguration des Moduls.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	// MinUploadMB und MaxUploadMB begrenzen max_upload_mb.
	MinUploadMB = 1
	MaxUploadMB = 10240
)

// Config enthält die Schlüssel aus defaults.json.
type Config struct {
	ListenAddr         string `json:"listen_addr"`
	DataDir            string `json:"data_dir"`
	MaxUploadMB        int    `json:"max_upload_mb"`
	PublicReadOnly     bool   `json:"public_read_only"`
	AdminCanSeePrivate bool   `json:"admin_can_see_private"`
}

// Defaults liefert die Standardwerte. Sie entsprechen defaults.json.
func Defaults() Config {
	return Config{
		ListenAddr:         ":8080",
		DataDir:            "",
		MaxUploadMB:        200,
		PublicReadOnly:     false,
		AdminCanSeePrivate: true,
	}
}

// Validate prüft die Werte der Konfiguration.
func Validate(cfg Config) error {
	if strings.TrimSpace(cfg.ListenAddr) == "" {
		return errors.New("listen_addr darf nicht leer sein")
	}
	if strings.ContainsRune(cfg.ListenAddr, '\x00') {
		return errors.New("listen_addr enthält ein ungültiges Zeichen")
	}
	if strings.ContainsRune(cfg.DataDir, '\x00') {
		return errors.New("data_dir enthält ein ungültiges Zeichen")
	}
	if cfg.MaxUploadMB < MinUploadMB || cfg.MaxUploadMB > MaxUploadMB {
		return fmt.Errorf("max_upload_mb muss zwischen %d und %d liegen", MinUploadMB, MaxUploadMB)
	}
	return nil
}

// Parse liest ein JSON-Objekt und ergänzt fehlende Schlüssel aus den Defaults.
func Parse(data []byte) (Config, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return Config{}, errors.New("die Konfiguration muss ein JSON-Objekt sein")
	}
	cfg := Defaults()
	if err := json.Unmarshal(trimmed, &cfg); err != nil {
		return Config{}, fmt.Errorf("die Konfiguration ist kein gültiges JSON: %w", err)
	}
	if err := Validate(cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Ensure legt die Konfigurationsdatei aus den Defaults an, wenn sie fehlt.
func Ensure(path string, defaultsJSON []byte) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if _, err := Parse(defaultsJSON); err != nil {
		return fmt.Errorf("Defaults sind ungültig: %w", err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return writeAtomic(path, defaultsJSON, 0o644)
}

// Store liest die Konfigurationsdatei bei jeder Anfrage neu.
// Bei einem Lesefehler bleiben die letzten gültigen Werte aktiv.
type Store struct {
	path     string
	defaults Config
	logger   *log.Logger

	mu      sync.Mutex
	last    Config
	lastErr string
}

// NewStore öffnet eine vorhandene Konfigurationsdatei.
func NewStore(path string, defaults Config, logger *log.Logger) (*Store, error) {
	if err := Validate(defaults); err != nil {
		return nil, fmt.Errorf("Defaults sind ungültig: %w", err)
	}
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("Konfiguration %s kann nicht gelesen werden: %w", path, err)
	}
	cfg, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("Konfiguration %s ist ungültig: %w", path, err)
	}
	return &Store{path: path, defaults: defaults, logger: logger, last: cfg}, nil
}

// Current liefert die aktuell gültige Konfiguration.
func (s *Store) Current() Config {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := os.ReadFile(s.path)
	if err != nil {
		s.noteError(err.Error(), "Konfiguration kann nicht gelesen werden; die letzten gültigen Werte bleiben aktiv")
		return s.last
	}
	cfg, err := Parse(data)
	if err != nil {
		s.noteError(err.Error(), "Konfiguration ist ungültig; die letzten gültigen Werte bleiben aktiv")
		return s.last
	}
	s.last = cfg
	s.lastErr = ""
	return cfg
}

func (s *Store) noteError(msg, text string) {
	if s.lastErr == msg {
		return
	}
	s.lastErr = msg
	s.logger.Printf("%s: %s", text, msg)
}

func writeAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".config-*.tmp")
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
