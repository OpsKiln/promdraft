package settings

import "testing"

func TestLoad(t *testing.T) {
	if s, err := Load(); err != nil || s.Listen != "127.0.0.1:9099" || s.AllowHTTP {
		t.Fatal("unsafe default", s, err)
	}
	for k, v := range map[string]string{
		"PROMETHEUS_URL": "http://u:p@localhost:9090", "ALLOW_HTTP": "maybe", "TLS_CERT_FILE": "only-one.pem",
		"TRUSTED_PROXIES": "10.0.0.0/8,oops", "PROMETHEUS_TOKEN_FILE": "does-not-exist", "HOSTS": "prometheus.internal",
	} {
		t.Run(k, func(t *testing.T) {
			t.Setenv("PROMDRAFT_"+k, v)
			if _, err := Load(); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

func TestHosts(t *testing.T) {
	t.Setenv("PROMDRAFT_HOSTS", "Prom.internal = 10.0.0.5, six=::1")
	s, err := Load()
	if err != nil || s.Hosts["prom.internal"] != "10.0.0.5" || s.Hosts["six"] != "::1" {
		t.Fatal(s, err)
	}
}
