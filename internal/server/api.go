package server

import (
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/a043-source/file-cloud/internal/config"
	"github.com/a043-source/file-cloud/internal/storage"
	"github.com/a043-source/file-cloud/internal/users"
)

func (s *Server) handleAPI(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/login":
		s.apiLogin(w, r)
	case "/api/setup":
		s.apiSetup(w, r)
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
	case "/api/admin/users":
		s.apiAdminUsers(w, r)
	case "/api/admin/users/password":
		s.apiAdminSetPassword(w, r)
	case "/api/admin/users/delete":
		s.apiAdminDeleteUser(w, r)
	case "/api/admin/kept-folders/delete":
		s.apiAdminDeleteKeptFolder(w, r)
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

	u, err := s.users.Authenticate(dir, req.Username, req.Password)
	if err != nil {
		if errors.Is(err, users.ErrInvalidCredentials) {
			s.loginLimiter.Fail(key)
			s.apiError(w, http.StatusUnauthorized, "Benutzername oder Passwort ist falsch.")
			return
		}
		s.logger.Printf("Anmeldung fehlgeschlagen: %v", err)
		s.apiError(w, http.StatusInternalServerError, "Interner Fehler.")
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

func (s *Server) apiSetup(w http.ResponseWriter, r *http.Request) {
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

	u, err := s.users.CreateFirst(dir, req.Username, req.Password)
	if err != nil {
		s.userError(w, err)
		return
	}
	if _, err := storage.EnsurePrivate(dir, u.Username); err != nil {
		s.logger.Printf("Privater Ordner des ersten Administrators konnte nicht angelegt werden: %v", err)
		s.userError(w, err)
		return
	}
	token, sess, err := s.sessions.Create(dir, u.Username)
	if err != nil {
		s.logger.Printf("Sitzung konnte nicht angelegt werden: %v", err)
		s.apiError(w, http.StatusInternalServerError, "Interner Fehler.")
		return
	}
	setSessionCookie(w, r, token)
	writeJSON(w, http.StatusCreated, map[string]any{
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
	_, sess, token, ok := s.authenticate(r, cfg)
	if !ok {
		s.apiError(w, http.StatusUnauthorized, "Bitte melde dich an.")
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
	u, sess, _, ok := s.authenticate(r, cfg)
	if !ok {
		s.apiError(w, http.StatusUnauthorized, "Bitte melde dich an.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"username":   u.Username,
		"role":       u.Role,
		"csrf_token": sess.CSRF,
	})
}

func (s *Server) requireActor(w http.ResponseWriter, r *http.Request, cfg config.Config) (users.User, session, bool) {
	u, sess, _, ok := s.authenticate(r, cfg)
	if !ok {
		s.apiError(w, http.StatusUnauthorized, "Bitte melde dich an.")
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

func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request, cfg config.Config) (users.User, session, bool) {
	u, sess, _, ok := s.authenticate(r, cfg)
	if !ok {
		s.apiError(w, http.StatusUnauthorized, "Bitte melde dich an.")
		return users.User{}, session{}, false
	}
	if u.Role != users.RoleAdmin {
		s.apiError(w, http.StatusForbidden, "Diese Funktion ist nur für Administratoren.")
		return users.User{}, session{}, false
	}
	return u, sess, true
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
	if u, _, _, ok := s.authenticate(r, cfg); ok {
		actor = &u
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
	if u, _, _, ok := s.authenticate(r, cfg); ok {
		actor = &u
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

func (s *Server) userError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, users.ErrInvalidUsername):
		s.apiError(w, http.StatusBadRequest, "Der Benutzername muss 2 bis 32 Zeichen haben: Kleinbuchstaben, Ziffern, Bindestrich, Unterstrich oder Punkt. Er darf nicht mit einem Punkt beginnen.")
	case errors.Is(err, users.ErrInvalidPassword):
		s.apiError(w, http.StatusBadRequest, "Das Passwort muss mindestens 8 Zeichen haben (höchstens 72 Byte).")
	case errors.Is(err, users.ErrInvalidRole):
		s.apiError(w, http.StatusBadRequest, "Die Rolle muss admin oder user sein.")
	case errors.Is(err, users.ErrUserExists):
		s.apiError(w, http.StatusConflict, "Diesen Benutzernamen gibt es schon.")
	case errors.Is(err, users.ErrUsersExist):
		s.apiError(w, http.StatusConflict, "Es gibt bereits Benutzer.")
	case errors.Is(err, users.ErrUserNotFound):
		s.apiError(w, http.StatusNotFound, "Benutzer nicht gefunden.")
	case errors.Is(err, users.ErrLastAdmin):
		s.apiError(w, http.StatusConflict, "Der letzte Administrator kann nicht gelöscht werden.")
	case errors.Is(err, users.ErrInvalidCredentials):
		s.apiError(w, http.StatusUnauthorized, "Benutzername oder Passwort ist falsch.")
	default:
		s.logger.Printf("Benutzerverwaltung fehlgeschlagen: %v", err)
		s.apiError(w, http.StatusInternalServerError, "Interner Fehler.")
	}
}

type adminUserView struct {
	Username      string     `json:"username"`
	Role          users.Role `json:"role"`
	CreatedAt     time.Time  `json:"created_at"`
	PrivateSize   *int64     `json:"private_size"`
	PrivateExists bool       `json:"private_exists"`
}

type keptFolderView struct {
	Username string `json:"username"`
	Size     int64  `json:"size"`
}

type adminUsersResponse struct {
	Users       []adminUserView  `json:"users"`
	KeptFolders []keptFolderView `json:"kept_folders"`
}

func (s *Server) apiAdminUsers(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.apiAdminListUsers(w, r)
	case http.MethodPost:
		s.apiAdminCreateUser(w, r)
	default:
		methodNotAllowed(w, "GET, POST")
	}
}

func (s *Server) apiAdminListUsers(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg.Current()
	actor, _, ok := s.requireAdmin(w, r, cfg)
	if !ok {
		return
	}
	dir := s.dataDir(cfg)
	all, err := s.users.List(dir)
	if err != nil {
		s.logger.Printf("Benutzerliste konnte nicht geladen werden: %v", err)
		s.apiError(w, http.StatusInternalServerError, "Interner Fehler.")
		return
	}

	resp := adminUsersResponse{
		Users:       make([]adminUserView, 0, len(all)),
		KeptFolders: []keptFolderView{},
	}
	known := make(map[string]bool, len(all))
	for _, u := range all {
		known[u.Username] = true
		view := adminUserView{Username: u.Username, Role: u.Role, CreatedAt: u.CreatedAt}
		// Private Ordner anderer sind nur sichtbar, wenn admin_can_see_private true ist.
		if cfg.AdminCanSeePrivate || u.Username == actor.Username {
			root, err := storage.PrivateRoot(dir, u.Username)
			if err != nil {
				s.storageError(w, err)
				return
			}
			size, exists, err := storage.DirSize(root)
			if err != nil {
				s.storageError(w, err)
				return
			}
			view.PrivateExists = exists
			if exists {
				sz := size
				view.PrivateSize = &sz
			}
		}
		resp.Users = append(resp.Users, view)
	}

	if cfg.AdminCanSeePrivate {
		names, err := storage.PrivateFolders(dir)
		if err != nil {
			s.storageError(w, err)
			return
		}
		for _, name := range names {
			if known[name] || users.ValidateUsername(name) != nil {
				continue
			}
			root, err := storage.PrivateRoot(dir, name)
			if err != nil {
				continue
			}
			size, exists, err := storage.DirSize(root)
			if err != nil {
				s.storageError(w, err)
				return
			}
			if exists {
				resp.KeptFolders = append(resp.KeptFolders, keptFolderView{Username: name, Size: size})
			}
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) apiAdminCreateUser(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg.Current()
	_, sess, ok := s.requireAdmin(w, r, cfg)
	if !ok {
		return
	}
	if !s.requireCSRF(w, r, sess) {
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Role     string `json:"role"`
	}
	if e := decodeJSONBody(w, r, &req); e != nil {
		s.writeHTTPErr(w, e)
		return
	}
	role := req.Role
	if role == "" {
		role = string(users.RoleUser)
	}
	dir := s.dataDir(cfg)
	u, err := s.users.Create(dir, req.Username, req.Password, role)
	if err != nil {
		s.userError(w, err)
		return
	}
	if _, err := storage.EnsurePrivate(dir, u.Username); err != nil {
		s.logger.Printf("Privater Ordner konnte nicht angelegt werden: %v", err)
		if _, rollbackErr := s.users.Delete(dir, u.Username); rollbackErr != nil {
			s.logger.Printf("Benutzer konnte nach Fehler nicht zurückgenommen werden: %v", rollbackErr)
		}
		s.apiError(w, http.StatusInternalServerError, "Interner Fehler.")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"username":   u.Username,
		"role":       u.Role,
		"created_at": u.CreatedAt,
	})
}

func (s *Server) apiAdminSetPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	cfg := s.cfg.Current()
	_, sess, ok := s.requireAdmin(w, r, cfg)
	if !ok {
		return
	}
	if !s.requireCSRF(w, r, sess) {
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if e := decodeJSONBody(w, r, &req); e != nil {
		s.writeHTTPErr(w, e)
		return
	}
	dir := s.dataDir(cfg)
	if _, err := s.users.SetPassword(dir, req.Username, req.Password); err != nil {
		s.userError(w, err)
		return
	}
	// Nach einer Passwortänderung sind alle alten Sitzungen dieser Person ungültig.
	s.sessions.DeleteUser(dir, req.Username)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) apiAdminDeleteUser(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	cfg := s.cfg.Current()
	_, sess, ok := s.requireAdmin(w, r, cfg)
	if !ok {
		return
	}
	if !s.requireCSRF(w, r, sess) {
		return
	}
	var req struct {
		Username     string `json:"username"`
		DeleteFolder bool   `json:"delete_folder"`
	}
	if e := decodeJSONBody(w, r, &req); e != nil {
		s.writeHTTPErr(w, e)
		return
	}
	dir := s.dataDir(cfg)
	if _, err := s.users.Delete(dir, req.Username); err != nil {
		s.userError(w, err)
		return
	}
	// Ein gelöschter Benutzer verliert sofort alle Sitzungen.
	s.sessions.DeleteUser(dir, req.Username)

	folderDeleted := false
	if req.DeleteFolder {
		root, err := storage.PrivateRoot(dir, req.Username)
		if err == nil {
			err = storage.DeleteRoot(root)
		}
		if err != nil {
			s.logger.Printf("Privater Ordner eines gelöschten Benutzers konnte nicht gelöscht werden: %v", err)
		} else {
			folderDeleted = true
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "folder_deleted": folderDeleted})
}

func (s *Server) apiAdminDeleteKeptFolder(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	cfg := s.cfg.Current()
	_, sess, ok := s.requireAdmin(w, r, cfg)
	if !ok {
		return
	}
	if !s.requireCSRF(w, r, sess) {
		return
	}
	if !cfg.AdminCanSeePrivate {
		s.apiError(w, http.StatusForbidden, "Private Ordner anderer sind ausgeblendet.")
		return
	}
	var req struct {
		Username string `json:"username"`
	}
	if e := decodeJSONBody(w, r, &req); e != nil {
		s.writeHTTPErr(w, e)
		return
	}
	if err := users.ValidateUsername(req.Username); err != nil {
		s.apiError(w, http.StatusBadRequest, "Ungültiger Benutzername.")
		return
	}
	dir := s.dataDir(cfg)
	if _, err := s.users.Get(dir, req.Username); err == nil {
		s.apiError(w, http.StatusConflict, "Für diesen Namen gibt es noch ein Benutzerkonto.")
		return
	} else if !errors.Is(err, users.ErrUserNotFound) {
		s.logger.Printf("Benutzerprüfung fehlgeschlagen: %v", err)
		s.apiError(w, http.StatusInternalServerError, "Interner Fehler.")
		return
	}
	if err := storage.EnsureBase(dir); err != nil {
		s.logger.Printf("Cloud-Ordner konnten nicht angelegt werden: %v", err)
		s.apiError(w, http.StatusInternalServerError, "Interner Fehler.")
		return
	}
	root, err := storage.SafeJoin(storage.PrivateBase(dir), req.Username)
	if err != nil {
		s.storageError(w, err)
		return
	}
	info, err := os.Lstat(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.apiError(w, http.StatusNotFound, "Ordner nicht gefunden.")
			return
		}
		s.logger.Printf("Aufbewahrter Ordner konnte nicht geprüft werden: %v", err)
		s.apiError(w, http.StatusInternalServerError, "Interner Fehler.")
		return
	}
	if info.Mode()&os.ModeSymlink != 0 {
		s.storageError(w, storage.ErrSymlink)
		return
	}
	if !info.IsDir() {
		s.apiError(w, http.StatusNotFound, "Ordner nicht gefunden.")
		return
	}
	if err := storage.DeleteRoot(root); err != nil {
		s.storageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
