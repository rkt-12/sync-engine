package metrics

import (
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func render(r *Registry) string {
	var b strings.Builder
	r.Write(&b)
	return b.String()
}

func TestCounter_ExactExpositionFormat(t *testing.T) {
	r := NewRegistry()
	ops := r.NewCounterVec("app_operations_total", "Operations by result.", "result")
	ops.With("rejected").Add(2)
	ops.With("accepted").Inc()
	ops.With("accepted").Inc()
	plain := r.NewCounter("app_reverts_total", "Reverts.")
	plain.Inc()

	want := `# HELP app_operations_total Operations by result.
# TYPE app_operations_total counter
app_operations_total{result="accepted"} 2
app_operations_total{result="rejected"} 2
# HELP app_reverts_total Reverts.
# TYPE app_reverts_total counter
app_reverts_total 1
`
	if got := render(r); got != want {
		t.Errorf("exposition mismatch.\n--- got ---\n%s--- want ---\n%s", got, want)
	}
}

func TestGaugeFunc_IsReadAtScrapeTime(t *testing.T) {
	r := NewRegistry()
	n := 3.0
	r.NewGaugeFunc("app_rooms", "Open rooms.", func() float64 { return n })
	if !strings.Contains(render(r), "app_rooms 3\n") {
		t.Errorf("first scrape: %s", render(r))
	}
	n = 7.5
	if !strings.Contains(render(r), "app_rooms 7.5\n") {
		t.Errorf("gauge did not follow the live value: %s", render(r))
	}
}

func TestHistogram_BucketsAreCumulativeAndSumAndCountAreRight(t *testing.T) {
	r := NewRegistry()
	h := r.NewHistogram("app_latency_seconds", "Latency.", []float64{0.1, 1})
	for _, v := range []float64{0.05, 0.1, 0.5, 2} { // 0.1 lands in the le="0.1" bucket (bounds are inclusive)
		h.Observe(v)
	}
	want := `# HELP app_latency_seconds Latency.
# TYPE app_latency_seconds histogram
app_latency_seconds_bucket{le="0.1"} 2
app_latency_seconds_bucket{le="1"} 3
app_latency_seconds_bucket{le="+Inf"} 4
app_latency_seconds_sum 2.65
app_latency_seconds_count 4
`
	if got := render(r); got != want {
		t.Errorf("exposition mismatch.\n--- got ---\n%s--- want ---\n%s", got, want)
	}
}

func TestHistogramVec_LabelsComeBeforeLe(t *testing.T) {
	r := NewRegistry()
	v := r.NewHistogramVec("app_http_seconds", "HTTP.", []float64{1}, "route")
	v.With("/a").Observe(0.5)
	got := render(r)
	for _, line := range []string{
		`app_http_seconds_bucket{route="/a",le="1"} 1`,
		`app_http_seconds_bucket{route="/a",le="+Inf"} 1`,
		`app_http_seconds_sum{route="/a"} 0.5`,
		`app_http_seconds_count{route="/a"} 1`,
	} {
		if !strings.Contains(got, line+"\n") {
			t.Errorf("missing line %q in:\n%s", line, got)
		}
	}
}

func TestLabelValuesAreEscaped(t *testing.T) {
	r := NewRegistry()
	r.NewCounterVec("app_x_total", "X.", "path").With("a\"b\\c\nd").Inc()
	want := `app_x_total{path="a\"b\\c\nd"} 1` + "\n"
	if !strings.Contains(render(r), want) {
		t.Errorf("escaping wrong:\n%s\nwant line %s", render(r), want)
	}
}

func TestOutputIsDeterministicAndSortedByName(t *testing.T) {
	r := NewRegistry()
	r.NewCounter("zeta_total", "z").Inc()
	r.NewCounter("alpha_total", "a").Inc()
	a, b := render(r), render(r)
	if a != b {
		t.Error("two scrapes of an unchanged registry differ")
	}
	if strings.Index(a, "alpha_total") > strings.Index(a, "zeta_total") {
		t.Errorf("not sorted by name:\n%s", a)
	}
}

func TestMisuseIsCaughtLoudly(t *testing.T) {
	r := NewRegistry()
	r.NewCounter("dup_total", "d")
	mustPanic(t, "duplicate name", func() { r.NewCounter("dup_total", "d") })
	v := r.NewCounterVec("lab_total", "l", "a", "b")
	mustPanic(t, "wrong label count", func() { v.With("only-one") })
	mustPanic(t, "unsorted bounds", func() { r.NewHistogram("bad_seconds", "b", []float64{2, 1}) })
}

func mustPanic(t *testing.T, what string, f func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Errorf("%s did not panic", what)
		}
	}()
	f()
}

// Code that was not given a registry passes nil instruments around; they must be harmless.
func TestNilInstrumentsDoNothing(t *testing.T) {
	var c *Counter
	var h *Histogram
	var cv *CounterVec
	var hv *HistogramVec
	c.Inc()
	c.Add(5)
	h.Observe(1)
	cv.With("x").Inc()
	hv.With("x").Observe(1)
	if c.Value() != 0 || h.Count() != 0 {
		t.Error("nil instruments reported values")
	}
}

func TestConcurrentUseIsSafeAndExact(t *testing.T) {
	r := NewRegistry()
	c := r.NewCounterVec("app_c_total", "c", "k")
	h := r.NewHistogram("app_h_seconds", "h", nil)
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 1000; i++ {
				c.With("a").Inc()
				c.With("b").Inc()
				h.Observe(0.001)
				if i%250 == 0 {
					render(r) // scraping while writing
				}
			}
		}()
	}
	wg.Wait()
	if got := c.With("a").Value(); got != 16000 {
		t.Errorf("counter a = %d, want 16000", got)
	}
	if h.Count() != 16000 {
		t.Errorf("histogram count = %d, want 16000", h.Count())
	}
}

func TestHandlerServesTheTextFormat(t *testing.T) {
	r := NewRegistry()
	r.NewCounter("app_hits_total", "Hits.").Inc()
	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain; version=0.0.4") {
		t.Errorf("status %d, content type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if !strings.Contains(rec.Body.String(), "app_hits_total 1\n") {
		t.Errorf("body = %q", rec.Body.String())
	}
}
