package main

import (
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/a043-source/file-cloud/internal/config"
	"github.com/a043-source/file-cloud/internal/server"
	"github.com/a043-source/file-cloud/internal/storage"
)

//go:embed defaults.json
var defaultsJSON []byte

func main() {
	configPath := flag.String("config", "config.json", "Pfad zur config.json")
	dataDir := flag.String("data-dir", "", "Datenordner (überschreibt data_dir aus der Konfiguration)")
	listen := flag.String("listen", "", "Listen-Adresse (überschreibt listen_addr; nur beim Start)")
	flag.Parse()

	logger := log.New(os.Stdout, "", log.LstdFlags)
	if err := run(*configPath, *dataDir, *listen, logger); err != nil {
		logger.Printf("Fehler: %v", err)
		os.Exit(1)
	}
}

func run(configPath, dataDirFlag, listenFlag string, logger *log.Logger) error {
	defaults, err := config.Parse(defaultsJSON)
	if err != nil {
		return fmt.Errorf("defaults.json ist ungültig: %w", err)
	}
	if err := config.Ensure(configPath, defaultsJSON); err != nil {
		return fmt.Errorf("Konfiguration konnte nicht angelegt werden: %w", err)
	}
	store, err := config.NewStore(configPath, defaults, logger)
	if err != nil {
		return err
	}
	cfg := store.Current()

	listenAddr := cfg.ListenAddr
	if v := strings.TrimSpace(listenFlag); v != "" {
		listenAddr = v
	}

	srv, err := server.New(store, server.Options{
		DataDir: dataDirFlag,
		Logger:  logger,
	})
	if err != nil {
		return err
	}

	dataDir := startupDataDir(dataDirFlag, cfg.DataDir)
	if err := storage.EnsureBase(dataDir); err != nil {
		return fmt.Errorf("Datenordner konnte nicht angelegt werden: %w", err)
	}

	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return fmt.Errorf("Server kann nicht auf %s lauschen: %w", listenAddr, err)
	}

	httpServer := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- httpServer.Serve(ln)
	}()

	logger.Printf("File Cloud lauscht auf %s", ln.Addr().String())
	logger.Printf("Lokale Adresse: %s", localURL(ln.Addr().String()))
	logger.Printf("Datenordner: %s", dataDir)
	logger.Printf("Konfiguration: %s", configPath)
	if strings.HasSuffix(ln.Addr().String(), ":80") {
		logger.Printf("Hinweis: Port 80 benötigt root-Rechte oder die Fähigkeit CAP_NET_BIND_SERVICE.")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("Server beendet: %w", err)
		}
		return nil
	case <-ctx.Done():
		logger.Printf("Server wird beendet")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			_ = httpServer.Close()
			return fmt.Errorf("Server konnte nicht sauber beendet werden: %w", err)
		}
		return nil
	}
}

func startupDataDir(override, fromConfig string) string {
	dir := ""
	switch {
	case strings.TrimSpace(override) != "":
		dir = strings.TrimSpace(override)
	case fromConfig != "":
		dir = fromConfig
	default:
		dir = "data"
	}
	if abs, err := filepath.Abs(dir); err == nil {
		return abs
	}
	return dir
}

func localURL(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "http://" + addr
	}
	if host == "" || host == "::" || host == "0.0.0.0" {
		host = "127.0.0.1"
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return "http://" + host + ":" + port
}
