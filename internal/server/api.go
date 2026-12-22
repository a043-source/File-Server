package server

import (
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/a043-source/file-cloud/internal/config"
	"github.com/a043-source/file-cloud/internal/storage"
	"github.com/a043-source/file-cloud/internal/users"
)

func (s *Server) handleAPI(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/login":
		s.apiLogin(w, r)
	case "/api/logout":
		s.apiLogout(w, r)
	case "/api/me":
		s.apiMe(w, r)
	case "/api/files":
		s.apiFiles(w, r)
	case "/api/download":
		s.apiDownload(w, r)
	case "/api/upload":
		s.apiUpload(w, r)
	case "/api/mkdir":
		s.apiMkdir(w, r)
	case "/api/rename":
		s.apiRename(w, r)
	case "/api/delete":
		s.apiDelete(w, r)
	default:
		s.apiError(w, http.StatusNotFound, "Nicht gefunden.")
	}
}

func (s *Server) apiLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	cfg := s.cfg.Current()
	dir := s.dataDir(cfg)

	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if e := decodeJSONBody(w, r, &req); e != nil {
		s.writeHTTPErr(w, e)
		return
	}

	key := limiterKey("login", clientIP(r), strings.ToLower(req.Username))
	if wait, blocked := s.loginLimiter.Blocked(key); blocked {
		secs := int(math.Ceil(wait.Seconds()))
		if secs < 1 {
			secs = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		s.apiError(w, http.StatusTooManyRequests, "Zu viele Versuche. Bitte warte kurz und versuche es dann erneut.")
		return
	}

	u, err := s.users.Authenticate(req.Username, req.Password)
	if err != nil {
		switch {
		case errors.Is(err, users.ErrInvalidCredentials):
			s.loginLimiter.Fail(key)
			s.apiError(w, http.StatusUnauthorized, "Benutzername oder Passwort ist falsch.")
		case errors.Is(err, users.ErrNoAccess):
			s.loginLimiter.Reset(key)
			s.apiError(w, http.StatusForbidden, noAccessMessage)
		default:
			s.logger.Printf("Anmeldung fehlgeschlagen: %v", err)
			s.apiError(w, http.StatusInternalServerError, usersUnavailableMessage)
		}
		return
	}
	s.loginLimiter.Reset(key)

	token, sess, err := s.sessions.Create(dir, u.Username)
	if err != nil {
		s.logger.Printf("Sitzung konnte nicht angelegt werden: %v", err)
		s.apiError(w, http.StatusInternalServerError, "Interner Fehler.")
		return
	}
	setSessionCookie(w, r, token)
	writeJSON(w, http.StatusOK, map[string]any{
		"username":   u.Username,
		"role":       u.Role,
		"csrf_token": sess.CSRF,
	})
}

func (s *Server) apiLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	cfg := s.cfg.Current()
	_, sess, token, e := s.authenticate(w, r, cfg)
	if e != nil {
		s.writeHTTPErr(w, e)
		return
	}
	if !csrfValid(r, sess) {
		s.apiError(w, http.StatusForbidden, "Sicherheitsprüfung fehlgeschlagen. Bitte lade die Seite neu.")
		return
	}
	s.sessions.Delete(token)
	clearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) apiMe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	cfg := s.cfg.Current()
	u, sess, _, e := s.authenticate(w, r, cfg)
	if e != nil {
		s.writeHTTPErr(w, e)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"username":   u.Username,
		"role":       u.Role,
		"csrf_token": sess.CSRF,
	})
}

func (s *Server) requireActor(w http.ResponseWriter, r *http.Request, cfg config.Config) (users.User, session, bool) {
	u, sess, _, e := s.authenticate(w, r, cfg)
	if e != nil {
		s.writeHTTPErr(w, e)
		return users.User{}, session{}, false
	}
	return u, sess, true
}

func (s *Server) requireCSRF(w http.ResponseWriter, r *http.Request, sess session) bool {
	if !csrfValid(r, sess) {
		s.apiError(w, http.StatusForbidden, "Sicherheitsprüfung fehlgeschlagen. Bitte lade die Seite neu.")
		return false
	}
	return true
}

func (s *Server) apiFiles(w http.ResponseWriter, r *http.Request) {
	s.serveFileList(w, r, r.URL.Query().Get("scope"), r.URL.Query().Get("path"))
}

// serveFileList liefert die Einträge eines Ordners als JSON.
func (s *Server) serveFileList(w http.ResponseWriter, r *http.Request, scope, path string) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	cfg := s.cfg.Current()
	var actor *users.User
	if u, _, _, e := s.authenticate(w, r, cfg); e == nil {
		actor = &u
	} else if e.status != http.StatusUnauthorized {
		s.writeHTTPErr(w, e)
		return
	}
	access, e := s.resolveScope(cfg, actor, scope, false)
	if e != nil {
		s.writeHTTPErr(w, e)
		return
	}
	entries, err := storage.List(access.root, path)
	if err != nil {
		s.storageError(w, err)
		return
	}
	if entries == nil {
		entries = []storage.Entry{}
	}
	writeJSON(w, http.StatusOK, entries)
}

func (s *Server) apiDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	cfg := s.cfg.Current()
	var actor *users.User
	if u, _, _, e := s.authenticate(w, r, cfg); e == nil {
		actor = &u
	} else if e.status != http.StatusUnauthorized {
		s.writeHTTPErr(w, e)
		return
	}
	q := r.URL.Query()
	access, e := s.resolveScope(cfg, actor, q.Get("scope"), false)
	if e != nil {
		s.writeHTTPErr(w, e)
		return
	}
	f, info, err := storage.Open(access.root, q.Get("path"))
	if err != nil {
		s.storageError(w, err)
		return
	}
	defer f.Close()

	name := info.Name()
	disp := mime.FormatMediaType("attachment", map[string]string{"filename": name})
	if disp == "" {
		disp = "attachment"
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", disp)
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, name, info.ModTime(), f)
}

type uploadedFile struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

func uploadBaseName(raw string) string {
	raw = strings.ReplaceAll(raw, "\\", "/")
	if i := strings.LastIndex(raw, "/"); i >= 0 {
		raw = raw[i+1:]
	}
	return raw
}

func (s *Server) apiUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	cfg := s.cfg.Current()
	actor, sess, ok := s.requireActor(w, r, cfg)
	if !ok {
		return
	}
	if !s.requireCSRF(w, r, sess) {
		return
	}
	q := r.URL.Query()
	access, e := s.resolveScope(cfg, &actor, q.Get("scope"), true)
	if e != nil {
		s.writeHTTPErr(w, e)
		return
	}
	if !access.writable {
		s.apiError(w, http.StatusForbidden, "Keine Schreibrechte in diesem Bereich.")
		return
	}

	rlKey := limiterKey("upload", clientIP(r), actor.Username)
	if allowed, wait := s.uploadLimiter.Allow(rlKey); !allowed {
		secs := int(math.Ceil(wait.Seconds()))
		if secs < 1 {
			secs = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		s.apiError(w, http.StatusTooManyRequests, "Zu viele Uploads. Bitte warte einen Moment.")
		return
	}

	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		s.apiError(w, http.StatusBadRequest, "Bitte Dateien als multipart/form-data senden.")
		return
	}
	maxBytes := int64(cfg.MaxUploadMB) << 20
	totalLimit := maxBytes*maxUploadFiles + maxFormOverhead
	r.Body = http.MaxBytesReader(w, r.Body, totalLimit)
	mr, err := r.MultipartReader()
	if err != nil {
		s.apiError(w, http.StatusBadRequest, "Ungültige Upload-Anfrage.")
		return
	}

	uploaded := make([]uploadedFile, 0, 1)
	for {
		part, partErr := mr.NextPart()
		if partErr == io.EOF {
			break
		}
		if partErr != nil {
			var mbe *http.MaxBytesError
			if errors.As(partErr, &mbe) {
				s.apiError(w, http.StatusRequestEntityTooLarge, "Zu viele oder zu große Dateien.")
			} else {
				s.apiError(w, http.StatusBadRequest, "Ungültige Upload-Anfrage.")
			}
			return
		}
		rawName := part.FileName()
		if rawName == "" {
			_ = part.Close()
			continue
		}
		if len(uploaded) >= maxUploadFiles {
			_ = part.Close()
			s.apiError(w, http.StatusRequestEntityTooLarge, "Zu viele Dateien auf einmal (höchstens 20).")
			return
		}
		name := uploadBaseName(rawName)
		if err := storage.ValidateName(name); err != nil {
			_ = part.Close()
			s.apiError(w, http.StatusBadRequest, "Mindestens ein Dateiname ist ungültig.")
			return
		}
		size, saveErr := storage.Upload(access.root, q.Get("path"), name, part, maxBytes)
		_ = part.Close()
		if saveErr != nil {
			var mbe *http.MaxBytesError
			switch {
			case errors.As(saveErr, &mbe):
				s.apiError(w, http.StatusRequestEntityTooLarge, "Zu viele oder zu große Dateien.")
			case errors.Is(saveErr, storage.ErrTooLarge):
				s.apiError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("Die Datei ist zu groß (höchstens %d MB).", cfg.MaxUploadMB))
			default:
				s.storageError(w, saveErr)
			}
			return
		}
		uploaded = append(uploaded, uploadedFile{Name: name, Size: size})
	}
	if len(uploaded) == 0 {
		s.apiError(w, http.StatusBadRequest, "Keine Datei ausgewählt.")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"uploaded": uploaded, "count": len(uploaded)})
}

type mkdirRequest struct {
	Scope string `json:"scope"`
	Path  string `json:"path"`
	Name  string `json:"name"`
}

func (s *Server) apiMkdir(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	cfg := s.cfg.Current()
	actor, sess, ok := s.requireActor(w, r, cfg)
	if !ok {
		return
	}
	if !s.requireCSRF(w, r, sess) {
		return
	}
	var req mkdirRequest
	if e := decodeJSONBody(w, r, &req); e != nil {
		s.writeHTTPErr(w, e)
		return
	}
	access, e := s.resolveScope(cfg, &actor, req.Scope, true)
	if e != nil {
		s.writeHTTPErr(w, e)
		return
	}
	if !access.writable {
		s.apiError(w, http.StatusForbidden, "Keine Schreibrechte in diesem Bereich.")
		return
	}
	if err := storage.Mkdir(access.root, req.Path, req.Name); err != nil {
		s.storageError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "name": req.Name})
}

type renameRequest struct {
	Scope   string `json:"scope"`
	Path    string `json:"path"`
	NewName string `json:"new_name"`
}

func (s *Server) apiRename(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	cfg := s.cfg.Current()
	actor, sess, ok := s.requireActor(w, r, cfg)
	if !ok {
		return
	}
	if !s.requireCSRF(w, r, sess) {
		return
	}
	var req renameRequest
	if e := decodeJSONBody(w, r, &req); e != nil {
		s.writeHTTPErr(w, e)
		return
	}
	access, e := s.resolveScope(cfg, &actor, req.Scope, true)
	if e != nil {
		s.writeHTTPErr(w, e)
		return
	}
	if !access.writable {
		s.apiError(w, http.StatusForbidden, "Keine Schreibrechte in diesem Bereich.")
		return
	}
	if err := storage.Rename(access.root, req.Path, req.NewName); err != nil {
		s.storageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "name": req.NewName})
}

type deleteRequest struct {
	Scope string `json:"scope"`
	Path  string `json:"path"`
}

func (s *Server) apiDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	cfg := s.cfg.Current()
	actor, sess, ok := s.requireActor(w, r, cfg)
	if !ok {
		return
	}
	if !s.requireCSRF(w, r, sess) {
		return
	}
	var req deleteRequest
	if e := decodeJSONBody(w, r, &req); e != nil {
		s.writeHTTPErr(w, e)
		return
	}
	access, e := s.resolveScope(cfg, &actor, req.Scope, true)
	if e != nil {
		s.writeHTTPErr(w, e)
		return
	}
	if !access.writable {
		s.apiError(w, http.StatusForbidden, "Keine Schreibrechte in diesem Bereich.")
		return
	}
	if err := storage.Delete(access.root, req.Path); err != nil {
		s.storageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
