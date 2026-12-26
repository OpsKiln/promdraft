package promcfg

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setup(t *testing.T, files map[string]string) *Dir {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	d, err := Open(filepath.Join(dir, "prometheus.yml"), "/etc/prometheus")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Root.Close() })
	return d
}

const goodRules = "groups:\n  - name: a\n    rules:\n      - alert: Down\n        expr: up == 0\n"

func TestLoadFindsOnlyNamedFiles(t *testing.T) {
	d := setup(t, map[string]string{
		"prometheus.yml": "rule_files: ['rules/*.yml', '/etc/prometheus/abs/*.yml', '../up/*.yml', '/root/x.yml']\n" +
			"scrape_config_files: ['jobs/*.yml']\n" +
			"scrape_configs:\n  - job_name: a\n    file_sd_configs: [{files: ['sd/*.json']}]\n",
		"rules/a.yml":     goodRules,
		"rules/web.yml":   "basic_auth_users: {a: $2y$10$secret}\n",
		"abs/b.yml":       goodRules,
		"jobs/j.yml":      "scrape_configs:\n  - job_name: b\n    file_sd_configs: [{files: ['more/*.yml']}]\n",
		"jobs/more/t.yml": "- targets: ['a:1']\n",
		"sd/t.json":       `[{"targets": ["a:1"], "labels": {"env": "x"}}]`,
		"secret.yml":      "password: x\n",
	})
	s, err := d.Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	want := "prometheus.yml abs/b.yml jobs/j.yml jobs/more/t.yml rules/a.yml sd/t.json"
	if got := strings.Join(s.Paths(), " "); got != want {
		t.Fatalf("got %s", got)
	}
	if len(s.Unmanaged) != 3 {
		t.Fatalf("unmanaged: %v", s.Unmanaged)
	}
	for _, bad := range []string{"secret.yml", "../rules/a.yml", "rules/../secret.yml", "/etc/passwd", "rules/a.sh", `rules\a.yml`, "rules/x/a.yml", "C:/x.yml", "rules/a.yml:s.yml"} {
		if _, ok := s.Accepts(bad); ok {
			t.Errorf("accepted %q", bad)
		}
	}
	if k, ok := s.Accepts("rules/new.yml"); !ok || k != KindRules {
		t.Error("a new rule file must be accepted")
	}
	if issues := (Validator{}).Validate(s); HasErrors(issues) {
		t.Fatal(issues)
	}
}

func TestSymlinkCannotEscape(t *testing.T) {
	out := filepath.Join(t.TempDir(), "outside.yml")
	os.WriteFile(out, []byte("secret: value\n"), 0o600)
	d := setup(t, map[string]string{"prometheus.yml": "rule_files: ['*.rules.yml']\n"})
	if err := os.Symlink(out, filepath.Join(d.Root.Name(), "x.rules.yml")); err != nil {
		t.Skip("symbolic links are not available:", err)
	}
	s, err := d.Load(nil)
	if err == nil {
		if _, ok := s.Files["x.rules.yml"]; ok {
			t.Fatal("followed a link out of the directory")
		}
	}
}

func TestValidateFindsProblems(t *testing.T) {
	for _, c := range []struct {
		name, main, rules, want string
		line                    int
	}{
		{"typo", "scrape_configs:\n  - job_name: a\n    static_config: []\n", goodRules, "static_config not found", 3},
		{"timeout", "scrape_configs:\n  - job_name: ok\n  - job_name: a\n    scrape_interval: 5s\n    scrape_timeout: 9s\n", goodRules, "timeout greater", 3},
		{"duplicate", "scrape_configs:\n  - job_name: a\n  - job_name: a\n", goodRules, "multiple scrape configs", 0},
		{"promql", "", "groups:\n  - name: a\n    rules:\n      - alert: X\n        expr: sum(\n", "could not parse expression", 5},
		{"template", "", "groups:\n  - name: a\n    rules:\n      - alert: X\n        expr: up\n        annotations: {s: '{{ .Bad'}\n", "template", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := setup(t, map[string]string{"prometheus.yml": "rule_files: [r.yml]\n" + c.main, "r.yml": c.rules})
			s, err := d.Load(nil)
			if err != nil {
				t.Fatal(err)
			}
			issues := (Validator{}).Validate(s)
			if !HasErrors(issues) || !strings.Contains(issues[0].Message, c.want) {
				t.Fatalf("got %+v", issues)
			}
			if c.line > 0 && issues[0].Line != c.line+btoi(c.main != "") {
				t.Fatalf("line: %+v", issues[0])
			}
		})
	}
}

func TestValidateDuplicateRules(t *testing.T) {
	for rules, want := range map[string]int{
		"{alert: X, expr: 'up{a=\"1\"} == 0'}, {alert: X, expr: 'up{a!=\"1\"} == 0'}": 0,
		"{alert: X, expr: up == 0}, {alert: X, expr: up == 0}":                        1,
		"{record: 'a:b', expr: up}, {record: 'a:b', expr: down}":                      1,
	} {
		d := setup(t, map[string]string{"prometheus.yml": "rule_files: [r.yml]\n", "r.yml": "groups: [{name: a, rules: [" + rules + "]}]\n"})
		s, err := d.Load(nil)
		if err != nil {
			t.Fatal(err)
		}
		if issues := (Validator{}).Validate(s); len(issues) != want {
			t.Errorf("%s: %+v", rules, issues)
		}
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func TestCompare(t *testing.T) {
	d := setup(t, map[string]string{"prometheus.yml": "rule_files: [r.yml]\nscrape_configs:\n  - job_name: a\n  - job_name: b\n", "r.yml": goodRules})
	before, _ := d.Load(nil)
	after, err := d.Load(Overlay{
		"prometheus.yml": []byte("rule_files: [r.yml]\nscrape_configs:\n  - job_name: a\n    metrics_path: /x\n  - job_name: c\n"),
		"r.yml":          []byte("groups: []\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range Compare(before, after) {
		got = append(got, c.Action+" "+c.Type+" "+c.Name)
	}
	want := "removed job b|removed alert a / Down|changed job a|added job c"
	if strings.Join(got, "|") != want {
		t.Fatal(got)
	}
}

const secretDoc = `scrape_configs:
  - job_name: a
    basic_auth:
      username: bob
      password: hunter2-plain # keep
    authorization: {credentials: "tok \" en1"}
    tls_config:
      ca_file: ca.pem
      key: |
        -----BEGIN KEY-----
        AAAA
        -----END KEY-----
    # password: old-secret
    http_headers:
      X-Token:
        secrets: ['it''s', second-one]
    static_configs:
      - targets: ["a:1"]
        labels: {key: visible}
remote_write:
  - url: https://user:urlpass@example.com/w
`

func TestRedactRoundTrip(t *testing.T) {
	r := Redactor{Key: []byte("k")}
	text, known, err := r.Redact([]byte(secretDoc))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"hunter2", "en1", "BEGIN KEY", "AAAA", "it''s", "second-one", "urlpass", "old-secret"} {
		if strings.Contains(text, s) {
			t.Errorf("leaked %q in:\n%s", s, text)
		}
	}
	for _, s := range []string{"bob", "ca.pem", "key: visible", "# keep"} {
		if !strings.Contains(text, s) {
			t.Errorf("lost %q", s)
		}
	}
	back, err := r.Restore(text, known)
	if err != nil {
		t.Fatal(err)
	}
	if string(back) != secretDoc {
		t.Fatalf("round trip:\n%s", back)
	}
}

func TestMarkerCannotMove(t *testing.T) {
	r := Redactor{Key: []byte("k")}
	text, known, _ := r.Redact([]byte(secretDoc))
	m := marker.FindString(text)
	for _, moved := range []string{
		"scrape_configs:\n  - job_name: " + m + "\n",
		"scrape_configs:\n  - job_name: a\n    metrics_path: /" + m + "\n",
		"basic_auth: {password: <redacted:0000000000000000>}\n",
		"a: 1 # " + m + "\n",
	} {
		if out, err := r.Restore(moved, known); err == nil {
			t.Errorf("restored a moved secret: %s", out)
		}
	}
}

func TestOddSecretsFailClosed(t *testing.T) {
	r := Redactor{Key: []byte("k")}
	for _, src := range []string{
		"x: &p topsecret\nbasic_auth: {password: *p}\n",
		"basic_auth:\n  password: !!str topsecret\n",
		"basic_auth:\n  password: topsecret\n    second line\n",
	} {
		if text, _, err := r.Redact([]byte(src)); err == nil && strings.Contains(text, "topsecret") {
			t.Errorf("leaked: %s", text)
		}
	}
}

func FuzzRedact(f *testing.F) {
	f.Add("a: 1", "zq9secret")
	f.Add("# x\nb: |\n  c", "zq9 'x' \"y\" # z")
	r := Redactor{Key: []byte("k")}
	f.Fuzz(func(t *testing.T, src, _ string) {
		text, known, err := r.Redact([]byte(src))
		if err != nil {
			return
		}
		back, err := r.Restore(text, known)
		if err == nil && string(back) != src {
			t.Fatalf("%q -> %q -> %q", src, text, back)
		}
	})
}

func TestConfigPath(t *testing.T) {
	dir := t.TempDir()
	d, err := Open(filepath.Join(dir, "prometheus.yml"), "/etc/prometheus")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Root.Close()
	for p, want := range map[string]bool{
		"/etc/prometheus/prometheus.yml": true, "prometheus.yml": true, filepath.Join(dir, "prometheus.yml"): true,
		"/opt/prometheus/prometheus.yml": false, "/etc/prometheus/other.yml": false,
	} {
		if d.Same(p) != want {
			t.Errorf("%s: want %t", p, want)
		}
	}
	if readable, _ := d.Check(); readable == nil {
		t.Error("a missing file passed")
	}
	if err := os.WriteFile(filepath.Join(dir, "prometheus.yml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if r, w := d.Check(); r != nil || w != nil {
		t.Error(r, w)
	}
}
