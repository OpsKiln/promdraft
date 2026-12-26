// Package settings reads the environment variables.
package settings

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// Settings is the complete configuration of the server.
type Settings struct {
	Listen             string
	ConfigFile         string
	PrometheusDir      string
	PrometheusURL      *url.URL
	PrometheusUser     string
	PrometheusPassword string
	PrometheusToken    string
	DataDir            string
	AllowHTTP          bool
	TrustedProxies     []netip.Prefix
	Hosts              map[string]string // Fixed addresses, like /etc/hosts.
	TLSCert, TLSKey    string
	ExperimentalPromQL bool
}

func env(name, fallback string) string {
	if v := strings.TrimSpace(os.Getenv("PROMDRAFT_" + name)); v != "" {
		return v
	}
	return fallback
}

// Load reads and checks the settings.
func Load() (*Settings, error) {
	s := &Settings{
		Listen:         env("LISTEN", "127.0.0.1:9099"),
		ConfigFile:     env("CONFIG_FILE", "/etc/prometheus/prometheus.yml"),
		PrometheusDir:  env("PROMETHEUS_CONFIG_DIR", ""),
		PrometheusUser: env("PROMETHEUS_USERNAME", ""),
		DataDir:        env("DATA_DIR", "data"),
		TLSCert:        env("TLS_CERT_FILE", ""),
		TLSKey:         env("TLS_KEY_FILE", ""),
	}
	var err error
	if s.PrometheusURL, err = url.Parse(env("PROMETHEUS_URL", "http://127.0.0.1:9090")); err != nil {
		return nil, errors.New("PROMDRAFT_PROMETHEUS_URL is not a valid URL")
	}
	if u := s.PrometheusURL; (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("PROMDRAFT_PROMETHEUS_URL must start with http:// or https://")
	}
	if s.PrometheusURL.User != nil {
		return nil, errors.New("PROMDRAFT_PROMETHEUS_URL must not contain a password; use PROMDRAFT_PROMETHEUS_USERNAME and PROMDRAFT_PROMETHEUS_PASSWORD_FILE")
	}
	if s.PrometheusPassword, err = secretFile("PROMETHEUS_PASSWORD_FILE"); err != nil {
		return nil, err
	}
	if s.PrometheusToken, err = secretFile("PROMETHEUS_TOKEN_FILE"); err != nil {
		return nil, err
	}
	if s.AllowHTTP, err = flag("ALLOW_HTTP"); err != nil {
		return nil, err
	}
	if s.ExperimentalPromQL, err = flag("EXPERIMENTAL_PROMQL"); err != nil {
		return nil, err
	}
	if (s.TLSCert == "") != (s.TLSKey == "") {
		return nil, errors.New("set both PROMDRAFT_TLS_CERT_FILE and PROMDRAFT_TLS_KEY_FILE, or neither")
	}
	for _, p := range strings.Split(env("TRUSTED_PROXIES", ""), ",") {
		if p = strings.TrimSpace(p); p == "" {
			continue
		}
		if !strings.Contains(p, "/") {
			a, err := netip.ParseAddr(p)
			if err != nil {
				return nil, fmt.Errorf("PROMDRAFT_TRUSTED_PROXIES: %q is not an address", p)
			}
			s.TrustedProxies = append(s.TrustedProxies, netip.PrefixFrom(a, a.BitLen()))
			continue
		}
		n, err := netip.ParsePrefix(p)
		if err != nil {
			return nil, fmt.Errorf("PROMDRAFT_TRUSTED_PROXIES: %q is not a network", p)
		}
		s.TrustedProxies = append(s.TrustedProxies, n)
	}
	s.Hosts, err = hosts(env("HOSTS", ""))
	return s, err
}

// hosts reads "prometheus.internal=10.0.0.5, other=10.0.0.6".
func hosts(list string) (map[string]string, error) {
	out := map[string]string{}
	for _, item := range strings.Split(list, ",") {
		if item = strings.TrimSpace(item); item == "" {
			continue
		}
		name, ip, _ := strings.Cut(item, "=")
		a, err := netip.ParseAddr(strings.TrimSpace(ip))
		if name = strings.ToLower(strings.TrimSpace(name)); err != nil || name == "" {
			return nil, fmt.Errorf("PROMDRAFT_HOSTS: write %q as name=address", item)
		}
		out[name] = a.String()
	}
	return out, nil
}

func flag(name string) (bool, error) {
	v, err := strconv.ParseBool(env(name, "false"))
	if err != nil {
		return false, fmt.Errorf("PROMDRAFT_%s must be true or false", name)
	}
	return v, nil
}

// Secrets come from files, not from variables that every process can list.
func secretFile(name string) (string, error) {
	p := env(name, "")
	if p == "" {
		return "", nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", fmt.Errorf("PROMDRAFT_%s: %w", name, err)
	}
	return strings.TrimSpace(string(b)), nil
}
