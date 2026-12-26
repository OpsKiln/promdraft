//go:build minimal

package promcfg

// The minimal build is much smaller and faster to compile. It rejects every
// service discovery type except file_sd_configs, http_sd_configs and
// dns_sd_configs.
import (
	_ "github.com/prometheus/prometheus/discovery/dns"
	_ "github.com/prometheus/prometheus/discovery/file"
	_ "github.com/prometheus/prometheus/discovery/http"
)
