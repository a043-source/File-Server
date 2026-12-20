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
	t       *testing.T
	srv     *Server
	ts      *httptest.Server
	cfgPath string
	dataDir string
	clock   *fakeClock
	cfg     config.Config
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
	quiet := log.New(io.Discard, "", 0)
	store, err := config.NewStore(cfgPath, config.Defaults(), quiet)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	clock := newFakeClock()
	opts := Options{Now: clock.Now, Logger: quiet}
	if options != nil {
		options(&opts)
	}
	srv, err := New(store, opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &testEnv{t: t, srv: srv, ts: ts, cfgPath: cfgPath, dataDir: cfg.DataDir, clock: clock, cfg: cfg}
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

func (c *testClient) setup(username, password string) authResult {
	c.t.Helper()
	resp, body := c.postJSON("/api/setup", map[string]string{"username": username, "password": password})
	expectStatus(c.t, resp, http.StatusCreated, body)
	res := parseAuth(c.t, body)
	if res.Username != username || res.Role != "admin" || res.CSRF == "" {
		c.t.Fatalf("Setup-Antwort unerwartet: %+v", res)
	}
	c.csrf = res.CSRF
	c.username = username
	return res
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

func (c *testClient) createUser(username, password, role string) {
	c.t.Helper()
	resp, body := c.postJSON("/api/admin/users", map[string]string{"username": username, "password": password, "role": role})
	expectStatus(c.t, resp, http.StatusCreated, body)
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

func findUser(users []adminUserView, name string) *adminUserView {
	for i := range users {
		if users[i].Username == name {
			return &users[i]
		}
	}
	return nil
}

func findKept(folders []keptFolderView, name string) *keptFolderView {
	for i := range folders {
		if folders[i].Username == name {
			return &folders[i]
		}
	}
	return nil
}

func (c *testClient) adminUsers() adminUsersResponse {
	c.t.Helper()
	resp, body := c.get("/api/admin/users")
	expectStatus(c.t, resp, http.StatusOK, body)
	if strings.Contains(string(body), "password_hash") {
		c.t.Fatalf("Admin-Antwort enthält password_hash")
	}
	var out adminUsersResponse
	if err := json.Unmarshal(body, &out); err != nil {
		c.t.Fatalf("Admin-Antwort ist kein JSON: %v (%s)", err, truncateText(string(body), 300))
	}
	return out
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

func TestSetupLoginLogout(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	anon := e.newClient()

	resp, body := anon.get("/api/me")
	expectError(t, resp, body, http.StatusUnauthorized)
	resp, body = anon.get("/api/files?scope=shared")
	expectError(t, resp, body, http.StatusUnauthorized)

	resp, body = anon.get("/")
	expectStatus(t, resp, http.StatusOK, body)
	expectContains(t, body, "Ersten Administrator anlegen", `data-page="setup"`, "/static/app.css", "/static/app.js")
	expectNotContains(t, body, "http://", "https://")

	admin := e.newClient()
	first := admin.setup("admin", "geheim123")
	if first.Username != "admin" || first.Role != "admin" {
		t.Fatalf("Erster Benutzer ist nicht Admin: %+v", first)
	}
	resp, body = admin.get("/api/me")
	expectStatus(t, resp, http.StatusOK, body)
	me := parseAuth(t, body)
	if me.Username != "admin" || me.Role != "admin" || me.CSRF != admin.csrf {
		t.Fatalf("/api/me = %+v", me)
	}

	// Ein zweites Setup ist nicht erlaubt.
	resp, body = anon.postJSON("/api/setup", map[string]string{"username": "zweiter", "password": "geheim123"})
	expectError(t, resp, body, http.StatusConflict)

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
	resp, err := client.Post(tlsSrv.URL+"/api/setup", "application/json", strings.NewReader(`{"username":"admin","password":"geheim123"}`))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	expectStatus(t, resp, http.StatusCreated, body)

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
	req, err := http.NewRequest(http.MethodPost, e.ts.URL+"/api/setup", strings.NewReader(`{"username":"admin","password":"geheim123"}`))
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
	expectStatus(t, resp, http.StatusCreated, body)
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
	admin.setup("admin", "geheim123")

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
	first := admin.setup("admin", "geheim123")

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
	restarted, err := New(store, Options{Now: e.clock.Now, Logger: quiet})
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
	restarted2, err := New(store, Options{Now: e.clock.Now, Logger: quiet})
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

	rec := e.directPost(ip1, "/api/setup", `{"username":"admin","password":"geheim123"}`, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("Setup: Status %d, Antwort %s", rec.Code, rec.Body.String())
	}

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
	admin.setup("admin", "geheim123")
	admin.createUser("berta", "geheim123", "user")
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
	expectContains(t, body, "Meine Dateien", "data-page=\"files\"", `data-scope="shared"`, `data-my-folder="private"`, `data-my-label="admin"`, "Verwaltung")
	expectNotContains(t, body, "secret.txt")

	// Admin-API: nur für Admins, keine Passwort-Hashes, Größen sichtbar.
	resp, body = admin.get("/api/admin/users")
	expectStatus(t, resp, http.StatusOK, body)
	expectNotContains(t, body, "password_hash", "geheim123")
	var overview adminUsersResponse
	if err := json.Unmarshal(body, &overview); err != nil {
		t.Fatalf("Admin-API: %v", err)
	}
	bv := findUser(overview.Users, "berta")
	if bv == nil || bv.PrivateSize == nil || *bv.PrivateSize != int64(len("nur berta")) || !bv.PrivateExists {
		t.Fatalf("Berta in Admin-API = %+v", bv)
	}
	if av := findUser(overview.Users, "admin"); av == nil || av.PrivateSize == nil || *av.PrivateSize != int64(len("nur admin")) {
		t.Fatalf("Admin in Admin-API = %+v", av)
	}
	if len(overview.KeptFolders) != 0 {
		t.Fatalf("KeptFolders sollte leer sein: %+v", overview.KeptFolders)
	}
	resp, body = berta.get("/api/admin/users")
	expectError(t, resp, body, http.StatusForbidden)
	resp, body = anon.get("/api/admin/users")
	expectError(t, resp, body, http.StatusUnauthorized)

	// Admins Seite.
	resp, body = admin.get("/admin")
	expectStatus(t, resp, http.StatusOK, body)
	expectContains(t, body, "Modul-Einstellungen", "Benutzer anlegen", "Passwort setzen", "privaten Ordner mitlöschen", "Aufbewahrte Ordner")
	resp, body = berta.get("/admin")
	expectStatus(t, resp, http.StatusForbidden, body)
	expectContains(t, body, "nur für Administratoren")
	resp, body = anon.get("/admin")
	expectStatus(t, resp, http.StatusForbidden, body)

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
	overview = admin.adminUsers()
	bv = findUser(overview.Users, "berta")
	if bv == nil || bv.PrivateSize != nil || bv.PrivateExists {
		t.Fatalf("Berta sollte ausgeblendet sein: %+v", bv)
	}
	if av := findUser(overview.Users, "admin"); av == nil || av.PrivateSize == nil {
		t.Fatalf("Eigene Größe sollte sichtbar bleiben: %+v", av)
	}
	if len(overview.KeptFolders) != 0 {
		t.Fatalf("Aufbewahrte Ordner sollten ausgeblendet sein")
	}

	// Zurückschalten wirkt sofort.
	e.updateConfig(func(c *config.Config) { c.PublicReadOnly = false; c.AdminCanSeePrivate = true })
	resp, body = anon.get("/api/files?scope=shared")
	expectError(t, resp, body, http.StatusUnauthorized)
	if entries := admin.listFiles("user:berta", ""); len(entries) != 1 || entries[0].Name != "secret.txt" {
		t.Fatalf("Admin sieht user:berta nach dem Zurückschalten nicht: %v", entryNames(entries))
	}
}

type storedUserFile struct {
	Users []struct {
		Username     string `json:"username"`
		PasswordHash string `json:"password_hash"`
		Role         string `json:"role"`
	} `json:"users"`
}

func TestAdminUserManagement(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	admin := e.newClient()
	admin.setup("admin", "geheim123")
	carl := e.newClient()
	anon := e.newClient()

	resp, body := admin.postJSON("/api/admin/users", map[string]string{"username": "Carl", "password": "geheim123", "role": "user"})
	expectError(t, resp, body, http.StatusBadRequest)
	resp, body = admin.postJSON("/api/admin/users", map[string]string{"username": "carl", "password": "kurz", "role": "user"})
	expectError(t, resp, body, http.StatusBadRequest)
	resp, body = admin.postJSON("/api/admin/users", map[string]string{"username": "carl", "password": "geheim123", "role": "chef"})
	expectError(t, resp, body, http.StatusBadRequest)
	resp, body = admin.postJSON("/api/admin/users", map[string]string{"username": "carl", "password": "geheim123", "role": "user"})
	expectStatus(t, resp, http.StatusCreated, body)
	expectNotContains(t, body, "geheim123", "password_hash")
	expectContains(t, body, `"username":"carl"`, `"role":"user"`)
	resp, body = admin.postJSON("/api/admin/users", map[string]string{"username": "carl", "password": "geheim123", "role": "user"})
	expectError(t, resp, body, http.StatusConflict)

	// users.json: 0600, kein Klartext, bcrypt-Hash.
	usersPath := filepath.Join(e.dataDir, "users.json")
	info, err := os.Stat(usersPath)
	if err != nil {
		t.Fatalf("users.json fehlt: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("Dateimodus von users.json = %o, erwartet 600", info.Mode().Perm())
	}
	raw, err := os.ReadFile(usersPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "geheim123") {
		t.Fatalf("users.json enthält ein Klartext-Passwort")
	}
	var stored storedUserFile
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatalf("users.json ungültig: %v", err)
	}
	if len(stored.Users) != 2 {
		t.Fatalf("users.json enthält %d Benutzer, erwartet 2", len(stored.Users))
	}
	for _, u := range stored.Users {
		if !strings.HasPrefix(u.PasswordHash, "$2") {
			t.Errorf("Hash von %s ist kein bcrypt-Hash", u.Username)
		}
	}

	// Übersicht: Benutzer sieht keinen Verwaltungslink, Admin schon.
	carl.login("carl", "geheim123")
	resp, body = carl.get("/")
	expectStatus(t, resp, http.StatusOK, body)
	expectContains(t, body, "Meine Dateien", `data-my-folder="private"`, `data-my-label="carl"`)
	expectNotContains(t, body, `href="/admin"`, "Verwaltung")
	resp, body = admin.get("/")
	expectStatus(t, resp, http.StatusOK, body)
	expectContains(t, body, "Meine Dateien", `data-my-folder="private"`, `href="/admin"`, "Verwaltung")

	resp, body = carl.upload("private", "", []testFile{{Name: "geheim.txt", Content: "carls datei"}})
	expectStatus(t, resp, http.StatusCreated, body)

	// Nicht-Admins dürfen die Verwaltungs-API nicht benutzen.
	resp, body = carl.get("/api/admin/users")
	expectError(t, resp, body, http.StatusForbidden)
	resp, body = carl.postJSON("/api/admin/users", map[string]string{"username": "x1", "password": "geheim123", "role": "user"})
	expectError(t, resp, body, http.StatusForbidden)
	resp, body = carl.postJSON("/api/admin/users/password", map[string]string{"username": "admin", "password": "uebernommen1"})
	expectError(t, resp, body, http.StatusForbidden)
	resp, body = carl.postJSON("/api/admin/users/delete", map[string]any{"username": "admin"})
	expectError(t, resp, body, http.StatusForbidden)
	resp, body = anon.postJSON("/api/admin/users", map[string]string{"username": "x1", "password": "geheim123", "role": "user"})
	expectError(t, resp, body, http.StatusUnauthorized)

	// Passwort setzen: Regeln, unbekannter Benutzer, Erfolg und Sitzungswiderruf.
	resp, body = admin.postJSON("/api/admin/users/password", map[string]string{"username": "carl", "password": "kurz"})
	expectError(t, resp, body, http.StatusBadRequest)
	resp, body = admin.postJSON("/api/admin/users/password", map[string]string{"username": "niemand", "password": "neuespass1"})
	expectError(t, resp, body, http.StatusNotFound)
	resp, body = admin.postJSON("/api/admin/users/password", map[string]string{"username": "carl", "password": "neuespass1"})
	expectStatus(t, resp, http.StatusOK, body)
	resp, body = carl.get("/api/me")
	expectError(t, resp, body, http.StatusUnauthorized)
	resp, body = carl.postJSON("/api/login", map[string]string{"username": "carl", "password": "geheim123"})
	expectError(t, resp, body, http.StatusUnauthorized)
	carl.login("carl", "neuespass1")
	resp, body = carl.upload("private", "", []testFile{{Name: "bleibt.txt", Content: "noch da"}})
	expectStatus(t, resp, http.StatusCreated, body)

	// Löschen und privaten Ordner aufbewahren.
	raw, _ = os.ReadFile(usersPath)
	expectNotContains(t, raw, "neuespass1")
	resp, body = admin.postJSON("/api/admin/users/delete", map[string]any{"username": "carl", "delete_folder": false})
	expectStatus(t, resp, http.StatusOK, body)
	expectContains(t, body, `"folder_deleted":false`)
	resp, body = carl.get("/api/me")
	expectError(t, resp, body, http.StatusUnauthorized)
	resp, body = carl.postJSON("/api/login", map[string]string{"username": "carl", "password": "neuespass1"})
	expectError(t, resp, body, http.StatusUnauthorized)

	carlFolder := filepath.Join(e.dataDir, "cloud", "private", "carl")
	if _, err := os.Stat(filepath.Join(carlFolder, "bleibt.txt")); err != nil {
		t.Fatalf("Privater Ordner von carl wurde nicht aufbewahrt: %v", err)
	}
	overview := admin.adminUsers()
	if len(overview.Users) != 1 || overview.Users[0].Username != "admin" {
		t.Fatalf("Benutzer nach dem Löschen = %+v", overview.Users)
	}
	kept := findKept(overview.KeptFolders, "carl")
	if kept == nil || kept.Size != int64(len("carls datei")+len("noch da")) {
		t.Fatalf("Aufbewahrter Ordner = %+v", kept)
	}
	// Admin kann den aufbewahrten Ordner ausdrücklich öffnen.
	if entries := admin.listFiles("user:carl", ""); len(entries) != 2 || !hasEntry(entries, "bleibt.txt") || !hasEntry(entries, "geheim.txt") {
		t.Fatalf("Aufbewahrter Ordner = %v", entryNames(entries))
	}
	resp, body = admin.postJSON("/api/admin/kept-folders/delete", map[string]string{"username": "carl"})
	expectStatus(t, resp, http.StatusOK, body)
	if _, err := os.Stat(carlFolder); !os.IsNotExist(err) {
		t.Fatalf("Aufbewahrter Ordner wurde nicht gelöscht: %v", err)
	}
	if overview = admin.adminUsers(); findKept(overview.KeptFolders, "carl") != nil {
		t.Fatalf("Gelöschter aufbewahrter Ordner ist noch in der Liste")
	}

	// Löschen mit "Ordner mitlöschen".
	admin.createUser("dora", "geheim123", "user")
	dora := e.newClient()
	dora.login("dora", "geheim123")
	resp, body = dora.upload("private", "", []testFile{{Name: "weg.txt", Content: "weg"}})
	expectStatus(t, resp, http.StatusCreated, body)
	resp, body = admin.postJSON("/api/admin/users/delete", map[string]any{"username": "dora", "delete_folder": true})
	expectStatus(t, resp, http.StatusOK, body)
	expectContains(t, body, `"folder_deleted":true`)
	if _, err := os.Stat(filepath.Join(e.dataDir, "cloud", "private", "dora")); !os.IsNotExist(err) {
		t.Fatalf("Privater Ordner von dora wurde nicht mitgelöscht: %v", err)
	}
	resp, body = dora.get("/api/me")
	expectError(t, resp, body, http.StatusUnauthorized)

	// Letzter Admin darf sich nicht selbst löschen.
	resp, body = admin.postJSON("/api/admin/users/delete", map[string]any{"username": "admin"})
	errMsg := expectError(t, resp, body, http.StatusConflict)
	if !strings.Contains(errMsg, "letzte Administrator") {
		t.Fatalf("Meldung beim letzten Admin = %q", errMsg)
	}
	resp, body = admin.get("/api/me")
	expectStatus(t, resp, http.StatusOK, body)

	// Mit einem zweiten Admin darf sich der erste Admin selbst löschen.
	admin.createUser("ida", "geheim123", "admin")
	ida := e.newClient()
	ida.login("ida", "geheim123")
	resp, body = ida.get("/api/admin/users")
	expectStatus(t, resp, http.StatusOK, body)
	resp, body = admin.postJSON("/api/admin/users/delete", map[string]any{"username": "admin", "delete_folder": true})
	expectStatus(t, resp, http.StatusOK, body)
	resp, body = admin.get("/api/me")
	expectError(t, resp, body, http.StatusUnauthorized)
	resp, body = admin.postJSON("/api/login", map[string]string{"username": "admin", "password": "geheim123"})
	expectError(t, resp, body, http.StatusUnauthorized)

	final := ida.adminUsers()
	if findUser(final.Users, "admin") != nil || findUser(final.Users, "ida") == nil {
		t.Fatalf("Benutzer nach Admin-Löschung = %+v", final.Users)
	}
	if findKept(final.KeptFolders, "admin") != nil {
		t.Fatalf("Admin-Ordner hätte mitgelöscht werden müssen")
	}
}

func TestFilesAPI(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	admin := e.newClient()
	admin.setup("admin", "geheim123")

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
	admin.setup("admin", "geheim123")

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
	admin.setup("admin", "geheim123")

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
	expectContains(t, body, "Meine Dateien", "Verwaltung", `data-page="files"`, `data-scope="shared"`, `data-my-folder="private"`, `data-my-label="admin"`)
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
