package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/OpsKiln/promdraft/internal/auth"
	"github.com/OpsKiln/promdraft/internal/promcfg"
	"github.com/OpsKiln/promdraft/internal/settings"
	"github.com/OpsKiln/promdraft/internal/store"
)

const (
	mainYAML = `# Keep this comment
global:
  scrape_interval: 15s
rule_files:
  - rules/*.yml
scrape_configs:
  - job_name: node # inline
    basic_auth:
      username: scraper
      password: hunter2-very-secret
    static_configs:
      - targets: ['localhost:9100']
        labels:
          env: prod
  - job_name: probe
    static_configs:
      - targets: ["http://bob:url-password@localhost:81/x"]
    relabel_configs:
      - source_labels: [__address__]
        target_label: __param_target
      - target_label: __address__
        replacement: localhost:9115
`
	rulesYAML = `groups:
  - name: hosts
    rules:
      - alert: Down
        expr: up == 0
        for: 5m
        labels:
          severity: critical
`
	password = "correct horse battery"
)

type env struct {
	t       *testing.T
	dir     string
	app     *Server
	url     string
	store   *store.Store
	reloads int
	refuse  string
	answer  http.HandlerFunc // Stands in for the query API.
}

type client struct {
	*env
	http *http.Client
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, dir: t.TempDir()}
	e.write("prometheus.yml", mainYAML)
	e.write("rules/hosts.yml", rulesYAML)
	prom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if e.answer != nil && strings.HasPrefix(r.URL.Path, "/api/v1/") {
			e.answer(w, r)
			return
		}
		if r.URL.Path != "/-/reload" {
			http.NotFound(w, r)
			return
		}
		e.reloads++
		if b, _ := os.ReadFile(filepath.Join(e.dir, "prometheus.yml")); e.refuse != "" && strings.Contains(string(b), e.refuse) {
			http.Error(w, "failed to reload config: near hunter2-very-secret", http.StatusInternalServerError)
		}
	}))
	t.Cleanup(prom.Close)
	u, _ := url.Parse(prom.URL)
	cfg := &settings.Settings{ConfigFile: filepath.Join(e.dir, "prometheus.yml"), PrometheusURL: u}
	dir, err := promcfg.Open(cfg.ConfigFile, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dir.Root.Close() })
	if e.store, err = store.Open(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.store.Close() })
	ui := fstest.MapFS{"index.html": {Data: []byte(`<meta name="csp-nonce" content="__NONCE__">`)}, "app-1.js": {Data: []byte("1")}}
	if e.app, err = New(cfg, dir, e.store, ui, "test", slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(e.app.Handler())
	t.Cleanup(srv.Close)
	e.url = srv.URL
	return e
}

func (e *env) write(name, text string) {
	p := filepath.Join(e.dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) read(name string) string {
	b, err := os.ReadFile(filepath.Join(e.dir, filepath.FromSlash(name)))
	if err != nil {
		e.t.Fatal(err)
	}
	return string(b)
}

func (e *env) anonymous() *client {
	jar, _ := cookiejar.New(nil)
	return &client{e, &http.Client{Jar: jar}}
}

func (e *env) as(role string) *client {
	e.t.Helper()
	name := role + "-user"
	if _, err := e.store.UserByName(name); err != nil {
		if err := e.store.CreateUser(name, auth.Hash(password), role, false, false); err != nil {
			e.t.Fatal(err)
		}
	}
	c := e.anonymous()
	c.want(200, "POST", "/api/login", map[string]any{"username": name, "password": password})
	return c
}

func (c *client) call(method, path string, in any) (int, map[string]any, string) {
	c.t.Helper()
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.url+path, body)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return res.StatusCode, out, string(raw)
}

func (c *client) want(status int, method, path string, in any) map[string]any {
	c.t.Helper()
	got, out, raw := c.call(method, path, in)
	if got != status {
		c.t.Fatalf("%s %s: got %d, want %d: %s", method, path, got, status, raw)
	}
	return out
}

func (c *client) version() int64 {
	c.t.Helper()
	return int64(c.want(200, "GET", "/api/files", nil)["version"].(float64))
}

type m = map[string]any

func TestRolesOnEveryRoute(t *testing.T) {
	e := newEnv(t)
	viewer, editor := e.as("viewer"), e.as("editor")
	anon := e.anonymous()
	routes := map[string][]string{
		"viewer": {"GET /api/overview", "GET /api/files", "GET /api/file", "GET /api/jobs", "GET /api/rules", "GET /api/review", "GET /api/revisions", "GET /api/revision", "POST /api/logout", "POST /api/password"},
		"editor": {"PUT /api/file", "DELETE /api/file", "PUT /api/job", "DELETE /api/job", "PUT /api/rule", "DELETE /api/rule", "POST /api/draft/discard", "POST /api/draft/rebase", "POST /api/revision/restore",
			"POST /api/rule/scope", "POST /api/rule/split", "GET /api/metrics", "POST /api/query"},
		"admin": {"POST /api/publish", "GET /api/users", "POST /api/users", "PUT /api/users", "DELETE /api/users", "POST /api/users/password", "GET /api/audit"},
	}
	for role, list := range routes {
		for _, r := range list {
			method, path, _ := strings.Cut(r, " ")
			var body any
			if method != "GET" {
				body = m{}
			}
			anon.want(401, method, path, body)
			if role != "viewer" {
				viewer.want(403, method, path, body)
			}
			if role == "admin" {
				editor.want(403, method, path, body)
			}
		}
	}
	if e.reloads != 0 {
		t.Fatal("Prometheus was reloaded")
	}
}

func TestSetupNeedsToken(t *testing.T) {
	e := newEnv(t)
	c := e.anonymous()
	c.want(403, "POST", "/api/setup", m{"token": "", "username": "root", "password": password})
	c.want(403, "POST", "/api/setup", m{"token": "guess", "username": "root", "password": password})
	token := e.app.setupToken
	c.want(400, "POST", "/api/setup", m{"token": token, "username": "root", "password": "short"})
	c.want(200, "POST", "/api/setup", m{"token": token, "username": "root", "password": password})
	c.want(200, "GET", "/api/users", nil)
	e.anonymous().want(403, "POST", "/api/setup", m{"token": token, "username": "evil", "password": password})
	e.anonymous().want(403, "POST", "/api/setup", m{"token": "", "username": "evil", "password": password})
}

func TestCrossSiteRequestsAreRefused(t *testing.T) {
	e := newEnv(t)
	c := e.as("admin")
	send := func(headers map[string]string) int {
		req, _ := http.NewRequest("POST", c.url+"/api/draft/discard", strings.NewReader(`{}`))
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		res, err := c.http.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	js := "application/json"
	if got := send(map[string]string{"Content-Type": js, "Sec-Fetch-Site": "cross-site"}); got != 403 {
		t.Error("cross-site:", got)
	}
	if got := send(map[string]string{"Content-Type": js, "Origin": "https://evil.example"}); got != 403 {
		t.Error("foreign origin:", got)
	}
	if got := send(map[string]string{"Content-Type": "text/plain"}); got != 415 {
		t.Error("text/plain:", got)
	}
	if got := send(map[string]string{"Content-Type": js, "Sec-Fetch-Site": "same-origin"}); got != 404 {
		t.Error("same-origin:", got)
	}
}

func TestLoginLimitAndSessions(t *testing.T) {
	e := newEnv(t)
	c := e.as("viewer")
	other := e.anonymous()
	_, _, unknown := other.call("POST", "/api/login", m{"username": "nobody", "password": "x"})
	_, _, wrong := other.call("POST", "/api/login", m{"username": "viewer-user", "password": "x"})
	if unknown != wrong {
		t.Fatalf("the answer reveals user names: %s / %s", unknown, wrong)
	}
	for i := 0; i < 7; i++ {
		other.want(401, "POST", "/api/login", m{"username": "viewer-user", "password": "x"})
	}
	other.want(429, "POST", "/api/login", m{"username": "viewer-user", "password": password})

	c.want(200, "POST", "/api/password", m{"current": password, "password": "another long phrase"})
	c.want(200, "GET", "/api/files", nil)
	u, _ := url.Parse(e.url)
	cookies := c.http.Jar.Cookies(u)
	c.want(200, "POST", "/api/logout", m{})
	c.http.Jar.SetCookies(u, cookies)
	c.want(401, "GET", "/api/files", nil) // A copied cookie is dead after logout.
}

func TestDisabledAndForcedChange(t *testing.T) {
	e := newEnv(t)
	admin, editor := e.as("admin"), e.as("editor")
	ed, _ := e.store.UserByName("editor-user")
	ad, _ := e.store.UserByName("admin-user")
	admin.want(400, "PUT", "/api/users", m{"id": ad.ID, "role": "viewer"})
	admin.want(400, "DELETE", "/api/users", m{"id": ad.ID})
	admin.want(200, "POST", "/api/users/password", m{"id": ed.ID, "password": "temporary phrase 1"})
	editor.want(401, "GET", "/api/files", nil)
	editor.want(200, "POST", "/api/login", m{"username": "editor-user", "password": "temporary phrase 1"})
	editor.want(403, "GET", "/api/files", nil)
	editor.want(200, "POST", "/api/password", m{"current": "temporary phrase 1", "password": "my own phrase 22"})
	editor.want(200, "GET", "/api/files", nil)
	admin.want(200, "PUT", "/api/users", m{"id": ed.ID, "role": "editor", "disabled": true})
	editor.want(401, "GET", "/api/files", nil)
	editor.want(401, "POST", "/api/login", m{"username": "editor-user", "password": "my own phrase 22"})
}

func TestPlainHTTPNeedsLocalhost(t *testing.T) {
	e := newEnv(t)
	login := func(change func(*http.Request)) *http.Response {
		e.as("viewer")
		req := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"username":"viewer-user","password":"`+password+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Host, req.RemoteAddr = "prom.example", "10.1.1.1:5000"
		change(req)
		w := httptest.NewRecorder()
		e.app.Handler().ServeHTTP(w, req)
		return w.Result()
	}
	spoof := func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "https") }
	if res := login(spoof); res.StatusCode != 403 {
		t.Fatal("an untrusted client can claim HTTPS:", res.StatusCode)
	}
	e.app.cfg.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("10.1.1.0/24")}
	res := login(spoof)
	if res.StatusCode != 200 {
		t.Fatal(res.StatusCode)
	}
	c := res.Cookies()[0]
	if c.Name != "__Host-promdraft" || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
		t.Fatalf("weak cookie: %+v", c)
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "10.1.1.1:5000"
	r.Header.Set("X-Forwarded-For", "1.1.1.1, 9.9.9.9, 10.1.1.2")
	if ip := e.app.clientIP(r); ip != "9.9.9.9" {
		t.Fatal("client address can be spoofed:", ip)
	}
}

func TestSecretsNeverLeave(t *testing.T) {
	e := newEnv(t)
	admin := e.as("admin")
	v := admin.version()
	file := admin.want(200, "GET", "/api/file?path=prometheus.yml", nil)["content"].(string)
	changed := strings.Replace(file, "scrape_interval: 15s", "scrape_interval: 30s", 1)
	admin.want(200, "PUT", "/api/file", m{"version": v, "path": "prometheus.yml", "content": changed})
	admin.want(200, "POST", "/api/publish", m{"version": v + 1, "message": "slower"})
	e.refuse = "20s"
	changed = strings.Replace(file, "scrape_interval: 15s", "scrape_interval: 20s", 1)
	admin.want(200, "PUT", "/api/file", m{"version": v + 2, "path": "prometheus.yml", "content": changed})
	_, _, failed := admin.call("POST", "/api/publish", m{"version": v + 3, "message": "refused"})
	all := failed
	for _, p := range []string{"overview", "files", "file?path=prometheus.yml", "jobs", "rules", "review", "revisions", "revision?id=1", "revision?id=2", "audit", "users"} {
		status, _, raw := admin.call("GET", "/api/"+p, nil)
		if status != 200 {
			t.Fatal(p, status, raw)
		}
		all += raw
	}
	for _, s := range []string{"hunter2", "url-password", "argon2id"} {
		if strings.Contains(all, s) {
			t.Errorf("%q leaked", s)
		}
	}
	if got := e.read("prometheus.yml"); got != strings.Replace(mainYAML, "15s", "30s", 1) {
		t.Fatalf("the secrets did not come back:\n%s", got)
	}
	// Moving a marker to a readable place must fail.
	marker := file[strings.Index(file, "<redacted:"):]
	marker = marker[:strings.Index(marker, ">")+1]
	evil := strings.Replace(file, "username: scraper", "username: "+marker, 1)
	admin.want(422, "PUT", "/api/file", m{"version": v + 3, "path": "prometheus.yml", "content": evil})
}

func TestOnlyNamedFiles(t *testing.T) {
	e := newEnv(t)
	e.write("secret.txt", "top")
	e.write("other.yml", "a: 1")
	c := e.as("editor")
	v := c.version()
	for _, p := range []string{"../x.yml", "/etc/passwd", "secret.txt", "other.yml", "rules/../other.yml", `rules\..\other.yml`, "rules/a/b.yml", "C:/x.yml", "rules/x.yml\x00", ""} {
		if s, _, raw := c.call("GET", "/api/file?path="+url.QueryEscape(p), nil); s != 404 {
			t.Errorf("read %q: %d %s", p, s, raw)
		}
		if s, _, raw := c.call("PUT", "/api/file", m{"version": v, "path": p, "content": "groups: []"}); s != 400 {
			t.Errorf("write %q: %d %s", p, s, raw)
		}
	}
	c.want(400, "DELETE", "/api/file", m{"version": v, "path": "prometheus.yml"})
	c.want(413, "PUT", "/api/file", m{"version": v, "path": "rules/hosts.yml", "content": strings.Repeat("x", 7<<20)})
}

func TestFormsKeepTheFile(t *testing.T) {
	e := newEnv(t)
	c := e.as("admin")
	v := c.version()
	jobs := c.want(200, "GET", "/api/jobs", nil)["jobs"].([]any)
	j := jobs[0].(m)
	j["interval"] = "10s"
	c.want(200, "PUT", "/api/job", m{"version": v, "original": "node", "job": j})
	p := jobs[1].(m)
	p["metricsPath"] = "/probe"
	c.want(200, "PUT", "/api/job", m{"version": v + 1, "original": "probe", "job": p})
	c.want(200, "PUT", "/api/rule", m{"version": v + 2, "file": "rules/new.yml", "group": "g", "index": -1,
		"rule": m{"type": "alert", "name": "Slow", "expr": "up < 1", "for": "1m", "labels": m{"severity": "warning"}}})
	c.want(422, "PUT", "/api/rule", m{"version": v + 3, "file": "rules/new.yml", "group": "g", "index": -1,
		"rule": m{"type": "alert", "name": "Bad", "expr": "sum("}})
	c.want(409, "PUT", "/api/job", m{"version": v, "original": "node", "job": j})
	review := c.want(200, "GET", "/api/review", nil)
	if len(review["files"].([]any)) != 2 {
		t.Fatal(review)
	}
	if e.read("prometheus.yml") != mainYAML {
		t.Fatal("a draft touched the live file")
	}
	c.want(200, "POST", "/api/publish", m{"version": v + 3, "message": "forms"})
	want := strings.Replace(mainYAML, "      - targets: ['localhost:9100']\n        labels:\n          env: prod\n",
		"      - targets: ['localhost:9100']\n        labels:\n          env: prod\n    scrape_interval: 10s\n", 1) + "    metrics_path: /probe\n"
	if got := e.read("prometheus.yml"); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if got := e.read("rules/new.yml"); !strings.Contains(got, "alert: Slow") {
		t.Fatal(got)
	}
}

func TestRemovalNeedsConfirmation(t *testing.T) {
	e := newEnv(t)
	c := e.as("admin")
	v := c.version()
	c.want(200, "DELETE", "/api/job", m{"version": v, "file": "prometheus.yml", "name": "probe"})
	c.want(200, "DELETE", "/api/rule", m{"version": v + 1, "file": "rules/hosts.yml", "group": "hosts", "index": 0, "name": "Down"})
	if n := c.want(200, "GET", "/api/review", nil)["removals"].(float64); n != 2 {
		t.Fatal("removals", n)
	}
	c.want(409, "POST", "/api/publish", m{"version": v + 2, "message": "x"})
	c.want(200, "POST", "/api/publish", m{"version": v + 2, "message": "x", "confirmRemovals": 2})
	if strings.Contains(e.read("prometheus.yml"), "probe") {
		t.Fatal("not removed")
	}
	// Bring everything back.
	revs := c.want(200, "GET", "/api/revisions", nil)["revisions"].([]any)
	base := revs[len(revs)-1].(m)
	if base["status"] != "baseline" {
		t.Fatal(revs)
	}
	c.want(200, "POST", "/api/revision/restore", m{"id": base["id"], "version": v + 3})
	c.want(200, "POST", "/api/publish", m{"version": v + 4, "message": "undo"})
	if e.read("prometheus.yml") != mainYAML || e.read("rules/hosts.yml") != rulesYAML {
		t.Fatal("the restore is not exact")
	}
}

func TestRefusedReloadRollsBack(t *testing.T) {
	e := newEnv(t)
	c := e.as("admin")
	v := c.version()
	c.want(200, "PUT", "/api/file", m{"version": v, "path": "rules/extra.yml", "content": "groups: []\n"})
	c.want(200, "PUT", "/api/job", m{"version": v + 1, "job": m{"file": "prometheus.yml", "name": "poison", "static": []any{}}})
	e.refuse = "poison"
	out := c.want(502, "POST", "/api/publish", m{"version": v + 2, "message": "x"})
	if s := out["error"].(string); !strings.Contains(s, "old files are back") || strings.Contains(s, "hunter2") {
		t.Fatal(s)
	}
	if e.read("prometheus.yml") != mainYAML || e.reloads != 2 {
		t.Fatal("no rollback", e.reloads)
	}
	if _, err := os.Stat(filepath.Join(e.dir, "rules", "extra.yml")); err == nil {
		t.Fatal("a new file stayed behind")
	}
	if n := len(c.want(200, "GET", "/api/review", nil)["files"].([]any)); n != 2 {
		t.Fatal("the draft was lost")
	}
}

func TestConflictWithDisk(t *testing.T) {
	e := newEnv(t)
	c := e.as("admin")
	v := c.version()
	c.want(200, "PUT", "/api/file", m{"version": v, "path": "rules/hosts.yml", "content": rulesYAML + "# mine\n"})
	e.write("rules/hosts.yml", rulesYAML+"# theirs\n")
	f := c.want(200, "GET", "/api/review", nil)["files"].([]any)[0].(m)
	if f["conflict"] != true {
		t.Fatal(f)
	}
	c.want(409, "POST", "/api/publish", m{"version": v + 1, "message": "x"})
	c.want(200, "POST", "/api/draft/rebase", m{"version": v + 1, "path": "rules/hosts.yml"})
	c.want(200, "POST", "/api/publish", m{"version": v + 2, "message": "x"})
	if e.read("rules/hosts.yml") != rulesYAML+"# mine\n" {
		t.Fatal("wrong content")
	}
}

func TestBrokenDraftCannotBePublished(t *testing.T) {
	e := newEnv(t)
	c := e.as("admin")
	v := c.version()
	c.want(422, "PUT", "/api/file", m{"version": v, "path": "rules/hosts.yml", "content": "groups: ["})
	out := c.want(200, "PUT", "/api/file", m{"version": v, "path": "rules/hosts.yml", "content": strings.Replace(rulesYAML, "up == 0", "up ==", 1)})
	if len(out["issues"].([]any)) == 0 {
		t.Fatal("no issue")
	}
	c.want(422, "POST", "/api/publish", m{"version": v + 1, "message": "x"})
	c.want(200, "POST", "/api/draft/discard", m{"version": v + 1})
	c.want(400, "POST", "/api/publish", m{"version": v + 2, "message": "x"})
	if e.reloads != 0 {
		t.Fatal("reloaded")
	}
}

func TestPageHeaders(t *testing.T) {
	e := newEnv(t)
	get := func(p string) (*http.Response, string) {
		res, err := http.Get(e.url + p)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res, string(b)
	}
	a, page := get("/rules")
	b, _ := get("/")
	csp := a.Header.Get("Content-Security-Policy")
	if a.StatusCode != 200 || csp == b.Header.Get("Content-Security-Policy") || strings.Contains(csp, "unsafe") || strings.Contains(page, "__NONCE__") {
		t.Fatal(csp, page)
	}
	nonce := strings.Split(strings.Split(page, `content="`)[1], `"`)[0]
	if !strings.Contains(csp, fmt.Sprintf("'nonce-%s'", nonce)) || a.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal(csp)
	}
	if res, _ := get("/app-1.js"); res.StatusCode != 200 {
		t.Fatal(res.StatusCode)
	}
	for _, p := range []string{"/nope.js", "/api/nope", "/..%2fgo.mod"} {
		if res, _ := get(p); res.StatusCode != 404 {
			t.Fatal(p, res.StatusCode)
		}
	}
}
