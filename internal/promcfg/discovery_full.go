//go:build !minimal

package promcfg

// Register every service discovery type, so that kubernetes_sd_configs,
// ec2_sd_configs and the others are checked like Prometheus checks them.
import _ "github.com/prometheus/prometheus/discovery/install"
