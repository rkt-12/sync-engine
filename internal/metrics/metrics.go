// Package metrics is a small Prometheus-compatible metrics registry:
// counters, gauges and histograms, optionally labelled, written in the
// Prometheus text exposition format (version 0.0.4).
//
// It exists instead of the official client library to keep the project's
// dependency list short; it implements only what the server uses.
//
// Every instrument is safe to use through a nil pointer (it does nothing),
// so code that is not given a registry, such as a room in a unit test,
// needs no nil checks.
package metrics

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// DefBuckets are histogram bounds, in seconds, suited to request-sized latencies.
var DefBuckets = []float64{.0005, .001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10}

type collector interface {
	name() string
	write(w io.Writer)
}

// Registry holds instruments and renders them.
type Registry struct {
	mu         sync.Mutex
	collectors []collector
	names      map[string]bool
}

func NewRegistry() *Registry { return &Registry{names: make(map[string]bool)} }

func (r *Registry) register(c collector) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.names[c.name()] {
		panic(fmt.Sprintf("metrics: %q registered twice", c.name()))
	}
	r.names[c.name()] = true
	r.collectors = append(r.collectors, c)
}

// Write renders every instrument, sorted by name, in the text exposition format.
func (r *Registry) Write(w io.Writer) {
	r.mu.Lock()
	cs := append([]collector(nil), r.collectors...)
	r.mu.Unlock()
	sort.Slice(cs, func(i, j int) bool { return cs[i].name() < cs[j].name() })
	for _, c := range cs {
		c.write(w)
	}
}

// Handler serves the registry for a Prometheus scrape.
func (r *Registry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		r.Write(w)
	})
}

// ---- counters ----

// Counter is a value that only goes up.
type Counter struct{ n atomic.Uint64 }

func (c *Counter) Inc() { c.Add(1) }
func (c *Counter) Add(n uint64) {
	if c != nil {
		c.n.Add(n)
	}
}

// Value is for tests.
func (c *Counter) Value() uint64 {
	if c == nil {
		return 0
	}
	return c.n.Load()
}

// CounterVec is a family of counters distinguished by label values.
type CounterVec struct {
	fqName, help string
	labels       []string
	mu           sync.Mutex
	children     map[string]*labelled[*Counter]
}

type labelled[T any] struct {
	values []string
	inst   T
}

// NewCounterVec registers a labelled counter family.
func (r *Registry) NewCounterVec(name, help string, labels ...string) *CounterVec {
	v := &CounterVec{fqName: name, help: help, labels: labels, children: make(map[string]*labelled[*Counter])}
	r.register(v)
	return v
}

// NewCounter registers an unlabelled counter.
func (r *Registry) NewCounter(name, help string) *Counter { return r.NewCounterVec(name, help).With() }

// With returns the counter for these label values, creating it on first use.
// A nil CounterVec yields a nil Counter, which ignores increments.
func (v *CounterVec) With(values ...string) *Counter {
	if v == nil {
		return nil
	}
	if len(values) != len(v.labels) {
		panic(fmt.Sprintf("metrics: %s takes %d label values, got %d", v.fqName, len(v.labels), len(values)))
	}
	key := strings.Join(values, "\x00")
	v.mu.Lock()
	defer v.mu.Unlock()
	if c, ok := v.children[key]; ok {
		return c.inst
	}
	c := &labelled[*Counter]{values: append([]string(nil), values...), inst: &Counter{}}
	v.children[key] = c
	return c.inst
}

func (v *CounterVec) name() string { return v.fqName }

func (v *CounterVec) write(w io.Writer) {
	header(w, v.fqName, v.help, "counter")
	v.mu.Lock()
	rows := make([]*labelled[*Counter], 0, len(v.children))
	for _, c := range v.children {
		rows = append(rows, c)
	}
	v.mu.Unlock()
	sortRows(rows, func(l *labelled[*Counter]) []string { return l.values })
	for _, c := range rows {
		fmt.Fprintf(w, "%s%s %d\n", v.fqName, labelString(v.labels, c.values), c.inst.Value())
	}
}

// ---- gauges ----

type gaugeFunc struct {
	fqName, help string
	f            func() float64
}

// NewGaugeFunc registers a gauge whose value is read from f at scrape time.
func (r *Registry) NewGaugeFunc(name, help string, f func() float64) {
	r.register(&gaugeFunc{fqName: name, help: help, f: f})
}

func (g *gaugeFunc) name() string { return g.fqName }
func (g *gaugeFunc) write(w io.Writer) {
	header(w, g.fqName, g.help, "gauge")
	fmt.Fprintf(w, "%s %s\n", g.fqName, formatFloat(g.f()))
}

// ---- histograms ----

// Histogram counts observations into cumulative buckets.
type Histogram struct {
	bounds []float64
	mu     sync.Mutex
	counts []uint64 // per bucket, non-cumulative; the last slot is +Inf
	sum    float64
	total  uint64
}

// Observe records one value (seconds for latencies).
func (h *Histogram) Observe(v float64) {
	if h == nil {
		return
	}
	i := sort.SearchFloat64s(h.bounds, v) // first bound >= v
	h.mu.Lock()
	h.counts[i]++
	h.sum += v
	h.total++
	h.mu.Unlock()
}

// Count is for tests.
func (h *Histogram) Count() uint64 {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.total
}

func newHistogram(bounds []float64) *Histogram {
	return &Histogram{bounds: bounds, counts: make([]uint64, len(bounds)+1)}
}

// HistogramVec is a family of histograms distinguished by label values.
type HistogramVec struct {
	fqName, help string
	labels       []string
	bounds       []float64
	mu           sync.Mutex
	children     map[string]*labelled[*Histogram]
}

// NewHistogramVec registers a labelled histogram family. bounds must be ascending; nil means DefBuckets.
func (r *Registry) NewHistogramVec(name, help string, bounds []float64, labels ...string) *HistogramVec {
	if bounds == nil {
		bounds = DefBuckets
	}
	if !sort.Float64sAreSorted(bounds) {
		panic("metrics: histogram bounds must be ascending")
	}
	v := &HistogramVec{fqName: name, help: help, labels: labels, bounds: bounds, children: make(map[string]*labelled[*Histogram])}
	r.register(v)
	return v
}

// NewHistogram registers an unlabelled histogram.
func (r *Registry) NewHistogram(name, help string, bounds []float64) *Histogram {
	return r.NewHistogramVec(name, help, bounds).With()
}

// With returns the histogram for these label values. A nil HistogramVec yields a nil Histogram.
func (v *HistogramVec) With(values ...string) *Histogram {
	if v == nil {
		return nil
	}
	if len(values) != len(v.labels) {
		panic(fmt.Sprintf("metrics: %s takes %d label values, got %d", v.fqName, len(v.labels), len(values)))
	}
	key := strings.Join(values, "\x00")
	v.mu.Lock()
	defer v.mu.Unlock()
	if h, ok := v.children[key]; ok {
		return h.inst
	}
	h := &labelled[*Histogram]{values: append([]string(nil), values...), inst: newHistogram(v.bounds)}
	v.children[key] = h
	return h.inst
}

func (v *HistogramVec) name() string { return v.fqName }

func (v *HistogramVec) write(w io.Writer) {
	header(w, v.fqName, v.help, "histogram")
	v.mu.Lock()
	rows := make([]*labelled[*Histogram], 0, len(v.children))
	for _, h := range v.children {
		rows = append(rows, h)
	}
	v.mu.Unlock()
	sortRows(rows, func(l *labelled[*Histogram]) []string { return l.values })

	leNames := append(append([]string(nil), v.labels...), "le")
	bucketLabels := func(values []string, le string) string {
		return labelString(leNames, append(append([]string(nil), values...), le))
	}
	for _, row := range rows {
		h := row.inst
		h.mu.Lock()
		counts, sum, total := append([]uint64(nil), h.counts...), h.sum, h.total
		h.mu.Unlock()

		var cumulative uint64
		for i, bound := range v.bounds {
			cumulative += counts[i]
			fmt.Fprintf(w, "%s_bucket%s %d\n", v.fqName, bucketLabels(row.values, formatFloat(bound)), cumulative)
		}
		fmt.Fprintf(w, "%s_bucket%s %d\n", v.fqName, bucketLabels(row.values, "+Inf"), total)
		fmt.Fprintf(w, "%s_sum%s %s\n", v.fqName, labelString(v.labels, row.values), formatFloat(sum))
		fmt.Fprintf(w, "%s_count%s %d\n", v.fqName, labelString(v.labels, row.values), total)
	}
}

// ---- rendering helpers ----

func header(w io.Writer, name, help, typ string) {
	fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", name, escapeHelp(help), name, typ)
}

func sortRows[T any](rows []*labelled[T], values func(*labelled[T]) []string) {
	sort.Slice(rows, func(i, j int) bool {
		a, b := values(rows[i]), values(rows[j])
		for k := range a {
			if a[k] != b[k] {
				return a[k] < b[k]
			}
		}
		return false
	})
}

// labelString renders {a="x",b="y"}, or nothing when there are no labels.
func labelString(names, values []string) string {
	if len(names) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteByte('{')
	for i, n := range names {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(n)
		b.WriteString(`="`)
		b.WriteString(escapeLabelValue(values[i]))
		b.WriteByte('"')
	}
	b.WriteByte('}')
	return b.String()
}

func escapeLabelValue(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s)
}

func escapeHelp(s string) string {
	return strings.NewReplacer(`\`, `\\`, "\n", `\n`).Replace(s)
}

func formatFloat(f float64) string {
	switch {
	case math.IsInf(f, 1):
		return "+Inf"
	case math.IsInf(f, -1):
		return "-Inf"
	case math.IsNaN(f):
		return "NaN"
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}
