package config

import (
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"
)

func TestDefaults(t *testing.T) {
	d := Defaults()
	if d.ListenAddr != ":8080" || d.DataDir != "" || d.MaxUploadMB != 200 || d.PublicReadOnly || !d.AdminCanSeePrivate {
		t.Fatalf("Defaults = %+v", d)
	}
}

func TestParse(t *testing.T) {
	cfg, err := Parse([]byte(`{"public_read_only":true}`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if !cfg.PublicReadOnly || cfg.ListenAddr != ":8080" || cfg.MaxUploadMB != 200 || !cfg.AdminCanSeePrivate {
		t.Fatalf("Fehlende Schlüssel wurden nicht aus Defaults ergänzt: %+v", cfg)
	}
	cfg, err = Parse([]byte(`{"admin_can_see_private":false,"max_upload_mb":5,"data_dir":"/srv/daten"}`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.AdminCanSeePrivate || cfg.MaxUploadMB != 5 || cfg.DataDir != "/srv/daten" {
		t.Fatalf("Werte nicht übernommen: %+v", cfg)
	}

	for _, bad := range []string{``, `null`, `[]`, `"text"`, `{`, `{"max_upload_mb":0}`, `{"max_upload_mb":99999}`, `{"listen_addr":""}`, `{"public_read_only":"ja"}`} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("Parse(%q) hat keinen Fehler geliefert", bad)
		}
	}
}

func TestEnsureAndLiveReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "unter", "config.json")
	defaultsJSON, err := json.MarshalIndent(Defaults(), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := Ensure(path, defaultsJSON); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(raw); err != nil {
		t.Fatalf("angelegte Datei ist ungültig: %v", err)
	}

	// Ensure überschreibt eine vorhandene Datei nicht.
	custom := []byte(`{"public_read_only":true}`)
	if err := os.WriteFile(path, custom, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Ensure(path, defaultsJSON); err != nil {
		t.Fatalf("Ensure vorhanden: %v", err)
	}
	if raw, _ := os.ReadFile(path); string(raw) != string(custom) {
		t.Fatalf("Ensure hat eine vorhandene Datei überschrieben")
	}

	logger := log.New(io.Discard, "", 0)
	store, err := NewStore(path, Defaults(), logger)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if cfg := store.Current(); !cfg.PublicReadOnly || cfg.MaxUploadMB != 200 {
		t.Fatalf("Current = %+v", cfg)
	}

	// Änderung ohne Neustart wird gelesen.
	next := []byte(`{"public_read_only":false,"max_upload_mb":7,"admin_can_see_private":false}`)
	if err := os.WriteFile(path, next, 0o644); err != nil {
		t.Fatal(err)
	}
	if cfg := store.Current(); cfg.PublicReadOnly || cfg.MaxUploadMB != 7 || cfg.AdminCanSeePrivate {
		t.Fatalf("Live-Änderung nicht gelesen: %+v", cfg)
	}

	// Ungültige Datei: letzte gültige Werte bleiben aktiv.
	if err := os.WriteFile(path, []byte(`{"max_upload_mb":0}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if cfg := store.Current(); cfg.MaxUploadMB != 7 || cfg.AdminCanSeePrivate {
		t.Fatalf("Nach ungültiger Datei wurden Werte verändert: %+v", cfg)
	}

	if _, err := NewStore(filepath.Join(dir, "fehlt.json"), Defaults(), logger); err == nil {
		t.Fatalf("NewStore mit fehlender Datei hat keinen Fehler geliefert")
	}
}
