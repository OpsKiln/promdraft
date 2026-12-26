package server

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

const cpuYAML = `groups:
  - name: hosts
    rules:
      # CPU of every machine
      - alert: HighCPU
        expr: avg by (instance) (cpu_used{env="prod"}) > 80 # percent
        for: 5m
        labels:
          severity: warning
        annotations:
          summary: CPU is high

      - alert: Down
        expr: up == 0
`

func TestSplitRule(t *testing.T) {
	e := newEnv(t)
	e.write("rules/hosts.yml", cpuYAML)
	c := e.as("editor")
	in := m{"version": c.version(), "file": "rules/hosts.yml", "group": "hosts", "index": 0, "name": "HighCPU", "label": "service", "values": []string{"db"},
		"rule": m{"expr": `avg by (instance) (cpu_used{env="prod",service="db"}) > 95`, "for": "10m", "labels": m{"severity": "critical"}, "annotations": m{"summary": "CPU is high"}}}
	c.want(200, "POST", "/api/rule/split", in)
	got := c.want(200, "GET", "/api/file?path=rules/hosts.yml", nil)["content"].(string)
	want := strings.Replace(cpuYAML, `env="prod"}`, `service!="db", env="prod"}`, 1)
	want = strings.Replace(want, "      - alert: Down", `      - alert: HighCPU
        expr: avg by (instance) (cpu_used{env="prod",service="db"}) > 95
        for: 10m
        labels:
          severity: critical
        annotations:
          summary: CPU is high

      - alert: Down`, 1)
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	_, _, raw := c.call("GET", "/api/rules", nil)
	if !strings.Contains(raw, `service=\"db\"`) {
		t.Fatal(raw)
	}
	if _, _, raw := c.call("GET", "/api/review", nil); !strings.Contains(raw, `"changed","type":"alert"`) || !strings.Contains(raw, `"added","type":"alert"`) || !strings.Contains(raw, `"removals":0`) {
		t.Fatal(raw)
	}
	in["version"] = c.version()
	in["index"] = 7
	c.want(404, "POST", "/api/rule/split", in)
	in["index"], in["label"] = 0, `a="b",x`
	c.want(400, "POST", "/api/rule/split", in)
	in["label"], in["file"] = "service", "prometheus.yml"
	c.want(404, "POST", "/api/rule/split", in)
}

func TestSplitRuleWithin(t *testing.T) {
	e := newEnv(t)
	e.write("rules/hosts.yml", cpuYAML)
	c := e.as("editor")
	in := m{"version": c.version(), "file": "rules/hosts.yml", "group": "hosts", "index": 0, "name": "HighCPU", "label": "service", "values": []string{"db"},
		"within": m{"label": "zone", "values": []string{"prd"}},
		"rule":   m{"expr": `avg by (instance) (cpu_used{zone="prd", service="db", env="prod"}) > 95`, "for": "10m", "labels": m{"severity": "critical"}}}
	c.want(200, "POST", "/api/rule/split", in)
	got := c.want(200, "GET", "/api/file?path=rules/hosts.yml", nil)["content"].(string)
	want := strings.Replace(cpuYAML, `env="prod"}`, `service!="db", env="prod"}`, 1)
	want = strings.Replace(want, "      - alert: Down", `      - alert: HighCPU
        expr: avg by (instance) (cpu_used{zone!="prd", service="db", env="prod"}) > 80
        for: 5m
        labels:
          severity: warning
        annotations:
          summary: CPU is high

      - alert: HighCPU
        expr: avg by (instance) (cpu_used{zone="prd", service="db", env="prod"}) > 95
        for: 10m
        labels:
          severity: critical

      - alert: Down`, 1)
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if _, _, raw := c.call("GET", "/api/review", nil); strings.Count(raw, `"type":"alert"`) != 3 || !strings.Contains(raw, `"removals":0`) {
		t.Fatal(raw)
	}
	in["version"] = c.version()
	for _, l := range []string{"", "service", "a b"} {
		in["within"] = m{"label": l, "values": []string{"prd"}}
		c.want(400, "POST", "/api/rule/split", in)
	}
}

func TestScopeRule(t *testing.T) {
	e := newEnv(t)
	c := e.as("editor")
	in := m{"expr": "cpu_used > 80", "label": "env", "values": []string{"prod"}}
	// Without Prometheus the labels come from the scrape jobs.
	out := c.want(200, "POST", "/api/rule/scope", in)
	if out["live"] != false || fmt.Sprint(out["values"]) != "[prod]" || fmt.Sprint(out["labels"]) != "[env instance]" || out["rest"] != `cpu_used{env!="prod"} > 80` {
		t.Fatal(out)
	}
	in["within"] = m{"label": "instance", "values": []string{"a"}}
	out = c.want(200, "POST", "/api/rule/scope", in)
	if out["kept"] != `cpu_used{instance!="a", env="prod"} > 80` || out["rest"] != `cpu_used{env!="prod"} > 80` {
		t.Fatal(out)
	}
	delete(in, "within")
	e.answer = func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch {
		case r.URL.Path == "/api/v1/labels":
			fmt.Fprint(w, `{"status":"success","data":["__name__","cpu","env","instance"]}`)
		case r.URL.Path == "/api/v1/label/env/values" && r.Method == "GET":
			fmt.Fprint(w, `{"status":"success","data":["dev","prod"]}`)
		case r.URL.Path == "/api/v1/query" && strings.HasPrefix(r.Form.Get("query"), "count(count by"):
			fmt.Fprint(w, `{"status":"success","data":{"resultType":"vector","result":[]}}`)
		case r.URL.Path == "/api/v1/query":
			fmt.Fprint(w, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1,"3"]}]}}`)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
	out = c.want(200, "POST", "/api/rule/scope", in)
	if out["live"] != true || fmt.Sprint(out["values"]) != "[dev prod]" || fmt.Sprint(out["labels"]) != "[env instance cpu]" || out["series"] != 3.0 || out["shared"] != 0.0 {
		t.Fatal(out)
	}
}

func TestQueryAndMetrics(t *testing.T) {
	e := newEnv(t)
	c := e.as("editor")
	c.want(502, "POST", "/api/query", m{"expr": "up == 0"})
	c.want(400, "POST", "/api/query", m{"expr": " "})
	c.want(422, "POST", "/api/query", m{"expr": "up =="})
	var asked string
	e.answer = func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.URL.Path {
		case "/api/v1/query":
			asked = r.Form.Get("query")
			if asked == "broken" {
				w.WriteHeader(422)
				fmt.Fprint(w, `{"status":"error","error":"near hunter2-very-secret"}`)
				return
			}
			fmt.Fprint(w, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"instance":"a"},"value":[1,"0.5"]}]}}`)
		case "/api/v1/label/__name__/values":
			fmt.Fprint(w, `{"status":"success","data":["http_requests_total","up"]}`)
		case "/api/v1/metadata":
			fmt.Fprint(w, `{"status":"success","data":{"http_requests":[{"type":"counter","help":"All requests."}]}}`)
		}
	}
	out := c.want(200, "POST", "/api/query", m{"expr": "cpu > 80"})
	if asked != "cpu" || !strings.Contains(fmt.Sprint(out["series"]), "0.5") {
		t.Fatal(asked, out)
	}
	if _, _, raw := c.call("POST", "/api/query", m{"expr": "broken"}); strings.Contains(raw, "hunter2") {
		t.Fatal(raw)
	}
	out = c.want(200, "GET", "/api/metrics?find=REQUESTS+http", nil)
	if fmt.Sprint(out["metrics"]) != "[map[help:All requests. name:http_requests_total type:counter]]" {
		t.Fatal(out)
	}
}
