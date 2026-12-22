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
	u, sess, _, e := s.authenticate(w, r, cfg)
	if e != nil {
		switch e.status {
		case http.StatusUnauthorized:
			// Ohne gültige Benutzerliste ist keine Anmeldung möglich.
			if _, err := s.users.Load(); err != nil {
				s.logger.Printf("Benutzerliste konnte nicht gelesen werden: %v", err)
				s.renderError(w, http.StatusInternalServerError, usersUnavailableMessage)
				return
			}
			s.render(w, http.StatusOK, "login.html", pageData{
				Title:          "Anmelden",
				PublicReadOnly: cfg.PublicReadOnly,
			})
		case http.StatusForbidden:
			s.render(w, http.StatusForbidden, "login.html", pageData{
				Title:          "Anmelden",
				PublicReadOnly: cfg.PublicReadOnly,
				Message:        e.message,
			})
		default:
			s.renderError(w, e.status, e.message)
		}
		return
	}
	s.render(w, http.StatusOK, "files.html", pageData{
		Title:          "Meine Dateien",
		Username:       u.Username,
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
	if u, sess, _, e := s.authenticate(w, r, cfg); e == nil {
		actor = &u
		csrf = sess.CSRF
	} else if e.status != http.StatusUnauthorized {
		s.renderError(w, e.status, e.message)
		return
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
		CSRF:           csrf,
		PublicReadOnly: cfg.PublicReadOnly,
		Scope:          access.scope,
		CanWrite:       access.writable && actor != nil,
	}
	if actor != nil {
		data.Username = actor.Username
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

func (s *Server) handleNotFound(w http.ResponseWriter, r *http.Request) {
	s.renderError(w, http.StatusNotFound, "Diese Seite gibt es nicht.")
}
