// Package promql changes small parts of an expression and keeps the rest of its
// text. Every change is parsed again and compared with what was wanted.
package promql

import (
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
)

// Value is the part of an alert that is compared with a number. Before + a
// number + After is the complete alert. Op and Number are empty when the
// expression has no such comparison; then Before needs an operator as well.
type Value struct {
	Expr   string `json:"expr"`
	Op     string `json:"op"`
	Number string `json:"number"`
	Before string `json:"before"`
	After  string `json:"after"`
}

// Parse checks an expression with the options of the server.
func Parse(src string, experimental bool) (parser.Expr, error) {
	return parser.NewParser(parser.Options{EnableExperimentalFunctions: experimental}).ParseExpr(src)
}

// Split finds the number that decides when an alert fires.
func Split(src string, experimental bool) (Value, error) {
	root, err := Parse(src, experimental)
	if err != nil {
		return Value{}, err
	}
	whole := Value{Expr: src, Before: src}
	if _, ok := root.(*parser.BinaryExpr); ok {
		whole.Before = "(" + src + ")"
	}
	e := root
	for {
		switch n := e.(type) {
		case *parser.ParenExpr:
			e = n.Expr
			continue
		case *parser.BinaryExpr:
			if n.Op == parser.LAND || n.Op == parser.LUNLESS {
				e = n.LHS
				continue
			}
			num, ok := n.RHS.(*parser.NumberLiteral)
			if !ok || !n.Op.IsComparisonOperator() || n.ReturnBool || n.LHS.Type() != parser.ValueTypeVector {
				return whole, nil
			}
			left, from, to := int(n.LHS.PositionRange().End), int(num.PosRange.Start), int(num.PosRange.End)
			if left > from || from >= to || to > len(src) {
				return whole, nil
			}
			v := Value{Expr: src[:left] + src[to:], Op: n.Op.String(), Number: src[from:to], Before: src[:from], After: src[to:]}
			// The rest must still be an expression, and the cut must be exact.
			if _, err := Parse(v.Expr, experimental); err != nil || strings.TrimSpace(src[left:from]) != v.Op {
				return whole, nil
			}
			return v, nil
		}
		return whole, nil
	}
}

// Scoped is one alert that became two, or three with Within.
type Scoped struct {
	Only string // The expression for the chosen label values.
	Rest string // The expression for everything else.
	// Kept covers the chosen values outside the second label, such as the
	// other environments of the same service. Empty without Within.
	Kept string
	// Selectors that got the label, for each expression.
	OnlySelectors, RestSelectors, KeptSelectors []string
}

// ErrNoOverlap means that the rule never covered the chosen values.
var ErrNoOverlap = errors.New("this rule already excludes some of these values")

// Scope splits an expression by the values of one label.
func Scope(src, label string, values []string, experimental bool) (*Scoped, error) {
	if len(values) == 0 {
		return nil, errors.New("choose at least one value")
	}
	only, rest := labels.MatchEqual, labels.MatchNotEqual
	value := values[0]
	if len(values) > 1 {
		only, rest = labels.MatchRegexp, labels.MatchNotRegexp
		quoted := make([]string, len(values))
		for i, v := range values {
			quoted[i] = regexp.QuoteMeta(v)
		}
		value = strings.Join(quoted, "|")
	}
	root, err := Parse(src, experimental)
	if err != nil {
		return nil, err
	}
	for _, s := range subjects(root) {
		for _, m := range s.LabelMatchers {
			if m.Name == label && !slices.ContainsFunc(values, m.Matches) {
				return nil, ErrNoOverlap
			}
		}
	}
	out := &Scoped{}
	if out.Only, out.OnlySelectors, err = restrict(src, root, only, label, value, experimental); err != nil {
		return nil, err
	}
	out.Rest, out.RestSelectors, err = restrict(src, root, rest, label, value, experimental)
	return out, err
}

// Within narrows Only to some values of a second label. A selector cannot say
// "not both", so the part that falls out becomes an expression of its own.
func (s *Scoped) Within(label string, values []string, experimental bool) (*Scoped, error) {
	n, err := Scope(s.Only, label, values, experimental)
	if err != nil {
		return nil, err
	}
	return &Scoped{Only: n.Only, OnlySelectors: n.OnlySelectors, Kept: n.Rest, KeptSelectors: n.RestSelectors, Rest: s.Rest, RestSelectors: s.RestSelectors}, nil
}

// subjects returns the selectors that decide what an alert is about. The right
// side of "and" and "unless" only filters the left side, and often uses a metric
// that does not have the same labels, so it stays as it is.
func subjects(n parser.Node) []*parser.VectorSelector {
	switch e := n.(type) {
	case *parser.VectorSelector:
		return []*parser.VectorSelector{e}
	case *parser.BinaryExpr:
		if e.Op == parser.LAND || e.Op == parser.LUNLESS {
			return subjects(e.LHS)
		}
	}
	var out []*parser.VectorSelector
	for _, c := range parser.Children(n) {
		out = append(out, subjects(c)...)
	}
	return out
}

var metricName = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*`)

func restrict(src string, root parser.Expr, t labels.MatchType, label, value string, experimental bool) (string, []string, error) {
	unsafe := errors.New("this expression cannot be split automatically, add the label by hand")
	m, err := labels.NewMatcher(t, label, value)
	if err != nil {
		return "", nil, err
	}
	list := subjects(root)
	if len(list) == 0 {
		return "", nil, errors.New("this expression has no metric to split")
	}
	slices.SortFunc(list, func(a, b *parser.VectorSelector) int { return int(b.PosRange.Start - a.PosRange.Start) })
	out := src
	for _, s := range list { // From the end, so that earlier positions stay right.
		at := int(s.PosRange.Start)
		if at < 0 || at > len(out) {
			return "", nil, unsafe
		}
		at += len(metricName.FindString(out[at:]))
		tail := strings.TrimLeft(out[at:], " \t\r\n")
		if !strings.HasPrefix(tail, "{") {
			out = out[:at] + "{" + m.String() + "}" + out[at:]
			continue
		}
		open := len(out) - len(tail) + 1
		sep := ", "
		if strings.HasPrefix(strings.TrimLeft(out[open:], " \t\r\n"), "}") {
			sep = ""
		}
		out = out[:open] + m.String() + sep + out[open:]
	}
	// Proof: without the new matcher it is the same expression as before.
	next, err := Parse(out, experimental)
	if err != nil {
		return "", nil, unsafe
	}
	var selectors []string
	for _, s := range subjects(next) {
		if text := selector(s); !slices.Contains(selectors, text) {
			selectors = append(selectors, text)
		}
		i := slices.IndexFunc(s.LabelMatchers, func(x *labels.Matcher) bool { return x.Type == t && x.Name == label && x.Value == value })
		if i < 0 {
			return "", nil, unsafe
		}
		s.LabelMatchers = slices.Delete(slices.Clone(s.LabelMatchers), i, i+1)
	}
	if next.String() != root.String() {
		return "", nil, unsafe
	}
	return out, selectors, nil
}

// Selectors returns the selectors that decide what an alert is about.
func Selectors(src string, experimental bool) ([]string, error) {
	root, err := Parse(src, experimental)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, s := range subjects(root) {
		if text := selector(s); !slices.Contains(out, text) {
			out = append(out, text)
		}
	}
	return out, nil
}

func selector(s *parser.VectorSelector) string {
	parts := make([]string, len(s.LabelMatchers))
	for i, m := range s.LabelMatchers {
		parts[i] = m.String()
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// Differences describes how rules with the same name divide their targets, such
// as `service="web"`. Conditions that all of them share are left out.
func Differences(list []string, experimental bool) [][]string {
	out := make([][]string, len(list))
	seen := map[string]int{}
	for i, src := range list {
		root, err := Parse(src, experimental)
		if err != nil {
			continue
		}
		for _, s := range subjects(root) {
			for _, m := range s.LabelMatchers {
				if text := m.String(); m.Name != labels.MetricName && !slices.Contains(out[i], text) {
					out[i] = append(out[i], text)
					seen[text]++
				}
			}
		}
	}
	for i := range out {
		out[i] = slices.DeleteFunc(out[i], func(t string) bool { return seen[t] == len(list) })
	}
	return out
}
