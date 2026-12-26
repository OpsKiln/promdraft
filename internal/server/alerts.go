package server

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/OpsKiln/promdraft/internal/promcfg"
	"github.com/OpsKiln/promdraft/internal/promql"
	"github.com/OpsKiln/promdraft/internal/publish"
	"github.com/OpsKiln/promdraft/internal/store"
	"github.com/OpsKiln/promdraft/internal/yamledit"
)

const maxSeries = 2000

// live waits for a free place, so that the editors together cannot flood
// Prometheus with queries.
func (s *Server) live(ctx context.Context, fn func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	select {
	case s.queries <- struct{}{}:
		defer func() { <-s.queries }()
		return fn(ctx)
	case <-ctx.Done():
		return fail(http.StatusServiceUnavailable, "too many queries at the same time, try again")
	}
}

// liveError shows the text of Prometheus, without the secrets of the config.
func (s *Server) liveError(err error) error {
	msg := err.Error()
	if st, e := s.load(); e == nil {
		msg = st.secrets.Hide(msg)
	}
	return fail(http.StatusBadGateway, msg)
}

// metrics finds metric names for the alert form.
func (s *Server) metrics(r *request) (any, error) {
	var all []publish.Metric
	err := s.live(r.Context(), func(ctx context.Context) (err error) {
		all, err = s.prom.Metrics(ctx)
		return err
	})
	if err != nil {
		return nil, s.liveError(err)
	}
	words := strings.Fields(strings.ToLower(r.URL.Query().Get("find")))
	found, total := []publish.Metric{}, 0
next:
	for _, m := range all {
		text := strings.ToLower(m.Name + " " + m.Help)
		for _, w := range words {
			if !strings.Contains(text, w) {
				continue next
			}
		}
		if total++; len(found) < 50 {
			found = append(found, m)
		}
	}
	return map[string]any{"metrics": found, "total": total, "all": len(all)}, nil
}

// query shows the current values of the part that an alert compares.
func (s *Server) query(r *request) (any, error) {
	var in struct{ Expr string }
	if err := r.decode(&in); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Expr) == "" || len(in.Expr) > 20_000 {
		return nil, bad("write an expression first")
	}
	v, err := promql.Split(in.Expr, s.cfg.ExperimentalPromQL)
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, err.Error())
	}
	var rows []publish.Series
	err = s.live(r.Context(), func(ctx context.Context) (err error) {
		rows, err = s.prom.Query(ctx, v.Expr)
		return err
	})
	if err != nil {
		return nil, s.liveError(err)
	}
	total := len(rows)
	if total > maxSeries {
		rows = rows[:maxSeries]
	}
	return map[string]any{"value": v, "series": rows, "total": total}, nil
}

var labelName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// staticLabels collects the labels that the scrape jobs set on their targets.
func (s *Server) staticLabels(st *state) map[string][]string {
	out := map[string][]string{}
	for _, p := range st.next.Paths() {
		f := st.next.Files[p]
		if f.Kind != promcfg.KindMain && f.Kind != promcfg.KindScrape {
			continue
		}
		_, root, err := s.hidden(f.Content)
		if err != nil {
			continue
		}
		for _, j := range readJobs(p, root) {
			for _, g := range j.Static {
				for k, v := range g.Labels {
					if labelName.MatchString(k) && !strings.HasPrefix(k, "__") && !slices.Contains(out[k], v) {
						out[k] = append(out[k], v)
					}
				}
			}
		}
	}
	return out
}

type scopeInput struct {
	Expr, Label string
	Values      []string
}

func (in *scopeInput) check() error {
	if len(in.Expr) > 20_000 || len(in.Values) > 200 {
		return bad("the rule or the list of values is too long")
	}
	if in.Label != "" && (!labelName.MatchString(in.Label) || strings.HasPrefix(in.Label, "__")) {
		return bad("this is not a label name")
	}
	return nil
}

// scopeRule prepares a separate setting: which labels and values exist, what
// both rules will look like, and whether they really divide the series.
func (s *Server) scopeRule(r *request) (any, error) {
	var in scopeInput
	if err := r.decode(&in); err != nil {
		return nil, err
	}
	if err := in.check(); err != nil {
		return nil, err
	}
	st, err := s.load()
	if err != nil {
		return nil, err
	}
	selectors, err := promql.Selectors(in.Expr, s.cfg.ExperimentalPromQL)
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, err.Error())
	}
	if len(selectors) == 0 {
		return nil, bad("this expression has no metric to split")
	}
	static := s.staticLabels(st)
	labels := []string{}
	for k := range static {
		labels = append(labels, k)
	}
	slices.Sort(labels)
	if !slices.Contains(labels, "instance") {
		labels = append(labels, "instance")
	}
	values := slices.Clone(static[in.Label])
	out := map[string]any{"live": false, "labels": labels, "values": values}

	var scoped *promql.Scoped
	if in.Label != "" && len(in.Values) > 0 {
		if scoped, err = promql.Scope(in.Expr, in.Label, in.Values, s.cfg.ExperimentalPromQL); err != nil {
			return nil, fail(http.StatusUnprocessableEntity, err.Error())
		}
		v, err := promql.Split(scoped.Only, s.cfg.ExperimentalPromQL)
		if err != nil {
			return nil, err
		}
		out["value"], out["rest"] = v, scoped.Rest
	}
	// Prometheus knows more labels and values than the file. Without an answer
	// the form still works with those of the file.
	_ = s.live(r.Context(), func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		names, err := s.prom.LabelNames(ctx, selectors)
		if err != nil {
			return err
		}
		if len(names) > 0 { // Labels that these series don't have would match nothing.
			labels = slices.DeleteFunc(names, func(n string) bool { return !labelName.MatchString(n) || strings.HasPrefix(n, "__") })
			first := func(n string) int {
				if _, ok := static[n]; ok || n == "instance" {
					return 0
				}
				return 1
			}
			slices.SortFunc(labels, func(a, b string) int {
				if d := first(a) - first(b); d != 0 {
					return d
				}
				return strings.Compare(a, b)
			})
			out["labels"] = labels
		}
		if in.Label != "" {
			found, err := s.prom.LabelValues(ctx, in.Label, selectors)
			if err != nil {
				return err
			}
			if len(names) > 0 {
				values = found
			}
			out["values"] = values
		}
		if scoped != nil {
			series, shared := -1, 0
			for i, sel := range scoped.OnlySelectors {
				n, err := s.prom.Number(ctx, "count("+sel+")")
				if err != nil {
					return err
				}
				if series < 0 || n < series {
					series = n
				}
				if in.Label != "instance" {
					n, err := s.prom.Number(ctx, fmt.Sprintf("count(count by (instance) (%s) and count by (instance) (%s))", sel, scoped.RestSelectors[i]))
					if err != nil {
						return err
					}
					shared = max(shared, n)
				}
			}
			out["series"], out["shared"] = series, shared
		}
		out["live"] = true
		return nil
	})
	slices.Sort(values)
	return out, nil
}

// splitRule adds a rule for some label values and takes them out of the
// original rule, so that no series is checked twice.
func (s *Server) splitRule(r *request) (any, error) {
	var in struct {
		Version                  int64
		File, Group, Name, Label string
		Index                    int
		Values                   []string
		Rule                     rule
	}
	if err := r.decode(&in); err != nil {
		return nil, err
	}
	if err := (&scopeInput{in.Rule.Expr, in.Label, in.Values}).check(); err != nil {
		return nil, err
	}
	if in.Label == "" || in.Rule.Expr == "" {
		return nil, bad("choose a label and its values")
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
		if in.Index < 0 || in.Index >= len(items(rules)) || scalar(rules.Content[in.Index], "alert") != in.Name {
			return store.ErrNotFound
		}
		base := rules.Content[in.Index]
		scoped, err := promql.Scope(scalar(base, "expr"), in.Label, in.Values, s.cfg.ExperimentalPromQL)
		if err != nil {
			return fail(http.StatusUnprocessableEntity, err.Error())
		}
		n := yamledit.Copy(base)
		in.Rule.Type, in.Rule.Name = "alert", in.Name
		fillRule(n, in.Rule)
		setText(base, "expr", scoped.Rest)
		rules.Content = slices.Insert(rules.Content, in.Index+1, n)
		return nil
	})
}
