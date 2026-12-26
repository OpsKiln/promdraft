package publish

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/OpsKiln/promdraft/internal/settings"
)

func TestWrite(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := Write(root, map[string][]byte{"rules/a.yml": []byte("one"), "b.yml": {}}); err != nil {
		t.Fatal(err)
	}
	if err := Write(root, map[string][]byte{"rules/a.yml": []byte("two"), "b.yml": nil, "missing.yml": nil}); err != nil {
		t.Fatal(err)
	}
	if b, _ := root.ReadFile("rules/a.yml"); string(b) != "two" {
		t.Fatalf("%q", b)
	}
	if _, err := root.Stat("b.yml"); err == nil {
		t.Fatal("not deleted")
	}
	if list, _ := os.ReadDir(dir + "/rules"); len(list) != 1 {
		t.Fatal("a temporary file stayed behind")
	}
	if Write(root, map[string][]byte{"../escape.yml": []byte("x")}) == nil {
		t.Fatal("wrote outside the directory")
	}
}

func TestHostsAndRedirects(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if !strings.HasPrefix(strings.ToLower(r.Host), "prometheus.invalid:") || r.Header.Get("Authorization") != "Bearer t0ken" {
			t.Error("wrong request", r.Host, r.Header)
		}
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	u.Host = "Prometheus.invalid:" + u.Port()
	p := NewPrometheus(&settings.Settings{PrometheusURL: u, PrometheusToken: "t0ken", Hosts: map[string]string{"prometheus.invalid": "127.0.0.1"}})
	err := p.Reload(context.Background())
	if err == nil || !strings.Contains(err.Error(), "307") || hits != 1 {
		t.Fatal(err, hits)
	}
}
