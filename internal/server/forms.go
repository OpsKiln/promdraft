package server

import (
	"errors"
	"net/http"
	"sort"

	"go.yaml.in/yaml/v3"

	"github.com/OpsKiln/promdraft/internal/promcfg"
	"github.com/OpsKiln/promdraft/internal/promql"
	"github.com/OpsKiln/promdraft/internal/publish"
	"github.com/OpsKiln/promdraft/internal/store"
	"github.com/OpsKiln/promdraft/internal/yamledit"
)

type targetGroup struct {
	Targets []string          `json:"targets"`
	Labels  map[string]string `json:"labels"`
}

type job struct {
	File     string        `json:"file"`
	Name     string        `json:"name"`
	Interval string        `json:"interval"`
	Timeout  string        `json:"timeout"`
	Path     string        `json:"metricsPath"`
	Scheme   string        `json:"scheme"`
	Static   []targetGroup `json:"static"`
	// Other lists the settings that the form keeps but does not show.
	Other  []string        `json:"other"`
	Health *publish.Health `json:"health,omitempty"`
}

func scalar(n *yaml.Node, key string) string {
	if v := yamledit.Get(n, key); v != nil && v.Kind == yaml.ScalarNode && v.Tag != "!!null" {
		return v.Value
	}
	return ""
}

func stringMap(n *yaml.Node) map[string]string {
	out := map[string]string{}
	if n != nil && n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			out[n.Content[i].Value] = n.Content[i+1].Value
		}
	}
	return out
}

func otherKeys(n *yaml.Node, known ...string) []string {
	out := []string{}
next:
	for i := 0; i+1 < len(n.Content); i += 2 {
		for _, k := range known {
			if n.Content[i].Value == k {
				continue next
			}
		}
		out = append(out, n.Content[i].Value)
	}
	return out
}

func items(n *yaml.Node) []*yaml.Node {
	if n == nil || n.Kind != yaml.SequenceNode {
		return nil
	}
	return n.Content
}

func readJobs(file string, root *yaml.Node) []job {
	out := []job{}
	for _, n := range items(yamledit.Get(root, "scrape_configs")) {
		if n.Kind != yaml.MappingNode {
			continue
		}
		j := job{File: file, Name: scalar(n, "job_name"), Interval: scalar(n, "scrape_interval"), Timeout: scalar(n, "scrape_timeout"),
			Path: scalar(n, "metrics_path"), Scheme: scalar(n, "scheme"), Static: []targetGroup{},
			Other: otherKeys(n, "job_name", "scrape_interval", "scrape_timeout", "metrics_path", "scheme", "static_configs")}
		for _, g := range items(yamledit.Get(n, "static_configs")) {
			t := targetGroup{Targets: []string{}, Labels: stringMap(yamledit.Get(g, "labels"))}
			for _, v := range items(yamledit.Get(g, "targets")) {
				t.Targets = append(t.Targets, v.Value)
			}
			j.Static = append(j.Static, t)
		}
		out = append(out, j)
	}
	return out
}

func (s *Server) listJobs(r *request) (any, error) {
	st, err := s.load()
	if err != nil {
		return nil, err
	}
	status := s.prom.Status(r.Context())
	jobs, files, skipped := []job{}, []string{}, []string{}
	defaults := map[string]string{"interval": "1m", "timeout": "10s"}
	for _, p := range st.next.Paths() {
		f := st.next.Files[p]
		if f.Kind != promcfg.KindMain && f.Kind != promcfg.KindScrape {
			continue
		}
		_, root, err := s.hidden(f.Content)
		if err != nil {
			skipped = append(skipped, p)
			continue
		}
		files = append(files, p)
		if f.Kind == promcfg.KindMain {
			if v := scalar(yamledit.Get(root, "global"), "scrape_interval"); v != "" {
				defaults["interval"] = v
			}
			if v := scalar(yamledit.Get(root, "global"), "scrape_timeout"); v != "" {
				defaults["timeout"] = v
			}
		}
		for _, j := range readJobs(p, root) {
			if h, ok := status.Jobs[j.Name]; ok {
				j.Health = &h
			}
			jobs = append(jobs, j)
		}
	}
	return map[string]any{"version": st.version, "jobs": jobs, "files": files, "defaults": defaults, "skipped": skipped}, nil
}

// setText changes a scalar only when its text differs, so that quotes and
// number styles in the file stay as they are. Empty text removes the key.
func setText(m *yaml.Node, key, value string) {
	old := yamledit.Get(m, key)
	if value == "" {
		yamledit.Set(m, key, nil)
	} else if old == nil || old.Kind != yaml.ScalarNode || old.Value != value {
		yamledit.Set(m, key, yamledit.Str(value))
	}
}

func setMap(m *yaml.Node, key string, values map[string]string) {
	old := yamledit.Get(m, key)
	if len(values) == 0 {
		if old != nil && len(old.Content) > 0 {
			yamledit.Set(m, key, nil)
		}
		return
	}
	next := yamledit.Map()
	if old != nil && old.Kind == yaml.MappingNode {
		next = yamledit.Clone(old)
	}
	for k := range stringMap(next) {
		if _, ok := values[k]; !ok {
			yamledit.Set(next, k, nil)
		}
	}
	names := make([]string, 0, len(values))
	for k := range values {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if old := yamledit.Get(next, k); old == nil || old.Value != values[k] {
			yamledit.Set(next, k, yamledit.Str(values[k]))
		}
	}
	yamledit.Set(m, key, next)
}

func setStatic(m *yaml.Node, groups []targetGroup) {
	old := items(yamledit.Get(m, "static_configs"))
	if len(groups) == 0 {
		yamledit.Set(m, "static_configs", nil)
		return
	}
	list := yamledit.Seq()
	for i, g := range groups {
		n := yamledit.Map()
		if i < len(old) && old[i].Kind == yaml.MappingNode {
			n = yamledit.Clone(old[i])
		}
		targets := yamledit.Seq()
		if t := yamledit.Get(n, "targets"); t != nil {
			targets.Style = t.Style
		}
		for _, t := range g.Targets {
			targets.Content = append(targets.Content, yamledit.Str(t))
		}
		yamledit.Set(n, "targets", targets)
		setMap(n, "labels", g.Labels)
		list.Content = append(list.Content, n)
	}
	yamledit.Set(m, "static_configs", list)
}

// hidden parses a file after its secrets are replaced. The forms only ever see
// this version, because targets and labels can hold a URL with a password.
func (s *Server) hidden(content []byte) (string, *yaml.Node, error) {
	text, _, err := s.redact.Redact(content)
	if err != nil {
		return "", nil, err
	}
	root, err := yamledit.Parse([]byte(text))
	return text, root, err
}

// edit applies a form change to one file and saves the result in the draft.
func (s *Server) edit(r *request, version int64, file string, create bool, change func(root *yaml.Node) error) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load()
	if err != nil {
		return nil, err
	}
	if version != st.version {
		return nil, store.ErrStale
	}
	f, ok := st.next.Files[file]
	if !ok && !create {
		return nil, store.ErrNotFound
	}
	var before []byte
	if ok {
		before = f.Content
	}
	text, root, err := s.hidden(before)
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, err.Error())
	}
	target := yamledit.Clone(root)
	if target == nil {
		target = yamledit.Map()
	}
	if target.Kind != yaml.MappingNode {
		return nil, bad("this file has an unexpected layout, use the YAML editor")
	}
	if err := change(target); err != nil {
		return nil, err
	}
	out, err := yamledit.Update([]byte(text), target)
	if errors.Is(err, yamledit.ErrUnsafe) {
		return nil, fail(http.StatusUnprocessableEntity, yamledit.ErrUnsafe.Error())
	}
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, st.secrets.Hide(err.Error()))
	}
	content, err := s.redact.Restore(string(out), st.secrets)
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, err.Error())
	}
	return s.save(r, st, version, file, content, true)
}

func (s *Server) kind(file string) promcfg.Kind {
	st, err := s.load()
	if err != nil {
		return ""
	}
	k, _ := st.next.Accepts(file)
	return k
}

func (s *Server) putJob(r *request) (any, error) {
	var in struct {
		Version  int64
		Original string // Empty for a new job.
		Job      job
	}
	if err := r.decode(&in); err != nil {
		return nil, err
	}
	j := in.Job
	if j.Name == "" {
		return nil, bad("the job needs a name")
	}
	if k := s.kind(j.File); k != promcfg.KindMain && k != promcfg.KindScrape {
		return nil, bad("this file does not hold scrape jobs")
	}
	return s.edit(r, in.Version, j.File, false, func(root *yaml.Node) error {
		list := yamledit.Get(root, "scrape_configs")
		if list == nil || list.Kind != yaml.SequenceNode {
			list = yamledit.Seq()
			yamledit.Set(root, "scrape_configs", list)
		}
		var n *yaml.Node
		if in.Original == "" {
			n = yamledit.Map()
			list.Content = append(list.Content, n)
		} else if i := findBy(list, "job_name", in.Original); i >= 0 {
			n = list.Content[i]
		} else {
			return store.ErrNotFound
		}
		setText(n, "job_name", j.Name)
		setText(n, "scrape_interval", j.Interval)
		setText(n, "scrape_timeout", j.Timeout)
		setText(n, "metrics_path", j.Path)
		setText(n, "scheme", j.Scheme)
		setStatic(n, j.Static)
		return nil
	})
}

func findBy(list *yaml.Node, key, value string) int {
	for i, n := range items(list) {
		if scalar(n, key) == value {
			return i
		}
	}
	return -1
}

func remove(list *yaml.Node, i int) {
	list.Content = append(list.Content[:i:i], list.Content[i+1:]...)
}

func (s *Server) deleteJob(r *request) (any, error) {
	var in struct {
		Version    int64
		File, Name string
	}
	if err := r.decode(&in); err != nil {
		return nil, err
	}
	return s.edit(r, in.Version, in.File, false, func(root *yaml.Node) error {
		list := yamledit.Get(root, "scrape_configs")
		i := findBy(list, "job_name", in.Name)
		if i < 0 {
			return store.ErrNotFound
		}
		remove(list, i)
		return nil
	})
}

type rule struct {
	Type        string            `json:"type"`
	Name        string            `json:"name"`
	Expr        string            `json:"expr"`
	For         string            `json:"for"`
	KeepFiring  string            `json:"keepFiringFor"`
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	Other       []string          `json:"other"`
	// Covers shows what sets a rule apart from others with the same name.
	Covers []string `json:"covers,omitempty"`
}

type group struct {
	Name     string `json:"name"`
	Interval string `json:"interval"`
	Rules    []rule `json:"rules"`
}

func (s *Server) readGroups(root *yaml.Node) []group {
	out := []group{}
	for _, g := range items(yamledit.Get(root, "groups")) {
		x := group{Name: scalar(g, "name"), Interval: scalar(g, "interval"), Rules: []rule{}}
		for _, n := range items(yamledit.Get(g, "rules")) {
			v := rule{Type: "alert", Name: scalar(n, "alert"), Expr: scalar(n, "expr"), For: scalar(n, "for"), KeepFiring: scalar(n, "keep_firing_for"),
				Labels: stringMap(yamledit.Get(n, "labels")), Annotations: stringMap(yamledit.Get(n, "annotations")),
				Other: otherKeys(n, "alert", "record", "expr", "for", "keep_firing_for", "labels", "annotations")}
			if yamledit.Get(n, "record") != nil {
				v.Type, v.Name = "record", scalar(n, "record")
			}
			x.Rules = append(x.Rules, v)
		}
		same := map[string][]int{}
		for i, r := range x.Rules {
			if r.Type == "alert" {
				same[r.Name] = append(same[r.Name], i)
			}
		}
		for _, list := range same {
			if len(list) < 2 {
				continue
			}
			exprs := make([]string, len(list))
			for i, n := range list {
				exprs[i] = x.Rules[n].Expr
			}
			for i, covers := range promql.Differences(exprs, s.cfg.ExperimentalPromQL) {
				x.Rules[list[i]].Covers = covers
			}
		}
		out = append(out, x)
	}
	return out
}

func (s *Server) listRules(*request) (any, error) {
	st, err := s.load()
	if err != nil {
		return nil, err
	}
	type file struct {
		Path   string  `json:"path"`
		Groups []group `json:"groups"`
	}
	files, skipped := []file{}, []string{}
	for _, p := range st.next.Paths() {
		if f := st.next.Files[p]; f.Kind == promcfg.KindRules {
			_, root, err := s.hidden(f.Content)
			if err != nil {
				skipped = append(skipped, p)
				continue
			}
			files = append(files, file{p, s.readGroups(root)})
		}
	}
	return map[string]any{"version": st.version, "files": files, "skipped": skipped, "patterns": st.next.Patterns(promcfg.KindRules)}, nil
}

func (s *Server) putRule(r *request) (any, error) {
	var in struct {
		Version     int64
		File, Group string
		Index       int // -1 adds a rule. The group is created when needed.
		Rule        rule
	}
	if err := r.decode(&in); err != nil {
		return nil, err
	}
	v := in.Rule
	if in.Group == "" || v.Name == "" || v.Expr == "" || (v.Type != "alert" && v.Type != "record") {
		return nil, bad("a rule needs a group, a name and an expression")
	}
	if s.kind(in.File) != promcfg.KindRules {
		return nil, bad("prometheus.yml does not load rules from this path")
	}
	return s.edit(r, in.Version, in.File, in.Index < 0, func(root *yaml.Node) error {
		groups := yamledit.Get(root, "groups")
		if groups == nil || groups.Kind != yaml.SequenceNode {
			groups = yamledit.Seq()
			yamledit.Set(root, "groups", groups)
		}
		var g *yaml.Node
		if i := findBy(groups, "name", in.Group); i >= 0 {
			g = groups.Content[i]
		} else if in.Index < 0 {
			g = yamledit.Map()
			yamledit.Set(g, "name", yamledit.Str(in.Group))
			groups.Content = append(groups.Content, g)
		} else {
			return store.ErrNotFound
		}
		rules := yamledit.Get(g, "rules")
		if rules == nil || rules.Kind != yaml.SequenceNode {
			rules = yamledit.Seq()
			yamledit.Set(g, "rules", rules)
		}
		var n *yaml.Node
		if in.Index < 0 {
			n = yamledit.Map()
			rules.Content = append(rules.Content, n)
		} else if in.Index < len(rules.Content) {
			n = rules.Content[in.Index]
		} else {
			return store.ErrNotFound
		}
		fillRule(n, v)
		return nil
	})
}

func fillRule(n *yaml.Node, v rule) {
	if v.Type == "alert" {
		yamledit.Set(n, "record", nil)
		setText(n, "alert", v.Name)
	} else {
		yamledit.Set(n, "alert", nil)
		setText(n, "record", v.Name)
		v.For, v.KeepFiring, v.Annotations = "", "", nil
	}
	setText(n, "expr", v.Expr)
	setText(n, "for", v.For)
	setText(n, "keep_firing_for", v.KeepFiring)
	setMap(n, "labels", v.Labels)
	setMap(n, "annotations", v.Annotations)
}

func (s *Server) deleteRule(r *request) (any, error) {
	var in struct {
		Version           int64
		File, Group, Name string
		Index             int
	}
	if err := r.decode(&in); err != nil {
		return nil, err
	}
	if s.kind(in.File) != promcfg.KindRules {
		return nil, store.ErrNotFound
	}
	return s.edit(r, in.Version, in.File, false, func(root *yaml.Node) error {
		groups := yamledit.Get(root, "groups")
		i := findBy(groups, "name", in.Group)
		if i < 0 {
			return store.ErrNotFound
		}
		rules := yamledit.Get(groups.Content[i], "rules")
		if in.Index < 0 || in.Index >= len(items(rules)) {
			return store.ErrNotFound
		}
		n := rules.Content[in.Index]
		if scalar(n, "alert") != in.Name && scalar(n, "record") != in.Name {
			return store.ErrNotFound
		}
		if len(rules.Content) == 1 {
			remove(groups, i) // A group without rules has no use.
		} else {
			remove(rules, in.Index)
		}
		return nil
	})
}
