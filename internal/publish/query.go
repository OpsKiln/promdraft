package publish

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Series is one result of a query.
type Series struct {
	Labels map[string]string `json:"labels"`
	Value  string            `json:"value"`
}

// read calls one of the read-only endpoints. The answer has a size limit,
// because an expression can match every series that Prometheus has.
func (p *Prometheus) read(ctx context.Context, uri string, form url.Values, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	res, err := p.send(ctx, http.MethodPost, uri, form)
	if err != nil {
		return errors.New("Prometheus did not answer")
	}
	if res.StatusCode == http.StatusMethodNotAllowed { // Label values only accept GET.
		res.Body.Close()
		if res, err = p.do(ctx, http.MethodGet, uri+"?"+form.Encode()); err != nil {
			return errors.New("Prometheus did not answer")
		}
	}
	defer res.Body.Close()
	const limit = 16 << 20
	body, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return errors.New("Prometheus stopped before the answer was complete")
	}
	if len(body) > limit {
		return errors.New("the answer is too large, add labels to the expression")
	}
	var a struct {
		Status, Error string
		Data          json.RawMessage
	}
	if err := json.Unmarshal(body, &a); err != nil || (a.Status != "success" && a.Error == "") {
		return fmt.Errorf("Prometheus answered %d without a result", res.StatusCode)
	}
	if a.Error != "" {
		return errors.New("Prometheus: " + a.Error)
	}
	return json.Unmarshal(a.Data, out)
}

// Query runs an expression for the current moment.
func (p *Prometheus) Query(ctx context.Context, expr string) ([]Series, error) {
	var d struct {
		ResultType string
		Result     json.RawMessage
	}
	if err := p.read(ctx, "/api/v1/query", url.Values{"query": {expr}, "timeout": {"10s"}}, &d); err != nil {
		return nil, err
	}
	type sample [2]any
	out := []Series{}
	switch d.ResultType {
	case "vector":
		var rows []struct {
			Metric map[string]string
			Value  sample
		}
		if err := json.Unmarshal(d.Result, &rows); err != nil {
			return nil, err
		}
		for _, r := range rows {
			if v, ok := r.Value[1].(string); ok { // Native histograms have no single value.
				out = append(out, Series{r.Metric, v})
			}
		}
	case "scalar":
		var v sample
		if err := json.Unmarshal(d.Result, &v); err != nil {
			return nil, err
		}
		if s, ok := v[1].(string); ok {
			out = append(out, Series{map[string]string{}, s})
		}
	default:
		return nil, errors.New("an alert needs one value for each series; use a function such as rate() around a range")
	}
	return out, nil
}

// Number runs an expression that returns one number. No result counts as 0.
func (p *Prometheus) Number(ctx context.Context, expr string) (int, error) {
	rows, err := p.Query(ctx, expr)
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	v, err := strconv.ParseFloat(rows[0].Value, 64)
	return int(v), err
}

// LabelNames lists the labels of the series that match one of the selectors.
func (p *Prometheus) LabelNames(ctx context.Context, selectors []string) ([]string, error) {
	var out []string
	return out, p.read(ctx, "/api/v1/labels", url.Values{"match[]": selectors}, &out)
}

// LabelValues lists the values of a label. The name must be a valid label name.
func (p *Prometheus) LabelValues(ctx context.Context, name string, selectors []string) ([]string, error) {
	var out []string
	return out, p.read(ctx, "/api/v1/label/"+name+"/values", url.Values{"match[]": selectors}, &out)
}

// Metric describes one metric name.
type Metric struct {
	Name string `json:"name"`
	Type string `json:"type,omitempty"`
	Help string `json:"help,omitempty"`
}

// Metrics lists every metric name, at most once a minute.
func (p *Prometheus) Metrics(ctx context.Context) ([]Metric, error) {
	p.metricsMu.Lock()
	defer p.metricsMu.Unlock()
	if time.Since(p.metricsAt) < time.Minute {
		return p.metrics, nil
	}
	names, err := p.LabelValues(ctx, "__name__", nil)
	if err != nil {
		return nil, err
	}
	var about map[string][]Metric
	_ = p.read(ctx, "/api/v1/metadata", url.Values{"limit_per_metric": {"1"}}, &about) // Only a help text.
	list := make([]Metric, len(names))
	for i, n := range names {
		list[i].Name = n
		for _, suffix := range []string{"", "_total", "_bucket", "_count", "_sum"} {
			if a := about[strings.TrimSuffix(n, suffix)]; len(a) > 0 {
				list[i].Type, list[i].Help = a[0].Type, a[0].Help
				break
			}
		}
	}
	p.metrics, p.metricsAt = list, time.Now()
	return list, nil
}
