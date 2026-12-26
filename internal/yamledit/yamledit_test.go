package yamledit

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

const doc = `# Main config
global:
  scrape_interval: 15s   # default

rule_files: ["rules/*.yml"]

scrape_configs:
  # The first job
  - job_name: 'node' # quoted
    scrape_interval: 30s
    static_configs:
      - targets:
          - a:9100 # rack 1
          - b:9100
          # spare comment
        labels: {env: prod}

  # The second job
  - job_name: api
    metrics_path: /m
    static_configs:
    - targets: ["x:1", "y:2"]  # inline

# Tail comment
alerting:
  alertmanagers: []
`

func parse(t *testing.T, s string) *yaml.Node {
	t.Helper()
	n, err := Parse([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return Clone(n)
}

func update(t *testing.T, src string, edit func(root *yaml.Node)) string {
	t.Helper()
	root := parse(t, src)
	edit(root)
	out, err := Update([]byte(src), root)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	return string(out)
}

func job(root *yaml.Node, i int) *yaml.Node { return Get(root, "scrape_configs").Content[i] }

func eq(t *testing.T, got, want string) {
	t.Helper()
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestNoChangeKeepsBytes(t *testing.T) {
	eq(t, update(t, doc, func(*yaml.Node) {}), doc)
}

func TestScalarKeepsQuotesAndComment(t *testing.T) {
	got := update(t, doc, func(r *yaml.Node) { Set(job(r, 0), "job_name", Str("nodes")) })
	eq(t, got, strings.Replace(doc, "'node' # quoted", "'nodes' # quoted", 1))
}

func TestAddAndRemoveTarget(t *testing.T) {
	got := update(t, doc, func(r *yaml.Node) {
		targets := Get(Get(job(r, 0), "static_configs").Content[0], "targets")
		targets.Content = append(targets.Content[:1:1], Str("c:9100"))
	})
	eq(t, got, strings.Replace(doc, "          - b:9100\n", "          - c:9100\n", 1))
}

func TestInlineListStaysInline(t *testing.T) {
	got := update(t, doc, func(r *yaml.Node) {
		targets := Get(Get(job(r, 1), "static_configs").Content[0], "targets")
		targets.Content = append(targets.Content, Str("z:3"))
	})
	if !strings.Contains(got, `- targets: ["x:1", "y:2", "z:3"] # inline`) && !strings.Contains(got, `- targets: ["x:1", "y:2", 'z:3'] # inline`) && !strings.Contains(got, `- targets: ["x:1", "y:2", z:3] # inline`) {
		t.Fatal(got)
	}
}

func TestDeleteJobTakesItsComment(t *testing.T) {
	got := update(t, doc, func(r *yaml.Node) {
		s := Get(r, "scrape_configs")
		s.Content = s.Content[:1]
	})
	if strings.Contains(got, "second job") || strings.Contains(got, "api") {
		t.Fatal(got)
	}
	for _, keep := range []string{"# The first job", "# Tail comment", "# spare comment", "# rack 1"} {
		if !strings.Contains(got, keep) {
			t.Fatalf("lost %q:\n%s", keep, got)
		}
	}
}

func TestInsertInTheMiddle(t *testing.T) {
	src := "rules:\n  # one\n  - alert: A\n    expr: up == 0 # why\n\n  # two\n  - alert: B\n    expr: down\n"
	got := update(t, src, func(root *yaml.Node) {
		rules := Get(root, "rules")
		n := Copy(rules.Content[0])
		Set(n, "expr", Str("x"))
		Set(rules.Content[0], "expr", Str("y"))
		rules.Content = slices.Insert(rules.Content, 1, n)
	})
	eq(t, got, "rules:\n  # one\n  - alert: A\n    expr: y # why\n\n  - alert: A\n    expr: x\n\n  # two\n  - alert: B\n    expr: down\n")
}

func TestInsertTwoInTheMiddle(t *testing.T) {
	src := "rules:\n  - alert: A\n    expr: a\n\n  # two\n  - alert: B\n    expr: b # why\n"
	got := update(t, src, func(root *yaml.Node) {
		rules := Get(root, "rules")
		x, y := Copy(rules.Content[0]), Copy(rules.Content[0])
		Set(x, "expr", Str("x"))
		Set(y, "expr", Str("y"))
		rules.Content = slices.Insert(rules.Content, 1, x, y)
	})
	eq(t, got, "rules:\n  - alert: A\n    expr: a\n\n  - alert: A\n    expr: x\n\n  - alert: A\n    expr: y\n\n  # two\n  - alert: B\n    expr: b # why\n")
}

func TestDeleteFirstJob(t *testing.T) {
	got := update(t, doc, func(r *yaml.Node) {
		s := Get(r, "scrape_configs")
		s.Content = s.Content[1:]
	})
	if strings.Contains(got, "rack 1") || !strings.Contains(got, "# The second job\n  - job_name: api") {
		t.Fatal(got)
	}
}

func TestAppendJob(t *testing.T) {
	got := update(t, doc, func(r *yaml.Node) {
		j := Map()
		Set(j, "job_name", Str("new"))
		s := Get(r, "scrape_configs")
		s.Content = append(s.Content, j)
	})
	if !strings.Contains(got, "# inline\n  - job_name: new\n\n# Tail comment") {
		t.Fatal(got)
	}
}

func TestRemoveFirstKeyOfItem(t *testing.T) {
	src := "groups:\n  - name: a\n    rules:\n      - alert: X\n        # why\n        expr: up == 0\n        for: 1m\n"
	got := update(t, src, func(r *yaml.Node) {
		rule := Get(Get(r, "groups").Content[0], "rules").Content[0]
		Set(rule, "alert", nil)
		Set(rule, "record", Str("x:y"))
	})
	if !strings.Contains(got, "      - expr: up == 0\n        for: 1m\n        record: x:y\n") {
		t.Fatal(got)
	}
}

func TestLiteralBlockWithHash(t *testing.T) {
	src := "groups:\n  - name: a\n    rules:\n      - alert: X\n        expr: |\n          up\n          # promql comment\n        for: 1m\n"
	got := update(t, src, func(r *yaml.Node) {
		rule := Get(Get(r, "groups").Content[0], "rules").Content[0]
		Set(rule, "expr", Str("up == 0\n"))
	})
	eq(t, got, strings.Replace(src, "          up\n          # promql comment\n", "          up == 0\n", 1))
}

func TestEmptyAndNullContainers(t *testing.T) {
	for _, src := range []string{"", "# only a comment\n", "groups:\n", "groups: []\n", "groups: [] # none\n"} {
		root := Map()
		g := Map()
		Set(g, "name", Str("a"))
		Set(root, "groups", Seq(g))
		out, err := Update([]byte(src), root)
		if err != nil {
			t.Fatalf("%q: %v", src, err)
		}
		if !strings.Contains(string(out), "- name: a") {
			t.Fatalf("%q -> %q", src, out)
		}
	}
}

func TestRemoveLastItem(t *testing.T) {
	got := update(t, "a: 1\nlist:\n  - x\nb: 2\n", func(r *yaml.Node) { Set(r, "list", Seq()) })
	eq(t, got, "a: 1\nlist: []\nb: 2\n")
}

func TestCRLFAndMissingFinalNewline(t *testing.T) {
	got := update(t, "a: 1\r\nb:\r\n  - x", func(r *yaml.Node) {
		s := Get(r, "b")
		s.Content = append(s.Content, Str("y"))
	})
	eq(t, got, "a: 1\r\nb:\r\n  - x\r\n  - y")
}

func TestUnicodeColumns(t *testing.T) {
	got := update(t, "groups:\n  - {name: ก}\n  - name: ข\n    x: \"ทดสอบ\" # หมายเหตุ\n", func(r *yaml.Node) {
		Set(Get(r, "groups").Content[1], "x", Str("ใหม่"))
	})
	eq(t, got, "groups:\n  - {name: ก}\n  - name: ข\n    x: \"ใหม่\" # หมายเหตุ\n")
}

func TestFlowRootIsRefused(t *testing.T) {
	root := parse(t, `{"a": 1}`)
	Set(root, "a", Str("b"))
	if _, err := Update([]byte(`{"a": 1}`), root); err == nil {
		t.Fatal("expected an error")
	}
}

func TestSecondDocumentIsRefused(t *testing.T) {
	if _, err := Parse([]byte("a: 1\n---\nb: 2\n")); err == nil {
		t.Fatal("expected an error")
	}
}

// Every edit must have exactly the requested meaning, or fail.
// This key never reads back as written, so the edit can't succeed. It must stop
// early and not add the key again and again.
func TestUpdateStopsWithoutProgress(t *testing.T) {
	src := "!loain9c;;;;;;; M:"
	target, err := Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	Set(target, ":\x19\x196\x00\x00\x00::\x19:::::\x00 \x00", Str("?\t\t\n\t\t\n"))
	start := time.Now()
	if _, err := Update([]byte(src), target); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("got %v, want ErrUnsafe", err)
	}
	if d := time.Since(start); d > time.Second/2 {
		t.Fatalf("took %v", d)
	}
}

func FuzzUpdate(f *testing.F) {
	f.Add(doc, "api", "v")
	f.Add("a:\n- b: 1\n  c: |\n    x\n    # y\n- d\n", "a", "# x")
	f.Fuzz(func(t *testing.T, src, key, val string) {
		defer func(start time.Time) {
			if d := time.Since(start); d > time.Second {
				t.Errorf("took %v", d)
			}
		}(time.Now())
		root, err := Parse([]byte(src))
		if err != nil || root == nil || root.Kind != yaml.MappingNode {
			return
		}
		target := Clone(root)
		Set(target, key, Str(val))
		want, err := meaning(target)
		if err != nil {
			return
		}
		out, err := Update([]byte(src), target)
		if err != nil {
			return
		}
		n, err := Parse(out)
		if err != nil {
			t.Fatalf("broken output: %v\n%q", err, out)
		}
		got, _ := meaning(n)
		_ = want
		if !same(n, target) {
			t.Fatalf("meaning changed: %v != %v", got, want)
		}
	})
}
