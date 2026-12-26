package promql

import (
	"strings"
	"testing"
)

func TestSplit(t *testing.T) {
	for _, c := range [][5]string{ // source, value, operator, number, after
		{`up == 0`, `up`, `==`, `0`, ``},
		{"x{a=\"b\"} * 100 > 85\nunless on (ip) y:info", "x{a=\"b\"} * 100\nunless on (ip) y:info", `>`, `85`, "\nunless on (ip) y:info"},
		{`(max by (i) (lag)) > 120 and on (i) max by (i) (r) == 1`, `(max by (i) (lag)) and on (i) max by (i) (r) == 1`, `>`, `120`, ` and on (i) max by (i) (r) == 1`},
		{`(rate(x[5m]) >= 1e3)`, `(rate(x[5m]))`, `>=`, `1e3`, `)`},
		{`temp < -5`, `temp`, `<`, `-5`, ``},
		{`rate(x[5m])`, `rate(x[5m])`, ``, ``, ``},
		{`a != b`, `a != b`, ``, ``, ``},
		{`up == bool 0`, `up == bool 0`, ``, ``, ``},
	} {
		v, err := Split(c[0], false)
		if err != nil || v.Expr != c[1] || v.Op != c[2] || v.Number != c[3] || v.After != c[4] {
			t.Errorf("%s: %+v %v", c[0], v, err)
		}
		if v.Op != "" && v.Before+v.Number+v.After != c[0] {
			t.Errorf("%s: the parts do not add up: %+v", c[0], v)
		}
	}
	if v, _ := Split("a - b", false); v.Before != "(a - b)" {
		t.Error(v)
	}
}

func TestScope(t *testing.T) {
	for _, c := range [][3]string{ // source, only, rest
		{`up == 0`, `up{service="A"} == 0`, `up{service!="A"} == 0`},
		{`rate(x{ mode="idle" }[5m]) > 1`, `rate(x{service="A",  mode="idle" }[5m]) > 1`, `rate(x{service!="A",  mode="idle" }[5m]) > 1`},
		{`{__name__="x"} > 1`, `{service="A", __name__="x"} > 1`, `{service!="A", __name__="x"} > 1`},
		{`x{} offset 5m > 1`, `x{service="A"} offset 5m > 1`, `x{service!="A"} offset 5m > 1`},
		{"a / b > 1\nunless on (ip) host:info", "a{service=\"A\"} / b{service=\"A\"} > 1\nunless on (ip) host:info", "a{service!=\"A\"} / b{service!=\"A\"} > 1\nunless on (ip) host:info"},
		{`x{service!="B"} > 1`, `x{service="A", service!="B"} > 1`, `x{service!="A", service!="B"} > 1`},
	} {
		s, err := Scope(c[0], "service", []string{"A"}, false)
		if err != nil || s.Only != c[1] || s.Rest != c[2] {
			t.Errorf("%s: %+v %v", c[0], s, err)
		}
	}
	s, err := Scope(`up == 0`, "instance", []string{"10.0.0.1:9100", `a"b`}, false)
	if err != nil || s.Only != `up{instance=~"10\\.0\\.0\\.1:9100|a\"b"} == 0` {
		t.Fatalf("%+v %v", s, err)
	}
	for _, src := range []string{`up{service="B"} == 0`, `up{service!="A"} == 0`, `vector(1) > 0`, `sum(`} {
		if s, err := Scope(src, "service", []string{"A"}, false); err == nil {
			t.Errorf("%s: %+v", src, s)
		}
	}
}

func TestWithin(t *testing.T) {
	s, err := Scope("a / b > 1", "service", []string{"A", "B"}, false)
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.Within("env", []string{"prd"}, false)
	if err != nil || w.Rest != s.Rest ||
		w.Only != `a{env="prd", service=~"A|B"} / b{env="prd", service=~"A|B"} > 1` ||
		w.Kept != `a{env!="prd", service=~"A|B"} / b{env!="prd", service=~"A|B"} > 1` {
		t.Fatalf("%+v %v", w, err)
	}
	// Every pair of values belongs to exactly one of the three.
	for _, service := range []string{"A", "B", "C", ""} {
		for _, env := range []string{"prd", "uat", ""} {
			n := 0
			for _, src := range []string{w.Only, w.Kept, w.Rest} {
				root, _ := Parse(src, false)
				hit := true
				for _, m := range subjects(root)[0].LabelMatchers {
					hit = hit && m.Matches(map[string]string{"service": service, "env": env, "__name__": "a"}[m.Name])
				}
				if hit {
					n++
				}
			}
			if n != 1 {
				t.Errorf("%q %q is in %d rules", service, env, n)
			}
		}
	}
}

func TestDifferences(t *testing.T) {
	d := Differences([]string{`x{m="i",s!="A"} > 1`, `x{m="i",s="A"} > 5`}, false)
	if strings.Join(d[0], ",") != `s!="A"` || strings.Join(d[1], ",") != `s="A"` {
		t.Fatal(d)
	}
}

// Scope proves its own result. This looks for input that makes it panic or
// return text that does not parse.
func FuzzScope(f *testing.F) {
	f.Add("x{a=\"b\"}[5m:1m] offset 1m > 1 # note", "service", "A")
	f.Add("sum by (a) (rate(b{}[5m])) unless on (c) d", "a.b", "x|\"y")
	f.Fuzz(func(t *testing.T, src, label, value string) {
		if s, err := Scope(src, label, []string{value}, false); err == nil {
			for _, x := range []string{s.Only, s.Rest} {
				if _, err := Parse(x, false); err != nil {
					t.Fatalf("%q: %v", x, err)
				}
			}
		}
		if v, err := Split(src, false); err == nil && v.Op != "" && v.Before+v.Number+v.After != src {
			t.Fatalf("%q: %+v", src, v)
		}
	})
}
