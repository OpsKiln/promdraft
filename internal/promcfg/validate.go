package promcfg

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/prometheus/common/model"
	"github.com/prometheus/common/promslog"
	"github.com/prometheus/prometheus/config"
	"github.com/prometheus/prometheus/model/rulefmt"
	"github.com/prometheus/prometheus/promql/parser"
	yamlv2 "go.yaml.in/yaml/v2"
	"go.yaml.in/yaml/v3"

	"github.com/OpsKiln/promdraft/internal/yamledit"
)

func init() {
	// The EC2 discovery type looks up its region on the cloud metadata address
	// while it is parsed. Checking a draft must not make network requests.
	os.Setenv("AWS_EC2_METADATA_DISABLED", "true")
}

// Issue is one problem in a file.
type Issue struct {
	File     string `json:"file"`
	Line     int    `json:"line,omitempty"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
}

// Validator checks files with the parsers of Prometheus itself.
type Validator struct {
	ExperimentalPromQL bool
}

var (
	yamlLine = regexp.MustCompile(`line (\d+)`)
	ruleLine = regexp.MustCompile(`^(\d+):(\d+): `)
	jobName  = regexp.MustCompile(`job(?: with job)?(?: name|_name)? "([^"]+)"`)
)

// Validate returns every problem that it finds. Errors block publishing.
func (v Validator) Validate(s *Snapshot) []Issue {
	issues := []Issue{}
	add := func(file, severity string, line int, format string, args ...any) {
		issues = append(issues, Issue{file, line, severity, fmt.Sprintf(format, args...)})
	}
	log := promslog.NewNopLogger()
	main := s.Files[s.Main]
	cfg, err := config.Load(string(main.Content), log)
	if err != nil {
		add(s.Main, "error", lineOf(main.Content, err.Error()), "%s", clean(err.Error()))
	}
	scheme := model.UTF8Validation
	global := config.DefaultGlobalConfig
	jobs := map[string]string{}
	if cfg != nil {
		global = cfg.GlobalConfig
		scheme = global.MetricNameValidationScheme
		for _, j := range cfg.ScrapeConfigs {
			jobs[j.JobName] = s.Main
		}
	}
	p := parser.NewParser(parser.Options{EnableExperimentalFunctions: v.ExperimentalPromQL})
	for _, name := range s.Paths() {
		f := s.Files[name]
		switch f.Kind {
		case KindRules:
			groups, errs := rulefmt.Parse(f.Content, false, scheme, p, log)
			for _, e := range errs {
				msg, line := e.Error(), 0
				if m := ruleLine.FindStringSubmatch(msg); m != nil {
					line, _ = strconv.Atoi(m[1])
					msg = msg[len(m[0]):]
				} else {
					line = lineOf(f.Content, msg)
				}
				add(name, "error", line, "%s", clean(msg))
			}
			if groups != nil {
				seen := map[string]bool{}
				for _, g := range groups.Groups {
					for _, r := range g.Rules {
						if r.Expr == "" {
							continue
						}
						key := r.Alert + "\x00" + r.Record + "\x00" + fmt.Sprint(r.Labels)
						if r.Alert != "" {
							// One alert often has several rules, each for other machines.
							key += "\x00" + strings.TrimSpace(r.Expr)
						}
						if seen[key] {
							add(name, "warning", 0, "rule %q in group %q has the same name and labels as another rule in this file", r.Alert+r.Record, g.Name)
						}
						seen[key] = true
					}
				}
			}
		case KindScrape:
			var list config.ScrapeConfigs
			if err := yamlv2.UnmarshalStrict(f.Content, &list); err != nil {
				add(name, "error", lineOf(f.Content, err.Error()), "%s", clean(err.Error()))
				continue
			}
			for _, j := range list.ScrapeConfigs {
				if j == nil {
					add(name, "error", 0, "empty scrape config")
					continue
				}
				if err := j.Validate(global); err != nil {
					add(name, "error", lineOf(f.Content, err.Error()), "%s", clean(err.Error()))
				}
				if other, ok := jobs[j.JobName]; ok {
					add(name, "error", lineOf(f.Content, fmt.Sprintf("job %q", j.JobName)), "job name %q is already used in %s", j.JobName, other)
				}
				jobs[j.JobName] = name
			}
		case KindTargets:
			var groups []struct {
				Targets []string          `yaml:"targets"`
				Labels  map[string]string `yaml:"labels"`
			}
			if err := yamlv2.UnmarshalStrict(f.Content, &groups); err != nil {
				add(name, "error", lineOf(f.Content, err.Error()), "%s", clean(err.Error()))
				continue
			}
			for i, g := range groups {
				if len(g.Targets) == 0 {
					add(name, "warning", 0, "target group %d has no targets", i+1)
				}
				for k := range g.Labels {
					if !model.LabelName(k).IsValid() {
						add(name, "error", 0, "%q is not a valid label name", k)
					}
				}
			}
		}
	}
	for _, u := range s.Unmanaged {
		add(s.Main, "warning", 0, "not managed: %s", u)
	}
	return issues
}

// HasErrors reports whether any issue blocks publishing.
func HasErrors(issues []Issue) bool {
	for _, i := range issues {
		if i.Severity == "error" {
			return true
		}
	}
	return false
}

func clean(msg string) string {
	msg = strings.TrimPrefix(msg, "yaml: unmarshal errors:\n")
	msg = strings.TrimPrefix(msg, "yaml: ")
	return strings.TrimSpace(strings.ReplaceAll(msg, "\n", "; "))
}

func lineOf(content []byte, msg string) int {
	if m := yamlLine.FindStringSubmatch(msg); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	if m := jobName.FindStringSubmatch(msg); m != nil {
		root, err := yamledit.Parse(content)
		if err != nil {
			return 0
		}
		if list := yamledit.Get(root, "scrape_configs"); list != nil {
			for _, j := range list.Content {
				if n := yamledit.Get(j, "job_name"); n != nil && n.Value == m[1] {
					return n.Line
				}
			}
		}
	}
	return 0
}

// Change is one job or rule that differs between two snapshots.
type Change struct {
	Action string `json:"action"` // added, changed or removed
	Type   string `json:"type"`   // job, alert, record or target group file
	Name   string `json:"name"`
	File   string `json:"file"`
}

// Compare lists the jobs and rules that differ. Reviewers see a removed alert
// here even when it is hidden in a long text diff.
func Compare(before, after *Snapshot) []Change {
	a, b := inventory(before), inventory(after)
	keys := map[item]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	out := []Change{}
	for k := range keys {
		x, y := a[k], b[k]
		add := func(action string, n int) {
			for ; n > 0; n-- {
				out = append(out, Change{action, k.typ, k.name, k.file})
			}
		}
		// Rules can share a name. Those that stay the same don't count.
		same := 0
		left := slices.Clone(y)
		for _, v := range x {
			if i := slices.Index(left, v); i >= 0 {
				left = slices.Delete(left, i, i+1)
				same++
			}
		}
		add("removed", len(x)-len(y))
		add("added", len(y)-len(x))
		add("changed", min(len(x), len(y))-same)
	}
	rank := map[string]int{"removed": 0, "changed": 1, "added": 2}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Action != out[j].Action {
			return rank[out[i].Action] < rank[out[j].Action]
		}
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		return out[i].Type+out[i].Name < out[j].Type+out[j].Name
	})
	return out
}

type item struct{ file, typ, name string }

func inventory(s *Snapshot) map[item][]string {
	out := map[item][]string{}
	put := func(file, typ, name string, n *yaml.Node) {
		var v any
		_ = n.Decode(&v)
		k := item{file, typ, name}
		out[k] = append(out[k], fmt.Sprintf("%#v", normal(v)))
	}
	for _, name := range s.Paths() {
		f := s.Files[name]
		root, err := yamledit.Parse(f.Content)
		if err != nil || root == nil {
			continue
		}
		switch f.Kind {
		case KindMain, KindScrape:
			if list := yamledit.Get(root, "scrape_configs"); list != nil {
				for _, j := range list.Content {
					if n := yamledit.Get(j, "job_name"); n != nil {
						put(name, "job", n.Value, j)
					}
				}
			}
		case KindRules:
			groups := yamledit.Get(root, "groups")
			if groups == nil {
				continue
			}
			for _, g := range groups.Content {
				group := ""
				if n := yamledit.Get(g, "name"); n != nil {
					group = n.Value
				}
				rules := yamledit.Get(g, "rules")
				if rules == nil {
					continue
				}
				for _, r := range rules.Content {
					for _, typ := range []string{"alert", "record"} {
						if n := yamledit.Get(r, typ); n != nil {
							put(name, typ, group+" / "+n.Value, r)
						}
					}
				}
			}
		case KindTargets:
			put(name, "targets", name, root)
		}
	}
	return out
}

// normal turns maps into sorted lists, so that equal values print equally.
func normal(v any) any {
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make([]any, 0, 2*len(x))
		for _, k := range keys {
			out = append(out, k, normal(x[k]))
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = normal(x[i])
		}
		return out
	}
	return v
}
