package server

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/a043-source/file-cloud/internal/config"
	"github.com/a043-source/file-cloud/internal/storage"
	"github.com/a043-source/file-cloud/internal/users"
	"golang.org/x/crypto/bcrypt"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type testEnv struct {
	t         *testing.T
	srv       *Server
	ts        *httptest.Server
	cfgPath   string
	dataDir   string
	usersPath string
	clock     *fakeClock
	cfg       config.Config
}

func writeConfigFile(t *testing.T, path string, cfg config.Config) {
	t.Helper()
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func hashTestPassword(t *testing.T, password string) string {
	t.Helper()
	h, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	return string(h)
}

func testSharedUser(t *testing.T, username, password string, role users.Role, modules []string) users.User {
	t.Helper()
	if modules == nil {
		modules = []string{}
	}
	return users.User{
		Username:     username,
		Role:         role,
		PasswordHash: hashTestPassword(t, password),
		Modules:      modules,
		CreatedAt:    "2026-12-21T12:00:00Z",
		UpdatedAt:    "2026-12-21T12:00:00Z",
	}
}

func newTestEnv(t *testing.T, configure func(*config.Config), options func(*Options)) *testEnv {
	t.Helper()
	cfg := config.Config{
		ListenAddr:         ":8080",
		DataDir:            filepath.Join(t.TempDir(), "data"),
		MaxUploadMB:        1,
		PublicReadOnly:     false,
		AdminCanSeePrivate: true,
	}
	if configure != nil {
		configure(&cfg)
	}
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	writeConfigFile(t, cfgPath, cfg)
	usersPath := filepath.Join(t.TempDir(), "users.json")
	defaultList := users.File{
		Version:       1,
		AdminUsername: "admin",
		Users:         []users.User{testSharedUser(t, "admin", "geheim123", users.RoleAdmin, []string{"*"})},
	}
	userData, err := json.MarshalIndent(defaultList, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(usersPath, userData, 0o600); err != nil {
		t.Fatal(err)
	}
	quiet := log.New(io.Discard, "", 0)
	store, err := config.NewStore(cfgPath, config.Defaults(), quiet)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	clock := newFakeClock()
	opts := Options{Now: clock.Now, Logger: quiet, UsersPath: usersPath}
	if options != nil {
		options(&opts)
	}
	srv, err := New(store, opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &testEnv{t: t, srv: srv, ts: ts, cfgPath: cfgPath, dataDir: cfg.DataDir, usersPath: usersPath, clock: clock, cfg: cfg}
}

func (e *testEnv) readSharedUsers() users.File {
	e.t.Helper()
	data, err := os.ReadFile(e.usersPath)
	if err != nil {
		e.t.Fatalf("users.json lesen: %v", err)
	}
	var f users.File
	if err := json.Unmarshal(data, &f); err != nil {
		e.t.Fatalf("users.json ungültig: %v", err)
	}
	return f
}

func (e *testEnv) writeSharedUsers(f users.File) {
	e.t.Helper()
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(e.usersPath, data, 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func (e *testEnv) addUser(username, password, role string, modules []string) {
	e.t.Helper()
	f := e.readSharedUsers()
	f.Users = append(f.Users, testSharedUser(e.t, username, password, users.Role(role), modules))
	e.writeSharedUsers(f)
}

func (e *testEnv) setModules(username string, modules []string) {
	e.t.Helper()
	f := e.readSharedUsers()
	found := false
	for i := range f.Users {
		if f.Users[i].Username == username {
			f.Users[i].Modules = modules
			found = true
		}
	}
	if !found {
		e.t.Fatalf("Benutzer %q nicht gefunden", username)
	}
	e.writeSharedUsers(f)
}

func (e *testEnv) removeUser(username string) {
	e.t.Helper()
	f := e.readSharedUsers()
	out := f.Users[:0]
	for _, u := range f.Users {
		if u.Username != username {
			out = append(out, u)
		}
	}
	f.Users = out
	e.writeSharedUsers(f)
}

func (e *testEnv) updateConfig(mut func(*config.Config)) {
	e.t.Helper()
	mut(&e.cfg)
	writeConfigFile(e.t, e.cfgPath, e.cfg)
}

type testClient struct {
	t        *testing.T
	base     string
	http     *http.Client
	csrf     string
	username string
}

func (e *testEnv) newClient() *testClient {
	e.t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		e.t.Fatal(err)
	}
	return &testClient{t: e.t, base: e.ts.URL, http: &http.Client{Jar: jar}}
}

func (c *testClient) request(method, path string, body io.Reader, contentType, csrf string) (*http.Response, []byte) {
	c.t.Helper()
	req, err := http.NewRequest(method, c.base+path, body)
	if err != nil {
		c.t.Fatalf("NewRequest %s: %v", path, err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatalf("%s %s: %v", method, path, err)
	}
	data, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		c.t.Fatalf("Antwort lesen: %v", err)
	}
	return resp, data
}

func (c *testClient) get(path string) (*http.Response, []byte) {
	return c.request(http.MethodGet, path, nil, "", "")
}

func (c *testClient) postJSON(path string, payload any) (*http.Response, []byte) {
	c.t.Helper()
	data, err := json.Marshal(payload)
	if err != nil {
		c.t.Fatal(err)
	}
	return c.request(http.MethodPost, path, bytes.NewReader(data), "application/json", c.csrf)
}

type testFile struct {
	Name    string
	Content string
}

func multipartBody(t *testing.T, files []testFile) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, f := range files {
		part, err := mw.CreateFormFile("file", f.Name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(part, f.Content); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf, mw.FormDataContentType()
}

func (c *testClient) uploadWithCSRF(scope, dir string, files []testFile, csrf string) (*http.Response, []byte) {
	c.t.Helper()
	body, ct := multipartBody(c.t, files)
	u := "/api/upload?scope=" + url.QueryEscape(scope) + "&path=" + url.QueryEscape(dir)
	return c.request(http.MethodPost, u, body, ct, csrf)
}

func (c *testClient) upload(scope, dir string, files []testFile) (*http.Response, []byte) {
	return c.uploadWithCSRF(scope, dir, files, c.csrf)
}

func truncateText(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

func expectStatus(t *testing.T, resp *http.Response, want int, body []byte) {
	t.Helper()
	if resp.StatusCode != want {
		t.Fatalf("Status %d, erwartet %d; Antwort: %s", resp.StatusCode, want, truncateText(string(body), 600))
	}
}

func expectError(t *testing.T, resp *http.Response, body []byte, want int) string {
	t.Helper()
	expectStatus(t, resp, want, body)
	var out struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.Error == "" {
		t.Fatalf("Fehlerantwort ist kein JSON mit error: %s", truncateText(string(body), 600))
	}
	return out.Error
}

func expectContains(t *testing.T, body []byte, needles ...string) {
	t.Helper()
	text := string(body)
	for _, needle := range needles {
		if !strings.Contains(text, needle) {
			t.Errorf("Antwort enthält %q nicht: %s", needle, truncateText(text, 400))
		}
	}
}

func expectNotContains(t *testing.T, body []byte, needles ...string) {
	t.Helper()
	text := string(body)
	for _, needle := range needles {
		if strings.Contains(text, needle) {
			t.Errorf("Antwort enthält %q unerwartet: %s", needle, truncateText(text, 400))
		}
	}
}

type authResult struct {
	Username string `json:"username"`
	Role     string `json:"role"`
	CSRF     string `json:"csrf_token"`
}

func parseAuth(t *testing.T, body []byte) authResult {
	t.Helper()
	var out authResult
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("Antwort ist kein Auth-JSON: %v (%s)", err, truncateText(string(body), 300))
	}
	return out
}

func (c *testClient) login(username, password string) authResult {
	c.t.Helper()
	resp, body := c.postJSON("/api/login", map[string]string{"username": username, "password": password})
	expectStatus(c.t, resp, http.StatusOK, body)
	res := parseAuth(c.t, body)
	if res.Username != username || res.CSRF == "" {
		c.t.Fatalf("Login-Antwort unerwartet: %+v", res)
	}
	c.csrf = res.CSRF
	c.username = username
	return res
}

func decodeEntries(t *testing.T, body []byte) []storage.Entry {
	t.Helper()
	var entries []storage.Entry
	if err := json.Unmarshal(body, &entries); err != nil {
		t.Fatalf("Dateiliste ist kein JSON: %v (%s)", err, truncateText(string(body), 300))
	}
	return entries
}

func (c *testClient) listFiles(scope, path string) []storage.Entry {
	c.t.Helper()
	resp, body := c.get("/api/files?scope=" + url.QueryEscape(scope) + "&path=" + url.QueryEscape(path))
	expectStatus(c.t, resp, http.StatusOK, body)
	return decodeEntries(c.t, body)
}

func entryNames(entries []storage.Entry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name)
	}
	return out
}

func hasEntry(entries []storage.Entry, name string) bool {
	for _, e := range entries {
		if e.Name == name {
			return true
		}
	}
	return false
}

func (e *testEnv) directPost(remoteAddr, path, jsonBody, csrf string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(jsonBody))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = remoteAddr
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestLoginLogout(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	anon := e.newClient()

	resp, body := anon.get("/api/me")
	expectError(t, resp, body, http.StatusUnauthorized)
	resp, body = anon.get("/api/files?scope=shared")
	expectError(t, resp, body, http.StatusUnauthorized)

	resp, body = anon.get("/")
	expectStatus(t, resp, http.StatusOK, body)
	expectContains(t, body, "Anmelden", `data-page="login"`, "/static/app.css", "/static/app.js")
	expectNotContains(t, body, "Ersten Administrator anlegen", `data-page="setup"`, `href="/admin"`, "http://", "https://")

	admin := e.newClient()
	first := admin.login("admin", "geheim123")
	if first.Username != "admin" || first.Role != "admin" {
		t.Fatalf("Erster Benutzer ist nicht Admin: %+v", first)
	}
	resp, body = admin.get("/api/me")
	expectStatus(t, resp, http.StatusOK, body)
	me := parseAuth(t, body)
	if me.Username != "admin" || me.Role != "admin" || me.CSRF != admin.csrf {
		t.Fatalf("/api/me = %+v", me)
	}

	// Eigene Benutzerverwaltung, Setup und Admin-Seite gibt es nicht mehr.
	resp, body = anon.postJSON("/api/setup", map[string]string{"username": "zweiter", "password": "geheim123"})
	expectError(t, resp, body, http.StatusNotFound)
	resp, body = admin.get("/admin")
	expectStatus(t, resp, http.StatusNotFound, body)
	expectContains(t, body, "Diese Seite gibt es nicht.")
	for _, p := range []string{"/api/admin/users", "/api/admin/users/password", "/api/admin/users/delete", "/api/admin/kept-folders/delete"} {
		resp, body = admin.get(p)
		expectError(t, resp, body, http.StatusNotFound)
		resp, body = admin.postJSON(p, map[string]string{})
		expectError(t, resp, body, http.StatusNotFound)
	}

	// Falsche Anmeldung: gleiche Meldung für falsches Passwort und unbekannten Namen.
	loginClient := e.newClient()
	resp, body = loginClient.postJSON("/api/login", map[string]string{"username": "admin", "password": "falsch123"})
	wrongPassword := expectError(t, resp, body, http.StatusUnauthorized)
	resp, body = loginClient.postJSON("/api/login", map[string]string{"username": "gibtsnicht", "password": "falsch123"})
	unknownUser := expectError(t, resp, body, http.StatusUnauthorized)
	if wrongPassword != unknownUser {
		t.Fatalf("Fehlermeldungen unterscheiden sich: %q gegen %q", wrongPassword, unknownUser)
	}
	expectNotContains(t, []byte(wrongPassword), "gibtsnicht", "admin")

	// Erfolgreiche Anmeldung und Cookie-Eigenschaften.
	resp, body = loginClient.postJSON("/api/login", map[string]string{"username": "admin", "password": "geheim123"})
	expectStatus(t, resp, http.StatusOK, body)
	loginResult := parseAuth(t, body)
	if loginResult.CSRF == "" || loginResult.Role != "admin" {
		t.Fatalf("Login-Antwort = %+v", loginResult)
	}
	loginClient.csrf = loginResult.CSRF
	loginClient.username = "admin"
	var cookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == sessionCookieName {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatalf("Session-Cookie fehlt")
	}
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode || cookie.Secure || cookie.Path != "/" {
		t.Fatalf("Cookie-Eigenschaften falsch: %+v", cookie)
	}

	// CSRF-Schutz beim Abmelden.
	resp, body = loginClient.request(http.MethodPost, "/api/logout", strings.NewReader(`{}`), "application/json", "")
	expectError(t, resp, body, http.StatusForbidden)
	resp, body = loginClient.request(http.MethodPost, "/api/logout", strings.NewReader(`{}`), "application/json", "falscher-token")
	expectError(t, resp, body, http.StatusForbidden)
	resp, body = loginClient.get("/api/me")
	expectStatus(t, resp, http.StatusOK, body)

	resp, body = loginClient.postJSON("/api/logout", map[string]string{})
	expectStatus(t, resp, http.StatusOK, body)
	resp, body = loginClient.get("/api/me")
	expectError(t, resp, body, http.StatusUnauthorized)

	// Falsche Methoden und unbekannte API-Pfade liefern JSON.
	resp, body = loginClient.get("/api/logout")
	expectError(t, resp, body, http.StatusMethodNotAllowed)
	resp, body = loginClient.get("/api/unbekannt")
	expectError(t, resp, body, http.StatusNotFound)
}

func TestSessionCookieSecureWithHTTPS(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	tlsSrv := httptest.NewTLSServer(e.srv.Handler())
	defer tlsSrv.Close()

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := tlsSrv.Client()
	client.Jar = jar
	resp, err := client.Post(tlsSrv.URL+"/api/login", "application/json", strings.NewReader(`{"username":"admin","password":"geheim123"}`))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	expectStatus(t, resp, http.StatusOK, body)

	var cookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == sessionCookieName {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatalf("Session-Cookie fehlt")
	}
	if !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("HTTPS-Cookie muss Secure, HttpOnly und SameSite=Lax sein: %+v", cookie)
	}
}

func TestSessionCookieSecureBehindTLSProxy(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	req, err := http.NewRequest(http.MethodPost, e.ts.URL+"/api/login", strings.NewReader(`{"username":"admin","password":"geheim123"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-Proto", "https")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	expectStatus(t, resp, http.StatusOK, body)
	var cookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == sessionCookieName {
			cookie = c
		}
	}
	if cookie == nil || !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("Cookie hinter TLS-Proxy muss Secure, HttpOnly und SameSite=Lax sein: %+v", cookie)
	}
}

func TestSessionExpiresAfterIdle(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	admin := e.newClient()
	admin.login("admin", "geheim123")

	e.clock.Advance(11 * time.Hour)
	resp, body := admin.get("/api/me")
	expectStatus(t, resp, http.StatusOK, body)

	e.clock.Advance(11 * time.Hour)
	resp, body = admin.get("/api/me")
	expectStatus(t, resp, http.StatusOK, body)

	e.clock.Advance(12*time.Hour + time.Second)
	resp, body = admin.get("/api/me")
	expectError(t, resp, body, http.StatusUnauthorized)

	admin.login("admin", "geheim123")
	resp, body = admin.get("/api/me")
	expectStatus(t, resp, http.StatusOK, body)
}

func TestSessionSurvivesRestart(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	admin := e.newClient()
	first := admin.login("admin", "geheim123")

	// Sitzungsdatei: Rechte 0600 und kein Klartext-Token.
	u, _ := url.Parse(e.ts.URL)
	cookies := admin.http.Jar.Cookies(u)
	if len(cookies) == 0 {
		t.Fatalf("Session-Cookie fehlt")
	}
	sessData, err := os.ReadFile(filepath.Join(e.dataDir, sessionsFileName))
	if err != nil {
		t.Fatalf("sessions.json fehlt: %v", err)
	}
	if strings.Contains(string(sessData), cookies[0].Value) {
		t.Fatalf("sessions.json enthält das Token im Klartext")
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(e.dataDir, sessionsFileName))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("sessions.json hat Rechte %o statt 0600", info.Mode().Perm())
		}
	}

	// Neuer Server mit gleichem Datenordner, wie nach einem Neustart oder Update.
	quiet := log.New(io.Discard, "", 0)
	store, err := config.NewStore(e.cfgPath, config.Defaults(), quiet)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	restarted, err := New(store, Options{Now: e.clock.Now, Logger: quiet, UsersPath: e.usersPath})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts2 := httptest.NewServer(restarted.Handler())
	defer ts2.Close()

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	u2, _ := url.Parse(ts2.URL)
	jar.SetCookies(u2, cookies)
	client := &testClient{t: t, base: ts2.URL, http: &http.Client{Jar: jar}}

	resp, body := client.get("/api/me")
	expectStatus(t, resp, http.StatusOK, body)
	me := parseAuth(t, body)
	if me.Username != "admin" || me.CSRF != first.CSRF {
		t.Fatalf("/api/me nach Neustart = %+v, erwartet CSRF %q", me, first.CSRF)
	}
	client.csrf = me.CSRF

	// Abmelden nach dem Neustart beendet die gespeicherte Sitzung.
	resp, body = client.postJSON("/api/logout", map[string]string{})
	expectStatus(t, resp, http.StatusOK, body)
	resp, body = client.get("/api/me")
	expectError(t, resp, body, http.StatusUnauthorized)

	// Auch nach einem weiteren Neustart bleibt die Sitzung beendet.
	restarted2, err := New(store, Options{Now: e.clock.Now, Logger: quiet, UsersPath: e.usersPath})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts3 := httptest.NewServer(restarted2.Handler())
	defer ts3.Close()
	jar3, _ := cookiejar.New(nil)
	u3, _ := url.Parse(ts3.URL)
	jar3.SetCookies(u3, cookies)
	client3 := &testClient{t: t, base: ts3.URL, http: &http.Client{Jar: jar3}}
	resp, body = client3.get("/api/me")
	expectError(t, resp, body, http.StatusUnauthorized)
}

func TestLoginRateLimit(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	const ip1 = "198.51.100.10:4321"
	const ip2 = "198.51.100.11:4321"

	var rec *httptest.ResponseRecorder
	for i := 0; i < 5; i++ {
		rec = e.directPost(ip1, "/api/login", `{"username":"admin","password":"falsch123"}`, "")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("Versuch %d: Status %d, erwartet 401", i+1, rec.Code)
		}
	}

	rec = e.directPost(ip1, "/api/login", `{"username":"admin","password":"geheim123"}`, "")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("Nach 5 Fehlversuchen: Status %d, erwartet 429", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Errorf("Retry-After fehlt")
	}
	var errBody struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil || errBody.Error == "" {
		t.Errorf("429-Antwort ist kein JSON-Fehler: %s", rec.Body.String())
	}

	// Andere IP ist nicht betroffen.
	rec = e.directPost(ip2, "/api/login", `{"username":"admin","password":"geheim123"}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("Andere IP: Status %d, erwartet 200", rec.Code)
	}
	// Anderer Benutzername von derselben IP ist nicht betroffen.
	rec = e.directPost(ip1, "/api/login", `{"username":"anderer","password":"falsch123"}`, "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("Anderer Benutzername: Status %d, erwartet 401", rec.Code)
	}

	// Nach der Wartezeit ist die Anmeldung wieder möglich.
	e.clock.Advance(31 * time.Second)
	rec = e.directPost(ip1, "/api/login", `{"username":"admin","password":"geheim123"}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("Nach Wartezeit: Status %d, erwartet 200 (%s)", rec.Code, rec.Body.String())
	}
}

func TestPermissionsPrivateFoldersAndLiveConfig(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	admin := e.newClient()
	admin.login("admin", "geheim123")
	e.addUser("berta", "geheim123", "user", []string{"file-cloud"})
	berta := e.newClient()
	berta.login("berta", "geheim123")
	anon := e.newClient()

	// Ohne Anmeldung ist nichts erlaubt.
	for _, p := range []string{
		"/api/files?scope=shared",
		"/api/files?scope=private",
		"/api/files?scope=user:admin",
		"/api/download?scope=shared&path=x.txt",
		"/api/me",
	} {
		resp, body := anon.get(p)
		expectError(t, resp, body, http.StatusUnauthorized)
	}
	resp, body := anon.uploadWithCSRF("shared", "", []testFile{{Name: "anonym.txt", Content: "x"}}, "")
	expectError(t, resp, body, http.StatusUnauthorized)
	resp, body = anon.postJSON("/api/mkdir", map[string]string{"scope": "shared", "path": "", "name": "Anonym"})
	expectError(t, resp, body, http.StatusUnauthorized)

	// Dateien in privaten und gemeinsamen Ordnern anlegen.
	resp, body = berta.upload("private", "", []testFile{{Name: "secret.txt", Content: "nur berta"}})
	expectStatus(t, resp, http.StatusCreated, body)
	resp, body = admin.upload("private", "", []testFile{{Name: "admin.txt", Content: "nur admin"}})
	expectStatus(t, resp, http.StatusCreated, body)
	resp, body = berta.upload("shared", "", []testFile{{Name: "berta.txt", Content: "geteilt von berta"}})
	expectStatus(t, resp, http.StatusCreated, body)
	resp, body = admin.upload("shared", "", []testFile{{Name: "admin.txt", Content: "geteilt von admin"}})
	expectStatus(t, resp, http.StatusCreated, body)

	// Jeder sieht im Bereich private nur den eigenen Ordner.
	if entries := berta.listFiles("private", ""); len(entries) != 1 || entries[0].Name != "secret.txt" {
		t.Fatalf("Bertas privater Ordner = %v", entryNames(entries))
	}
	if entries := admin.listFiles("private", ""); len(entries) != 1 || entries[0].Name != "admin.txt" {
		t.Fatalf("Privater Ordner des Admins = %v", entryNames(entries))
	}
	// Admin darf user:berta ausdrücklich öffnen, Berta nicht user:admin.
	if entries := admin.listFiles("user:berta", ""); len(entries) != 1 || entries[0].Name != "secret.txt" {
		t.Fatalf("Admin sieht user:berta nicht: %v", entryNames(entries))
	}
	resp, body = berta.get("/api/files?scope=user:admin")
	expectError(t, resp, body, http.StatusForbidden)
	resp, body = berta.get("/api/download?scope=user:admin&path=admin.txt")
	expectError(t, resp, body, http.StatusForbidden)
	resp, body = berta.get("/files?scope=user:admin")
	expectStatus(t, resp, http.StatusForbidden, body)
	expectContains(t, body, "Kein Zugriff auf fremde private Ordner.")

	// Gemeinsamer Ordner: beide sehen und laden beide Dateien.
	shared := berta.listFiles("shared", "")
	if names := entryNames(shared); len(names) != 2 || names[0] != "admin.txt" || names[1] != "berta.txt" {
		t.Fatalf("Gemeinsamer Ordner = %v", names)
	}
	resp, body = berta.get("/api/download?scope=shared&path=admin.txt")
	expectStatus(t, resp, http.StatusOK, body)
	if string(body) != "geteilt von admin" {
		t.Fatalf("Download-Inhalt = %q", body)
	}
	disp, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition"))
	if err != nil || disp != "attachment" || params["filename"] != "admin.txt" {
		t.Fatalf("Content-Disposition = %q (%v, %v)", resp.Header.Get("Content-Disposition"), disp, err)
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("X-Content-Type-Options fehlt")
	}

	// Admin öffnet user:berta ausdrücklich, aber die normale Übersicht zeigt nur den eigenen Ordner.
	resp, body = admin.get("/files?scope=user:berta")
	expectStatus(t, resp, http.StatusOK, body)
	expectContains(t, body, "Privater Ordner von berta", `data-scope="user:berta"`)
	resp, body = admin.get("/")
	expectStatus(t, resp, http.StatusOK, body)
	expectContains(t, body, "Meine Dateien", "data-page=\"files\"", `data-scope="shared"`, `data-my-folder="private"`, `data-my-label="admin"`, "Benutzer verwaltest du in OldPC2Cloud unter Benutzerverwaltung.")
	expectNotContains(t, body, "secret.txt", `href="/admin"`)

	// Eigene Verwaltungs-API und Admin-Seite gibt es nicht mehr.
	resp, body = admin.get("/api/admin/users")
	expectError(t, resp, body, http.StatusNotFound)
	resp, body = admin.postJSON("/api/admin/users", map[string]string{"username": "x", "password": "geheim123", "role": "user"})
	expectError(t, resp, body, http.StatusNotFound)
	resp, body = admin.get("/admin")
	expectStatus(t, resp, http.StatusNotFound, body)
	resp, body = berta.get("/admin")
	expectStatus(t, resp, http.StatusNotFound, body)
	resp, body = anon.get("/admin")
	expectStatus(t, resp, http.StatusNotFound, body)

	// public_read_only wird ohne Neustart gelesen.
	e.updateConfig(func(c *config.Config) { c.PublicReadOnly = true })
	resp, body = anon.get("/api/files?scope=shared")
	expectStatus(t, resp, http.StatusOK, body)
	if entries := decodeEntries(t, body); len(entries) != 2 {
		t.Fatalf("Anonymer gemeinsamer Ordner = %v", entryNames(entries))
	}
	resp, body = anon.get("/api/download?scope=shared&path=admin.txt")
	expectStatus(t, resp, http.StatusOK, body)
	if string(body) != "geteilt von admin" {
		t.Fatalf("Anonymer Download = %q", body)
	}
	resp, body = anon.uploadWithCSRF("shared", "", []testFile{{Name: "anonym.txt", Content: "x"}}, "")
	expectError(t, resp, body, http.StatusUnauthorized)
	resp, body = anon.postJSON("/api/mkdir", map[string]string{"scope": "shared", "path": "", "name": "Anonym"})
	expectError(t, resp, body, http.StatusUnauthorized)
	resp, body = anon.get("/api/files?scope=private")
	expectError(t, resp, body, http.StatusUnauthorized)
	resp, body = anon.get("/")
	expectStatus(t, resp, http.StatusOK, body)
	expectContains(t, body, "Gemeinsamen Ordner ohne Anmeldung ansehen")
	resp, body = anon.get("/files?scope=shared")
	expectStatus(t, resp, http.StatusOK, body)
	expectContains(t, body, `data-can-write="false"`, "Nur Lesen")
	resp, body = anon.get("/files?scope=private")
	expectStatus(t, resp, http.StatusForbidden, body)
	// Angemeldete Benutzer dürfen weiterhin in shared schreiben.
	resp, body = berta.upload("shared", "", []testFile{{Name: "trotzdem.txt", Content: "x"}})
	expectStatus(t, resp, http.StatusCreated, body)

	// admin_can_see_private wird ohne Neustart gelesen.
	e.updateConfig(func(c *config.Config) { c.AdminCanSeePrivate = false })
	resp, body = admin.get("/api/files?scope=user:berta")
	expectError(t, resp, body, http.StatusForbidden)
	resp, body = admin.get("/api/download?scope=user:berta&path=secret.txt")
	expectError(t, resp, body, http.StatusForbidden)
	resp, body = admin.get("/files?scope=user:berta")
	expectStatus(t, resp, http.StatusForbidden, body)
	// Der eigene private Ordner bleibt auch über user:<eigener Name> erreichbar.
	if entries := admin.listFiles("user:admin", ""); len(entries) != 1 || entries[0].Name != "admin.txt" {
		t.Fatalf("Eigener Ordner bei admin_can_see_private=false = %v", entryNames(entries))
	}
	// Zurückschalten wirkt sofort.
	e.updateConfig(func(c *config.Config) { c.PublicReadOnly = false; c.AdminCanSeePrivate = true })
	resp, body = anon.get("/api/files?scope=shared")
	expectError(t, resp, body, http.StatusUnauthorized)
	if entries := admin.listFiles("user:berta", ""); len(entries) != 1 || entries[0].Name != "secret.txt" {
		t.Fatalf("Admin sieht user:berta nach dem Zurückschalten nicht: %v", entryNames(entries))
	}
}

func TestSharedUserListAccess(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	e.addUser("berta", "geheim123", "user", []string{"file-cloud"})
	e.addUser("carl", "geheim123", "user", []string{"anderes-modul"})
	e.addUser("dora", "geheim123", "user", []string{"*"})

	// Falsches Passwort und unbekannter Benutzer: gleiche Antwort.
	anon := e.newClient()
	resp, body := anon.postJSON("/api/login", map[string]string{"username": "berta", "password": "falsch123"})
	wrongPassword := expectError(t, resp, body, http.StatusUnauthorized)
	resp, body = anon.postJSON("/api/login", map[string]string{"username": "gibtsnicht", "password": "falsch123"})
	unknownUser := expectError(t, resp, body, http.StatusUnauthorized)
	if wrongPassword != unknownUser {
		t.Fatalf("Fehlermeldungen unterscheiden sich: %q gegen %q", wrongPassword, unknownUser)
	}
	// Falsches Passwort auch bei fehlendem Modulzugriff: 401, kein Hinweis auf den Benutzer.
	resp, body = anon.postJSON("/api/login", map[string]string{"username": "carl", "password": "falsch123"})
	expectError(t, resp, body, http.StatusUnauthorized)

	// Kein Zugriff auf file-cloud: 403 mit eigener Meldung, kein Sitzungs-Cookie.
	resp, body = anon.postJSON("/api/login", map[string]string{"username": "carl", "password": "geheim123"})
	if msg := expectError(t, resp, body, http.StatusForbidden); msg != noAccessMessage {
		t.Fatalf("Meldung ohne Zugriff = %q", msg)
	}
	for _, c := range resp.Cookies() {
		if c.Name == sessionCookieName && c.Value != "" {
			t.Fatalf("Kein Zugriff darf kein Sitzungs-Cookie setzen: %+v", c)
		}
	}

	// Leeres Passwort-Feld in der Liste: Anmeldung wird abgelehnt.
	f := e.readSharedUsers()
	f.Users = append(f.Users, users.User{Username: "leer", Role: users.RoleUser, PasswordHash: "", Modules: []string{"file-cloud"}, CreatedAt: "2026-12-21T12:00:00Z", UpdatedAt: "2026-12-21T12:00:00Z"})
	e.writeSharedUsers(f)
	resp, body = anon.postJSON("/api/login", map[string]string{"username": "leer", "password": ""})
	expectError(t, resp, body, http.StatusUnauthorized)
	resp, body = anon.postJSON("/api/login", map[string]string{"username": "leer", "password": "geheim123"})
	expectError(t, resp, body, http.StatusUnauthorized)
	// Schwacher bcrypt-Hash (Kosten 4) wird abgelehnt.
	weak, err := bcrypt.GenerateFromPassword([]byte("geheim123"), 4)
	if err != nil {
		t.Fatal(err)
	}
	f = e.readSharedUsers()
	f.Users = append(f.Users, users.User{Username: "schwach", Role: users.RoleUser, PasswordHash: string(weak), Modules: []string{"file-cloud"}, CreatedAt: "2026-12-21T12:00:00Z", UpdatedAt: "2026-12-21T12:00:00Z"})
	e.writeSharedUsers(f)
	resp, body = anon.postJSON("/api/login", map[string]string{"username": "schwach", "password": "geheim123"})
	expectError(t, resp, body, http.StatusUnauthorized)

	// Rolle user mit "*" in modules ist in file-cloud Administrator.
	dora := e.newClient()
	login := dora.login("dora", "geheim123")
	if login.Role != "user" {
		t.Fatalf("Dora-Rolle = %q", login.Role)
	}
	berta := e.newClient()
	berta.login("berta", "geheim123")
	resp, body = berta.upload("private", "", []testFile{{Name: "geheim.txt", Content: "nur berta"}})
	expectStatus(t, resp, http.StatusCreated, body)
	if entries := dora.listFiles("user:berta", ""); len(entries) != 1 || entries[0].Name != "geheim.txt" {
		t.Fatalf("Admin über * sieht user:berta nicht: %v", entryNames(entries))
	}
	resp, body = dora.get("/files?scope=user:berta")
	expectStatus(t, resp, http.StatusOK, body)
	expectContains(t, body, "Privater Ordner von berta")

	// Rechte werden bei jeder Anfrage neu gelesen. Modul-Zugriff entzogen:
	e.setModules("berta", []string{"anderes-modul"})
	resp, body = berta.get("/api/me")
	if msg := expectError(t, resp, body, http.StatusForbidden); msg != noAccessMessage {
		t.Fatalf("Meldung nach Entzug = %q", msg)
	}
	// Sitzung wurde verworfen: auch nach Wiederherstellung ist die alte Sitzung ungültig.
	e.setModules("berta", []string{"file-cloud"})
	resp, body = berta.get("/api/me")
	expectError(t, resp, body, http.StatusUnauthorized)

	// Neue Anmeldung ohne Modulzugriff: 403.
	e.setModules("berta", []string{})
	resp, body = berta.postJSON("/api/login", map[string]string{"username": "berta", "password": "geheim123"})
	if msg := expectError(t, resp, body, http.StatusForbidden); msg != noAccessMessage {
		t.Fatalf("Meldung ohne Module = %q", msg)
	}

	e.setModules("berta", []string{"file-cloud"})
	berta.login("berta", "geheim123")
	// Startseite mit entzogenem Zugriff: 403-Anmeldeseite mit Meldung, Sitzung verworfen.
	e.setModules("berta", []string{})
	resp, body = berta.get("/")
	expectStatus(t, resp, http.StatusForbidden, body)
	expectContains(t, body, noAccessMessage, `data-page="login"`)
	resp, body = berta.get("/api/me")
	expectError(t, resp, body, http.StatusUnauthorized)
	e.setModules("berta", []string{"file-cloud"})

	// Gelöschter Benutzer ohne Sitzung: Anmeldung wird abgelehnt.
	ohne := e.newClient()
	e.removeUser("carl")
	resp, body = ohne.postJSON("/api/login", map[string]string{"username": "carl", "password": "geheim123"})
	if msg := expectError(t, resp, body, http.StatusUnauthorized); msg != wrongPassword {
		t.Fatalf("Gelöschter Benutzer: Meldung %q", msg)
	}

	// Gelöschter Benutzer mit Sitzung: 403, Sitzung verworfen, privater Ordner bleibt.
	berta.login("berta", "geheim123")
	e.removeUser("berta")
	resp, body = berta.get("/api/files?scope=private")
	if msg := expectError(t, resp, body, http.StatusForbidden); msg != noAccessMessage {
		t.Fatalf("Meldung nach Löschen = %q", msg)
	}
	resp, body = berta.get("/api/me")
	expectError(t, resp, body, http.StatusUnauthorized)
	bertaFolder := filepath.Join(e.dataDir, "cloud", "private", "berta")
	if _, err := os.Stat(filepath.Join(bertaFolder, "geheim.txt")); err != nil {
		t.Fatalf("Privater Ordner von berta wurde nicht aufbewahrt: %v", err)
	}
}

func TestSharedUserListFileErrors(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	admin := e.newClient()
	admin.login("admin", "geheim123")
	valid := e.readSharedUsers()
	validData, err := json.MarshalIndent(valid, "", "  ")
	if err != nil {
		t.Fatal(err)
	}

	// Alte users.json im Datenordner wird ignoriert.
	legacy := filepath.Join(e.dataDir, "users.json")
	legacyList := users.File{Version: 1, AdminUsername: "legacy", Users: []users.User{testSharedUser(t, "legacy", "geheim123", users.RoleAdmin, []string{"*"})}}
	legacyData, err := json.MarshalIndent(legacyList, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, legacyData, 0o600); err != nil {
		t.Fatal(err)
	}
	anon := e.newClient()
	resp, body := anon.postJSON("/api/login", map[string]string{"username": "legacy", "password": "geheim123"})
	expectError(t, resp, body, http.StatusUnauthorized)

	checkBroken := func(name string) {
		t.Helper()
		resp, body := admin.get("/api/me")
		if msg := expectError(t, resp, body, http.StatusInternalServerError); msg != usersUnavailableMessage {
			t.Fatalf("%s: Meldung bestehende Sitzung = %q", name, msg)
		}
		client := e.newClient()
		resp, body = client.postJSON("/api/login", map[string]string{"username": "admin", "password": "geheim123"})
		if msg := expectError(t, resp, body, http.StatusInternalServerError); msg != usersUnavailableMessage {
			t.Fatalf("%s: Meldung Anmeldung = %q", name, msg)
		}
		resp, body = client.get("/")
		expectStatus(t, resp, http.StatusInternalServerError, body)
		expectContains(t, body, usersUnavailableMessage)
	}

	// Datei fehlt.
	if err := os.Remove(e.usersPath); err != nil {
		t.Fatal(err)
	}
	checkBroken("fehlende Datei")
	// Datei ungültig.
	if err := os.WriteFile(e.usersPath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	checkBroken("ungültiges JSON")
	// Falsche Schema-Version.
	bad := valid
	bad.Version = 2
	data, err := json.MarshalIndent(bad, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.usersPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	checkBroken("falsche Version")
	// Unbekanntes Feld.
	unknown := strings.Replace(string(validData), "\"version\": 1,", "\"version\": 1,\n  \"extra\": true,", 1)
	if unknown == string(validData) {
		t.Fatalf("Testliste hat das erwartete Format nicht")
	}
	if err := os.WriteFile(e.usersPath, []byte(unknown), 0o600); err != nil {
		t.Fatal(err)
	}
	checkBroken("unbekanntes Feld")
	// Ungültige Rolle.
	bad = valid
	bad.Users = append([]users.User(nil), valid.Users...)
	bad.Users[0].Role = "chef"
	data, err = json.MarshalIndent(bad, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.usersPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	checkBroken("ungültige Rolle")

	// Nach Wiederherstellung funktionieren Anmeldung und bestehende Sitzung wieder.
	if err := os.WriteFile(e.usersPath, validData, 0o600); err != nil {
		t.Fatal(err)
	}
	resp, body = admin.get("/api/me")
	expectStatus(t, resp, http.StatusOK, body)
	fresh := e.newClient()
	fresh.login("admin", "geheim123")
}

func TestFilesAPI(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	admin := e.newClient()
	admin.login("admin", "geheim123")

	// Mehrere Dateien in einem Upload.
	resp, body := admin.upload("shared", "", []testFile{
		{Name: "b.txt", Content: "B"},
		{Name: "a.txt", Content: "A"},
	})
	expectStatus(t, resp, http.StatusCreated, body)
	expectContains(t, body, `"count":2`, `"name":"a.txt"`, `"name":"b.txt"`)

	entries := admin.listFiles("shared", "")
	if names := entryNames(entries); len(names) != 2 || names[0] != "a.txt" || names[1] != "b.txt" {
		t.Fatalf("Liste nach Upload = %v", names)
	}
	if entries[0].IsDir || entries[0].Size != 1 || entries[0].Modified.IsZero() {
		t.Fatalf("Eintrag a.txt = %+v", entries[0])
	}

	// Ordner anlegen und Datei darin speichern.
	resp, body = admin.postJSON("/api/mkdir", map[string]string{"scope": "shared", "path": "", "name": "Ordner"})
	expectStatus(t, resp, http.StatusCreated, body)
	resp, body = admin.postJSON("/api/mkdir", map[string]string{"scope": "shared", "path": "", "name": "Ordner"})
	expectError(t, resp, body, http.StatusConflict)
	resp, body = admin.postJSON("/api/mkdir", map[string]string{"scope": "shared", "path": "", "name": "../ausbruch"})
	expectError(t, resp, body, http.StatusBadRequest)
	resp, body = admin.upload("shared", "Ordner", []testFile{{Name: "innen.txt", Content: "innen"}})
	expectStatus(t, resp, http.StatusCreated, body)

	entries = admin.listFiles("shared", "")
	if names := entryNames(entries); len(names) != 3 || names[0] != "Ordner" || !entries[0].IsDir || entries[0].Size != 0 {
		t.Fatalf("Liste mit Ordner = %+v", entries)
	}
	if inner := admin.listFiles("shared", "Ordner"); len(inner) != 1 || inner[0].Name != "innen.txt" {
		t.Fatalf("Unterordner = %v", entryNames(inner))
	}

	// Download: Inhalt und Sicherheits-Header.
	resp, body = admin.get("/api/download?scope=shared&path=a.txt")
	expectStatus(t, resp, http.StatusOK, body)
	if string(body) != "A" {
		t.Fatalf("Download a.txt = %q", body)
	}
	disp, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition"))
	if err != nil || disp != "attachment" || params["filename"] != "a.txt" {
		t.Fatalf("Content-Disposition = %q", resp.Header.Get("Content-Disposition"))
	}
	if resp.Header.Get("Content-Type") != "application/octet-stream" || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("Download-Header falsch: %v", resp.Header)
	}

	// HTML wird nur als Anhang ausgeliefert.
	htmlContent := "<html><script>alert(1)</script></html>"
	resp, body = admin.upload("shared", "", []testFile{{Name: "seite.html", Content: htmlContent}})
	expectStatus(t, resp, http.StatusCreated, body)
	resp, body = admin.get("/api/download?scope=shared&path=seite.html")
	expectStatus(t, resp, http.StatusOK, body)
	if string(body) != htmlContent {
		t.Fatalf("HTML-Download verändert")
	}
	disp, _, err = mime.ParseMediaType(resp.Header.Get("Content-Disposition"))
	if err != nil || disp != "attachment" {
		t.Fatalf("HTML-Download ohne attachment: %q", resp.Header.Get("Content-Disposition"))
	}
	if resp.Header.Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("HTML-Download Content-Type = %q", resp.Header.Get("Content-Type"))
	}

	// Erneutes Hochladen ersetzt die Datei.
	resp, body = admin.upload("shared", "", []testFile{{Name: "b.txt", Content: "B2"}})
	expectStatus(t, resp, http.StatusCreated, body)
	resp, body = admin.get("/api/download?scope=shared&path=b.txt")
	expectStatus(t, resp, http.StatusOK, body)
	if string(body) != "B2" {
		t.Fatalf("Ersetzte Datei = %q", body)
	}

	// Umbenennen.
	resp, body = admin.postJSON("/api/rename", map[string]string{"scope": "shared", "path": "a.txt", "new_name": "c.txt"})
	expectStatus(t, resp, http.StatusOK, body)
	entries = admin.listFiles("shared", "")
	if hasEntry(entries, "a.txt") || !hasEntry(entries, "c.txt") {
		t.Fatalf("Nach Umbenennen = %v", entryNames(entries))
	}
	resp, body = admin.postJSON("/api/rename", map[string]string{"scope": "shared", "path": "c.txt", "new_name": "b.txt"})
	expectError(t, resp, body, http.StatusConflict)
	resp, body = admin.postJSON("/api/rename", map[string]string{"scope": "shared", "path": "fehlt.txt", "new_name": "x.txt"})
	expectError(t, resp, body, http.StatusNotFound)
	resp, body = admin.postJSON("/api/rename", map[string]string{"scope": "shared", "path": "c.txt", "new_name": "../x.txt"})
	expectError(t, resp, body, http.StatusBadRequest)

	// Löschen mit Rückfrage ist Aufgabe der Oberfläche; die API löscht direkt.
	resp, body = admin.postJSON("/api/delete", map[string]string{"scope": "shared", "path": "c.txt"})
	expectStatus(t, resp, http.StatusOK, body)
	resp, body = admin.get("/api/download?scope=shared&path=c.txt")
	expectError(t, resp, body, http.StatusNotFound)
	resp, body = admin.postJSON("/api/delete", map[string]string{"scope": "shared", "path": "c.txt"})
	expectError(t, resp, body, http.StatusNotFound)
	resp, body = admin.postJSON("/api/delete", map[string]string{"scope": "shared", "path": "Ordner"})
	expectStatus(t, resp, http.StatusOK, body)
	resp, body = admin.get("/api/download?scope=shared&path=Ordner/innen.txt")
	expectError(t, resp, body, http.StatusNotFound)

	// Pfadausbrüche und ungültige Pfade über die API.
	for _, p := range []string{
		"/api/files?scope=shared&path=..",
		"/api/files?scope=shared&path=../..",
		"/api/download?scope=shared&path=../users.json",
		"/api/download?scope=shared&path=",
		"/api/download?scope=shared&path=Ordner/../../users.json",
	} {
		resp, body = admin.get(p)
		expectError(t, resp, body, http.StatusBadRequest)
	}
	resp, body = admin.get("/api/files?scope=shared&path=b.txt")
	expectError(t, resp, body, http.StatusBadRequest)
	resp, body = admin.postJSON("/api/mkdir", map[string]string{"scope": "shared", "path": "b.txt", "name": "kind"})
	expectError(t, resp, body, http.StatusBadRequest)
	resp, body = admin.upload("shared", "..", []testFile{{Name: "x.txt", Content: "x"}})
	expectError(t, resp, body, http.StatusBadRequest)
	resp, body = admin.postJSON("/api/mkdir", map[string]string{"scope": "shared", "path": "..", "name": "x"})
	expectError(t, resp, body, http.StatusBadRequest)
	resp, body = admin.postJSON("/api/mkdir", map[string]string{"scope": "shared", "path": "", "name": ".versteckt"})
	expectError(t, resp, body, http.StatusBadRequest)
	resp, body = admin.postJSON("/api/rename", map[string]string{"scope": "shared", "path": "../b.txt", "new_name": "x.txt"})
	expectError(t, resp, body, http.StatusBadRequest)
	resp, body = admin.postJSON("/api/delete", map[string]string{"scope": "shared", "path": ""})
	expectError(t, resp, body, http.StatusBadRequest)
	resp, body = admin.postJSON("/api/delete", map[string]string{"scope": "shared", "path": ".."})
	expectError(t, resp, body, http.StatusBadRequest)
	resp, body = admin.postJSON("/api/mkdir", map[string]string{"scope": "unbekannt", "path": "", "name": "x"})
	expectError(t, resp, body, http.StatusBadRequest)

	// CSRF-Token ist für alle schreibenden Aufrufe nötig.
	resp, body = admin.request(http.MethodPost, "/api/mkdir", strings.NewReader(`{"scope":"shared","path":"","name":"ohne"}`), "application/json", "")
	expectError(t, resp, body, http.StatusForbidden)
	resp, body = admin.request(http.MethodPost, "/api/delete", strings.NewReader(`{"scope":"shared","path":"b.txt"}`), "application/json", "falsch")
	expectError(t, resp, body, http.StatusForbidden)
	resp, body = admin.uploadWithCSRF("shared", "", []testFile{{Name: "ohne.txt", Content: "x"}}, "")
	expectError(t, resp, body, http.StatusForbidden)
	if !hasEntry(admin.listFiles("shared", ""), "b.txt") {
		t.Fatalf("Datei wurde trotz fehlendem CSRF-Token gelöscht")
	}

	// Größenbegrenzung pro Datei (max_upload_mb = 1).
	big := strings.Repeat("x", 1<<20+1)
	resp, body = admin.upload("shared", "", []testFile{{Name: "zu-gross.bin", Content: big}})
	expectError(t, resp, body, http.StatusRequestEntityTooLarge)
	if hasEntry(admin.listFiles("shared", ""), "zu-gross.bin") {
		t.Fatalf("Zu große Datei wurde gespeichert")
	}
	exact := strings.Repeat("y", 1<<20)
	resp, body = admin.upload("shared", "", []testFile{{Name: "genau.bin", Content: exact}})
	expectStatus(t, resp, http.StatusCreated, body)
	if entries := admin.listFiles("shared", ""); !hasEntry(entries, "genau.bin") {
		t.Fatalf("Datei mit genau 1 MiB fehlt")
	}

	// Kein Dateiname im Upload.
	emptyBody, ct := multipartBody(t, nil)
	resp, body = admin.request(http.MethodPost, "/api/upload?scope=shared&path=", emptyBody, ct, admin.csrf)
	expectError(t, resp, body, http.StatusBadRequest)

	// Pfadanteile im Dateinamen werden auf den reinen Namen reduziert.
	bodyBuf, ct := multipartBody(t, []testFile{{Name: `C:\fakepath\ok.txt`, Content: "ok"}})
	resp, body = admin.request(http.MethodPost, "/api/upload?scope=shared&path=", bodyBuf, ct, admin.csrf)
	expectStatus(t, resp, http.StatusCreated, body)
	expectContains(t, body, `"name":"ok.txt"`)
}

func TestUploadRateLimit(t *testing.T) {
	e := newTestEnv(t, nil, func(o *Options) {
		o.UploadRatePerMinute = 1
		o.UploadBurst = 1
	})
	admin := e.newClient()
	admin.login("admin", "geheim123")

	resp, body := admin.upload("shared", "", []testFile{{Name: "eins.txt", Content: "1"}})
	expectStatus(t, resp, http.StatusCreated, body)
	resp, body = admin.upload("shared", "", []testFile{{Name: "zwei.txt", Content: "2"}})
	expectError(t, resp, body, http.StatusTooManyRequests)
	if resp.Header.Get("Retry-After") == "" {
		t.Errorf("Retry-After fehlt beim Upload-Limit")
	}
	if hasEntry(admin.listFiles("shared", ""), "zwei.txt") {
		t.Fatalf("Durch Limit abgelehnter Upload wurde gespeichert")
	}

	e.clock.Advance(61 * time.Second)
	resp, body = admin.upload("shared", "", []testFile{{Name: "drei.txt", Content: "3"}})
	expectStatus(t, resp, http.StatusCreated, body)
}

func TestPagesAndStatic(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	anon := e.newClient()

	resp, body := anon.get("/static/app.js")
	expectStatus(t, resp, http.StatusOK, body)
	if len(body) == 0 {
		t.Errorf("app.js ist leer")
	}
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "default-src 'self'") {
		t.Errorf("CSP fehlt auf statischer Datei: %q", resp.Header.Get("Content-Security-Policy"))
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("nosniff fehlt auf statischer Datei")
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control auf statischer Datei = %q, want no-store", resp.Header.Get("Cache-Control"))
	}
	resp, body = anon.get("/static/app.css")
	expectStatus(t, resp, http.StatusOK, body)

	admin := e.newClient()
	admin.login("admin", "geheim123")

	resp, body = anon.get("/gibt-es-nicht")
	expectStatus(t, resp, http.StatusNotFound, body)
	expectContains(t, body, "Diese Seite gibt es nicht.", "Zur Startseite")
	expectNotContains(t, body, "http://", "https://")

	resp, body = anon.get("/")
	expectStatus(t, resp, http.StatusOK, body)
	expectContains(t, body, "Anmelden", `data-page="login"`)
	expectNotContains(t, body, "Gemeinsam</h2>", "http://", "https://")

	resp, body = anon.get("/files?scope=private")
	expectStatus(t, resp, http.StatusForbidden, body)
	expectContains(t, body, "Bitte melde dich an.")

	resp, body = admin.get("/?x=1")
	expectStatus(t, resp, http.StatusOK, body)
	expectContains(t, body, "Meine Dateien", "data-page=\"files\"", `data-scope="shared"`, `data-my-folder="private"`, `data-my-label="admin"`, "Benutzer verwaltest du in OldPC2Cloud unter Benutzerverwaltung.")
	expectNotContains(t, body, `href="/admin"`)
	resp, body = admin.get("/files?scope=private")
	expectStatus(t, resp, http.StatusOK, body)
	expectContains(t, body, "Mein Ordner", `data-page="files"`, `data-scope="private"`, `data-can-write="true"`)
	expectNotContains(t, body, "Geteilt mit allen", "data-my-folder")
	resp, body = admin.get("/api/mkdir")
	expectError(t, resp, body, http.StatusMethodNotAllowed)
	if resp.Header.Get("Allow") != http.MethodPost {
		t.Errorf("Allow-Header = %q", resp.Header.Get("Allow"))
	}
}
