// Package server enthält HTTP-Handler, Sitzungen, Formulare und die JSON-API.
package server

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"github.com/a043-source/file-cloud/internal/config"
	"github.com/a043-source/file-cloud/internal/storage"
	"github.com/a043-source/file-cloud/internal/users"
	"github.com/a043-source/file-cloud/web"
)

const (
	defaultLoginMaxFailures = 5
	defaultLoginBlock       = 30 * time.Second
	defaultUploadPerMinute  = 30
	defaultUploadBurst      = 30

	maxJSONBody     = 1 << 20
	maxUploadFiles  = 20
	maxFormOverhead = 4 << 20
)

const (
	noAccessMessage         = "Kein Zugriff auf dieses Modul."
	usersUnavailableMessage = "Die Benutzerliste von OldPC2Cloud ist nicht verfügbar."
)

// Options steuert den Server. Nullwerte bedeuten: Standard verwenden.
// UsersPath ist nur für Tests gedacht; im Betrieb gilt der feste Pfad
// /var/lib/oldpc2cloud/users.json und nicht die Modul-Konfiguration.
type Options struct {
	DataDir             string
	UsersPath           string
	Now                 func() time.Time
	LoginMaxFailures    int
	LoginBlock          time.Duration
	UploadRatePerMinute float64
	UploadBurst         int
	SessionTTL          time.Duration
	Logger              *log.Logger
}

// Server ist der File-Cloud-Server.
type Server struct {
	cfg             *config.Store
	logger          *log.Logger
	dataDirOverride string

	users         *users.Store
	sessions      *sessionStore
	loginLimiter  *loginLimiter
	uploadLimiter *uploadLimiter

	tmpl   *template.Template
	static http.Handler
}

// New erstellt den Server und lädt die eingebetteten Templates.
func New(cfg *config.Store, opts Options) (*Server, error) {
	if cfg == nil {
		return nil, errors.New("Konfiguration fehlt")
	}
	if opts.Logger == nil {
		opts.Logger = log.New(io.Discard, "", 0)
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.LoginMaxFailures <= 0 {
		opts.LoginMaxFailures = defaultLoginMaxFailures
	}
	if opts.LoginBlock <= 0 {
		opts.LoginBlock = defaultLoginBlock
	}
	if opts.UploadRatePerMinute <= 0 {
		opts.UploadRatePerMinute = defaultUploadPerMinute
	}
	if opts.UploadBurst <= 0 {
		opts.UploadBurst = defaultUploadBurst
	}
	if opts.SessionTTL <= 0 {
		opts.SessionTTL = defaultSessionTTL
	}

	tmpl, err := template.New("file-cloud").ParseFS(web.FS, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("Templates können nicht geladen werden: %w", err)
	}
	staticFS, err := fs.Sub(web.FS, "static")
	if err != nil {
		return nil, fmt.Errorf("statische Dateien können nicht geladen werden: %w", err)
	}
	staticFiles := http.FileServer(http.FS(staticFS))
	// CSS und JS dürfen nicht aus einem alten Browser-Cache kommen. Die
	// Templates hängen zusätzlich ?v=<Version> an die Adressen an.
	staticHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		staticFiles.ServeHTTP(w, r)
	})

	override := strings.TrimSpace(opts.DataDir)
	if override != "" {
		if abs, err := filepath.Abs(override); err == nil {
			override = abs
		}
	}

	s := &Server{
		cfg:             cfg,
		logger:          opts.Logger,
		dataDirOverride: override,
		users:           users.NewStore(opts.UsersPath),
		sessions:        newStoredSessionStore(opts.SessionTTL, opts.Now, opts.Logger),
		loginLimiter:    newLoginLimiter(opts.LoginMaxFailures, opts.LoginBlock, opts.Now),
		uploadLimiter:   newUploadLimiter(opts.UploadRatePerMinute, opts.UploadBurst, opts.Now),
		tmpl:            tmpl,
		static:          staticHandler,
	}
	return s, nil
}

// Handler liefert den HTTP-Handler mit Sicherheits-Headern, Panic-Schutz und Log.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /files", s.handleFilesPage)
	mux.HandleFunc("/api/", s.handleAPI)
	mux.HandleFunc("/api", func(w http.ResponseWriter, r *http.Request) {
		s.apiError(w, http.StatusNotFound, "Nicht gefunden.")
	})
	mux.Handle("GET /static/", http.StripPrefix("/static/", s.static))
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/", s.handleNotFound)

	var h http.Handler = mux
	h = s.recoverMiddleware(h)
	h = s.securityHeaders(h)
	h = s.logMiddleware(h)
	return h
}

type statusRecorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (r *statusRecorder) WriteHeader(code int) {
	if !r.wrote {
		r.status = code
		r.wrote = true
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if !r.wrote {
		r.WriteHeader(http.StatusOK)
	}
	return r.ResponseWriter.Write(b)
}

func (s *Server) logMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		// Nur Methode, Pfad (ohne Query), Status und Dauer. Keine Tokens, Cookies oder Passwörter.
		s.logger.Printf("%s %s %d %s", r.Method, r.URL.Path, rec.status, time.Since(start).Round(time.Millisecond))
	})
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				s.logger.Printf("Panic bei %s %s: %v\n%s", r.Method, r.URL.Path, rec, debug.Stack())
				if sr, ok := w.(*statusRecorder); ok && sr.wrote {
					return
				}
				if strings.HasPrefix(r.URL.Path, "/api/") {
					s.apiError(w, http.StatusInternalServerError, "Interner Fehler.")
				} else {
					http.Error(w, "Interner Fehler.", http.StatusInternalServerError)
				}
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// dataDir liefert den aktuellen Datenordner. --data-dir hat Vorrang,
// sonst gilt data_dir aus der Konfiguration, sonst ./data.
func (s *Server) dataDir(cfg config.Config) string {
	if s.dataDirOverride != "" {
		return s.dataDirOverride
	}
	if cfg.DataDir != "" {
		if filepath.IsAbs(cfg.DataDir) {
			return filepath.Clean(cfg.DataDir)
		}
		if abs, err := filepath.Abs(cfg.DataDir); err == nil {
			return abs
		}
		return cfg.DataDir
	}
	if abs, err := filepath.Abs("data"); err == nil {
		return abs
	}
	return "data"
}

func cookieToken(r *http.Request) string {
	c, err := r.Cookie(sessionCookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

// authenticate prüft die Sitzung und liest den Benutzer bei jeder Anfrage neu
// aus der gemeinsamen Liste. Ein gelöschter Benutzer oder ein Benutzer ohne
// Zugriff auf file-cloud wird sofort abgemeldet (403), und seine Sitzungen
// werden verworfen.
func (s *Server) authenticate(w http.ResponseWriter, r *http.Request, cfg config.Config) (users.User, session, string, *httpErr) {
	token := cookieToken(r)
	if token == "" {
		return users.User{}, session{}, "", errUnauthorized("Bitte melde dich an.")
	}
	dir := s.dataDir(cfg)
	sess, ok := s.sessions.Get(dir, token)
	if !ok {
		return users.User{}, session{}, "", errUnauthorized("Bitte melde dich an.")
	}
	u, err := s.users.Find(sess.Username)
	if err != nil {
		switch {
		case errors.Is(err, users.ErrUserNotFound):
			s.sessions.DeleteUser(dir, sess.Username)
			clearSessionCookie(w, r)
			return users.User{}, session{}, "", errForbidden(noAccessMessage)
		case errors.Is(err, users.ErrUnavailable), errors.Is(err, users.ErrInvalidFile):
			s.logger.Printf("Benutzerliste konnte nicht gelesen werden: %v", err)
			return users.User{}, session{}, "", &httpErr{http.StatusInternalServerError, usersUnavailableMessage}
		default:
			s.logger.Printf("Benutzer konnte nicht geladen werden: %v", err)
			return users.User{}, session{}, "", &httpErr{http.StatusInternalServerError, usersUnavailableMessage}
		}
	}
	if !u.Allowed(users.ModuleID) {
		s.sessions.DeleteUser(dir, sess.Username)
		clearSessionCookie(w, r)
		return users.User{}, session{}, "", errForbidden(noAccessMessage)
	}
	return u, sess, token, nil
}

// isHTTPS erkennt eine direkte TLS-Verbindung oder einen TLS-Proxy.
// Der Header X-Forwarded-Proto beeinflusst nur das Secure-Attribut des
// eigenen Cookies und öffnet keinen Zugriff.
func isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPS(r),
	})
}

func clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPS(r),
	})
}

func csrfValid(r *http.Request, sess session) bool {
	got := r.Header.Get("X-CSRF-Token")
	if got == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(sess.CSRF)) == 1
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

func limiterKey(parts ...string) string {
	h := sha256.New()
	for i, p := range parts {
		if i > 0 {
			h.Write([]byte{0})
		}
		h.Write([]byte(p))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// httpErr ist ein Fehler, der direkt als JSON-Antwort an den Browser geht.
type httpErr struct {
	status  int
	message string
}

func errBadRequest(msg string) *httpErr   { return &httpErr{http.StatusBadRequest, msg} }
func errUnauthorized(msg string) *httpErr { return &httpErr{http.StatusUnauthorized, msg} }
func errForbidden(msg string) *httpErr    { return &httpErr{http.StatusForbidden, msg} }
func errNotFound(msg string) *httpErr     { return &httpErr{http.StatusNotFound, msg} }
func errConflict(msg string) *httpErr     { return &httpErr{http.StatusConflict, msg} }
func errTooLarge(msg string) *httpErr     { return &httpErr{http.StatusRequestEntityTooLarge, msg} }

func (s *Server) apiError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func (s *Server) writeHTTPErr(w http.ResponseWriter, e *httpErr) {
	s.apiError(w, e.status, e.message)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func methodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Methode nicht erlaubt."})
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) *httpErr {
	if r.Body == nil {
		return errBadRequest("Ungültige Anfrage.")
	}
	ct := r.Header.Get("Content-Type")
	if ct != "" && !strings.HasPrefix(strings.ToLower(strings.TrimSpace(ct)), "application/json") {
		return errBadRequest("Ungültige Anfrage.")
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBody)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return errTooLarge("Die Anfrage ist zu groß.")
		}
		return errBadRequest("Ungültige Anfrage.")
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errBadRequest("Ungültige Anfrage.")
	}
	return nil
}

type scopeAccess struct {
	scope      string
	root       string
	targetUser string
	targetOwn  bool
	writable   bool
}

// resolveScope prüft den Bereich (shared, private, user:<name>) und liefert
// den erlaubten Wurzelordner. actor ist nil, wenn niemand angemeldet ist.
func (s *Server) resolveScope(cfg config.Config, actor *users.User, scope string, write bool) (scopeAccess, *httpErr) {
	dir := s.dataDir(cfg)
	if err := storage.EnsureBase(dir); err != nil {
		s.logger.Printf("Cloud-Ordner konnten nicht angelegt werden: %v", err)
		return scopeAccess{}, &httpErr{http.StatusInternalServerError, "Interner Fehler."}
	}

	switch {
	case scope == "shared":
		if actor == nil {
			if write || !cfg.PublicReadOnly {
				return scopeAccess{}, errUnauthorized("Bitte melde dich an.")
			}
			return scopeAccess{scope: "shared", root: storage.SharedRoot(dir)}, nil
		}
		return scopeAccess{scope: "shared", root: storage.SharedRoot(dir), writable: true}, nil

	case scope == "private":
		if actor == nil {
			return scopeAccess{}, errUnauthorized("Bitte melde dich an.")
		}
		root, err := storage.EnsurePrivate(dir, actor.Username)
		if err != nil {
			s.logger.Printf("Privater Ordner konnte nicht vorbereitet werden: %v", err)
			return scopeAccess{}, &httpErr{http.StatusInternalServerError, "Interner Fehler."}
		}
		return scopeAccess{scope: "private", root: root, targetUser: actor.Username, targetOwn: true, writable: true}, nil

	case strings.HasPrefix(scope, "user:"):
		if actor == nil {
			return scopeAccess{}, errUnauthorized("Bitte melde dich an.")
		}
		if !actor.IsAdmin() {
			return scopeAccess{}, errForbidden("Kein Zugriff auf fremde private Ordner.")
		}
		target := strings.TrimPrefix(scope, "user:")
		if err := users.ValidateUsername(target); err != nil {
			return scopeAccess{}, errBadRequest("Ungültiger Benutzername.")
		}
		own := target == actor.Username
		if !own && !cfg.AdminCanSeePrivate {
			return scopeAccess{}, errForbidden("Private Ordner anderer sind ausgeblendet.")
		}
		root, err := storage.SafeJoin(storage.PrivateBase(dir), target)
		if err != nil {
			s.logger.Printf("Privater Ordner konnte nicht geprüft werden: %v", err)
			return scopeAccess{}, &httpErr{http.StatusInternalServerError, "Interner Fehler."}
		}
		info, err := os.Lstat(root)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return scopeAccess{}, errNotFound("Ordner nicht gefunden.")
			}
			s.logger.Printf("Privater Ordner konnte nicht geprüft werden: %v", err)
			return scopeAccess{}, &httpErr{http.StatusInternalServerError, "Interner Fehler."}
		}
		if info.Mode()&os.ModeSymlink != 0 {
			s.logger.Printf("Privater Ordner ist ein Symlink und wurde abgelehnt")
			return scopeAccess{}, &httpErr{http.StatusInternalServerError, "Interner Fehler."}
		}
		if !info.IsDir() {
			return scopeAccess{}, errNotFound("Ordner nicht gefunden.")
		}
		return scopeAccess{scope: "user:" + target, root: root, targetUser: target, targetOwn: own, writable: true}, nil
	}
	return scopeAccess{}, errBadRequest("Unbekannter Bereich.")
}

func (s *Server) storageError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, storage.ErrInvalidPath), errors.Is(err, storage.ErrInvalidName):
		s.apiError(w, http.StatusBadRequest, "Ungültiger Pfad oder Name.")
	case errors.Is(err, storage.ErrSymlink):
		s.logger.Printf("Dateizugriff über Symlink wurde abgelehnt")
		s.apiError(w, http.StatusBadRequest, "Ungültiger Pfad oder Name.")
	case errors.Is(err, storage.ErrNotFound):
		s.apiError(w, http.StatusNotFound, "Datei oder Ordner nicht gefunden.")
	case errors.Is(err, storage.ErrExists):
		s.apiError(w, http.StatusConflict, "Dieser Name ist bereits vergeben.")
	case errors.Is(err, storage.ErrNotDir):
		s.apiError(w, http.StatusBadRequest, "Der Pfad ist kein Ordner.")
	case errors.Is(err, storage.ErrNotFile):
		s.apiError(w, http.StatusBadRequest, "Der Pfad ist keine Datei.")
	case errors.Is(err, storage.ErrTooLarge):
		s.apiError(w, http.StatusRequestEntityTooLarge, "Die Datei ist zu groß.")
	default:
		s.logger.Printf("Dateizugriff fehlgeschlagen: %v", err)
		s.apiError(w, http.StatusInternalServerError, "Interner Fehler.")
	}
}
