package server

import (
	"bytes"
	"net/http"
	"strings"

	"github.com/a043-source/file-cloud/internal/users"
)

type pageData struct {
	Title          string
	Username       string
	IsAdmin        bool
	CSRF           string
	PublicReadOnly bool
	Scope          string
	CanWrite       bool
	Message        string
	// Start blendet oben den eigenen Ordner ein, MyFolder ist dessen Bereich.
	Start         bool
	MyFolder      string
	MyFolderLabel string
}

func (s *Server) render(w http.ResponseWriter, status int, name string, data pageData) {
	var buf bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&buf, name, data); err != nil {
		s.logger.Printf("Template %s konnte nicht ausgeführt werden: %v", name, err)
		http.Error(w, "Interner Fehler.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) renderError(w http.ResponseWriter, status int, message string) {
	s.render(w, status, "error.html", pageData{Title: "Fehler", Message: message})
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg.Current()
	dir := s.dataDir(cfg)
	hasUsers, err := s.users.HasUsers(dir)
	if err != nil {
		s.logger.Printf("Benutzerdatei konnte nicht gelesen werden: %v", err)
		s.renderError(w, http.StatusInternalServerError, "Interner Fehler.")
		return
	}
	if !hasUsers {
		s.render(w, http.StatusOK, "setup.html", pageData{
			Title:          "Erster Administrator",
			PublicReadOnly: cfg.PublicReadOnly,
		})
		return
	}
	u, sess, _, ok := s.authenticate(r, cfg)
	if !ok {
		s.render(w, http.StatusOK, "login.html", pageData{
			Title:          "Anmelden",
			PublicReadOnly: cfg.PublicReadOnly,
		})
		return
	}
	s.render(w, http.StatusOK, "files.html", pageData{
		Title:          "Meine Dateien",
		Username:       u.Username,
		IsAdmin:        u.Role == users.RoleAdmin,
		CSRF:           sess.CSRF,
		PublicReadOnly: cfg.PublicReadOnly,
		Scope:          "shared",
		Start:          true,
		MyFolder:       "private",
		MyFolderLabel:  u.Username,
		CanWrite:       true,
	})
}

func (s *Server) handleFilesPage(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg.Current()
	scope := r.URL.Query().Get("scope")
	if scope == "" {
		scope = "shared"
	}

	var actor *users.User
	csrf := ""
	if u, sess, _, ok := s.authenticate(r, cfg); ok {
		actor = &u
		csrf = sess.CSRF
	}

	access, e := s.resolveScope(cfg, actor, scope, false)
	if e != nil {
		status := e.status
		if status == http.StatusUnauthorized {
			status = http.StatusForbidden
		}
		s.renderError(w, status, e.message)
		return
	}

	title := "Gemeinsam"
	switch {
	case access.scope == "private":
		title = "Mein Ordner"
	case strings.HasPrefix(access.scope, "user:"):
		title = "Privater Ordner von " + access.targetUser
	}

	data := pageData{
		Title:          title,
		Username:       "",
		IsAdmin:        false,
		CSRF:           csrf,
		PublicReadOnly: cfg.PublicReadOnly,
		Scope:          access.scope,
		CanWrite:       access.writable && actor != nil,
	}
	if actor != nil {
		data.Username = actor.Username
		data.IsAdmin = actor.Role == users.RoleAdmin
		// Auf der eigenen Seite bekommt die Person oben ihren Ordner mit dem privaten Zeug.
		if access.scope == "shared" {
			data.Start = true
			data.MyFolder = "private"
			data.MyFolderLabel = actor.Username
		}
		if access.scope == "user:"+actor.Username {
			data.MyFolderLabel = actor.Username
		}
	}
	if data.MyFolderLabel == "" {
		data.MyFolderLabel = access.targetUser
	}
	s.render(w, http.StatusOK, "files.html", data)
}

func (s *Server) handleAdminPage(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg.Current()
	u, sess, _, ok := s.authenticate(r, cfg)
	if !ok {
		s.renderError(w, http.StatusForbidden, "Bitte melde dich als Administrator an.")
		return
	}
	if u.Role != users.RoleAdmin {
		s.renderError(w, http.StatusForbidden, "Diese Seite ist nur für Administratoren.")
		return
	}
	s.render(w, http.StatusOK, "admin.html", pageData{
		Title:          "Verwaltung",
		Username:       u.Username,
		IsAdmin:        true,
		CSRF:           sess.CSRF,
		PublicReadOnly: cfg.PublicReadOnly,
	})
}

func (s *Server) handleNotFound(w http.ResponseWriter, r *http.Request) {
	s.renderError(w, http.StatusNotFound, "Diese Seite gibt es nicht.")
}
