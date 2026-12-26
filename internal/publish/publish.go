// Package publish writes files into the config directory and talks to
// Prometheus.
package publish

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/OpsKiln/promdraft/internal/auth"
	"github.com/OpsKiln/promdraft/internal/settings"
)

// Write applies changes one by one. A nil value deletes the file.
func Write(root *os.Root, changes map[string][]byte) error {
	for name, body := range changes {
		if err := writeOne(root, name, body); err != nil {
			return fmt.Errorf("write %s: %w", name, err)
		}
	}
	return nil
}

func writeOne(root *os.Root, name string, body []byte) error {
	if body == nil {
		if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	info, err := root.Lstat(name)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if exists && info.Mode()&fs.ModeSymlink != 0 {
		return inPlace(root, name, body) // Keep the link.
	}
	mode := fs.FileMode(0o644)
	if exists {
		mode = info.Mode().Perm()
	} else if dir := path.Dir(name); dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	tmp := path.Join(path.Dir(name), ".promdraft-"+auth.Token()[:12]+".tmp")
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if exists { // The directory is read-only, but the file may be writable.
			return inPlace(root, name, body)
		}
		return err
	}
	defer root.Remove(tmp)
	_, err = f.Write(body)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	// The new file must stay readable for Prometheus, so it needs the owner
	// and the mode of the old one.
	if exists && !keepOwner(root, tmp, info) {
		return inPlace(root, name, body)
	}
	if err := root.Chmod(tmp, mode); err != nil {
		return err
	}
	if err := root.Rename(tmp, name); err != nil {
		if exists { // A file that is mounted on its own cannot be replaced.
			return inPlace(root, name, body)
		}
		return err
	}
	return nil
}

func inPlace(root *os.Root, name string, body []byte) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	_, err = f.Write(body)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// Prometheus is a small client for one fixed server. The address comes only
// from the environment, so no user can point it at another host.
type Prometheus struct {
	base                  *url.URL
	user, password, token string
	client                *http.Client

	mu     sync.Mutex
	status Status
	at     time.Time

	metricsMu sync.Mutex
	metrics   []Metric
	metricsAt time.Time
}

// NewPrometheus makes a client.
func NewPrometheus(s *settings.Settings) *Prometheus {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if len(s.Hosts) > 0 {
		dial := (&net.Dialer{Timeout: 10 * time.Second}).DialContext
		transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			// The URL keeps its name, so TLS still checks the certificate for it.
			if host, port, err := net.SplitHostPort(address); err == nil {
				if ip, ok := s.Hosts[strings.ToLower(host)]; ok {
					address = net.JoinHostPort(ip, port)
				}
			}
			return dial(ctx, network, address)
		}
	}
	return &Prometheus{base: s.PrometheusURL, user: s.PrometheusUser, password: s.PrometheusPassword, token: s.PrometheusToken,
		client: &http.Client{
			Transport:     transport,
			Timeout:       90 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}}
}

func (p *Prometheus) do(ctx context.Context, method, uri string) (*http.Response, error) {
	return p.send(ctx, method, uri, nil)
}

func (p *Prometheus) send(ctx context.Context, method, uri string, form url.Values) (*http.Response, error) {
	u := *p.base
	u.Path = strings.TrimSuffix(u.Path, "/") + uri
	if i := strings.IndexByte(u.Path, '?'); i >= 0 {
		u.RawQuery = u.Path[i+1:]
		u.Path = u.Path[:i]
	}
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if p.token != "" {
		req.Header.Set("Authorization", "Bearer "+p.token)
	} else if p.user != "" {
		req.SetBasicAuth(p.user, p.password)
	}
	return p.client.Do(req)
}

// Reload asks Prometheus to load the files, and returns its own error text.
func (p *Prometheus) Reload(ctx context.Context) error {
	defer func() {
		p.mu.Lock()
		p.at = time.Time{}
		p.mu.Unlock()
	}()
	res, err := p.do(ctx, http.MethodPost, "/-/reload")
	if err != nil {
		return fmt.Errorf("Prometheus did not answer: %w", err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	if res.StatusCode == http.StatusOK {
		return nil
	}
	msg := strings.TrimSpace(string(body))
	if res.StatusCode == http.StatusForbidden && strings.Contains(msg, "not enabled") {
		msg += " Start Prometheus with --web.enable-lifecycle."
	}
	if res.StatusCode >= 500 {
		msg += ". The Prometheus log has the exact reason."
	}
	return fmt.Errorf("Prometheus answered %d: %s", res.StatusCode, msg)
}

// Health counts the targets of a job.
type Health struct {
	Up    int `json:"up"`
	Total int `json:"total"`
}

// Status describes the running Prometheus.
type Status struct {
	Reachable bool   `json:"reachable"`
	Version   string `json:"version"`
	ReloadOK  bool   `json:"reloadOk"`
	// ConfigFile is the file that Prometheus says it loads.
	ConfigFile string            `json:"configFile"`
	Jobs       map[string]Health `json:"jobs"`
}

// Status asks Prometheus at most once every 15 seconds.
func (p *Prometheus) Status(ctx context.Context) Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	if time.Since(p.at) < 15*time.Second {
		return p.status
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	st := Status{Jobs: map[string]Health{}}
	var build struct{ Data struct{ Version string } }
	if p.get(ctx, "/api/v1/status/buildinfo", &build) == nil {
		st.Reachable, st.Version = true, build.Data.Version
		var run struct {
			Data struct{ ReloadConfigSuccess bool }
		}
		st.ReloadOK = p.get(ctx, "/api/v1/status/runtimeinfo", &run) == nil && run.Data.ReloadConfigSuccess
		var flags struct{ Data map[string]string }
		if p.get(ctx, "/api/v1/status/flags", &flags) == nil {
			st.ConfigFile = flags.Data["config.file"]
		}
		var targets struct {
			Data struct {
				ActiveTargets []struct{ ScrapePool, Health string }
			}
		}
		if p.get(ctx, "/api/v1/targets?state=active", &targets) == nil {
			for _, t := range targets.Data.ActiveTargets {
				h := st.Jobs[t.ScrapePool]
				h.Total++
				if t.Health == "up" {
					h.Up++
				}
				st.Jobs[t.ScrapePool] = h
			}
		}
	}
	p.status, p.at = st, time.Now()
	return st
}

func (p *Prometheus) get(ctx context.Context, uri string, out any) error {
	res, err := p.do(ctx, http.MethodGet, uri)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", res.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 64<<20)).Decode(out)
}
