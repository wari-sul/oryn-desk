package events

import (
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"sync"
)

// Compact stdlib Prometheus text registry (format 0.0.4), no client library.

var DefaultLatencyBuckets = []float64{.001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60}

// Registry holds metrics and serves them.
type Registry struct {
	mu      sync.Mutex
	metrics []metric
	names   map[string]bool
}

type metric interface {
	name() string
	write(w io.Writer)
}

func NewRegistry() *Registry { return &Registry{names: map[string]bool{}} }

func (r *Registry) add(m metric) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.names[m.name()] {
		panic("events: duplicate metric " + m.name())
	}
	r.names[m.name()] = true
	r.metrics = append(r.metrics, m)
}

func (r *Registry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		r.Write(w)
	})
}

func (r *Registry) Write(w io.Writer) {
	r.mu.Lock()
	ms := slices.Clone(r.metrics)
	r.mu.Unlock()
	for _, m := range ms {
		m.write(w)
	}
}

// Histogram counts observations into cumulative buckets.
type Histogram struct {
	n, help string
	bounds  []float64

	mu     sync.Mutex
	counts []uint64
	sum    float64
	count  uint64
}

func (r *Registry) NewHistogram(name, help string, bounds []float64) *Histogram {
	if !slices.IsSorted(bounds) {
		panic("events: histogram bounds must be ascending: " + name)
	}
	h := &Histogram{n: name, help: help, bounds: slices.Clone(bounds), counts: make([]uint64, len(bounds)+1)}
	r.add(h)
	return h
}

func (h *Histogram) Observe(v float64) {
	i, _ := slices.BinarySearch(h.bounds, v)
	h.mu.Lock()
	h.counts[i]++
	h.sum += v
	h.count++
	h.mu.Unlock()
}

func (h *Histogram) Count() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.count
}

func (h *Histogram) Quantile(q float64) float64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.count == 0 {
		return 0
	}
	rank := q * float64(h.count)
	var cum uint64
	for i, c := range h.counts {
		cum += c
		if float64(cum) >= rank {
			if i == len(h.bounds) {
				break
			}
			return h.bounds[i]
		}
	}
	return math.Inf(1)
}

func (h *Histogram) name() string { return h.n }

func (h *Histogram) write(w io.Writer) {
	h.mu.Lock()
	counts, sum, count := slices.Clone(h.counts), h.sum, h.count
	h.mu.Unlock()
	fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s histogram\n", h.n, h.help, h.n)
	var cum uint64
	for i, b := range h.bounds {
		cum += counts[i]
		fmt.Fprintf(w, "%s_bucket{le=%q} %d\n", h.n, strconv.FormatFloat(b, 'g', -1, 64), cum)
	}
	fmt.Fprintf(w, "%s_bucket{le=\"+Inf\"} %d\n%s_sum %s\n%s_count %d\n", h.n, count, h.n, strconv.FormatFloat(sum, 'g', -1, 64), h.n, count)
}

// CounterVec is a counter with one label.
type CounterVec struct {
	n, help, label string

	mu     sync.Mutex
	values map[string]uint64
}

func (r *Registry) NewCounterVec(name, help, label string) *CounterVec {
	c := &CounterVec{n: name, help: help, label: label, values: map[string]uint64{}}
	r.add(c)
	return c
}

func (c *CounterVec) Inc(value string) {
	c.mu.Lock()
	c.values[value]++
	c.mu.Unlock()
}

func (c *CounterVec) Get(value string) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.values[value]
}

func (c *CounterVec) name() string { return c.n }

func (c *CounterVec) write(w io.Writer) {
	c.mu.Lock()
	keys := slices.Sorted(maps.Keys(c.values))
	vals := make([]uint64, len(keys))
	for i, k := range keys {
		vals[i] = c.values[k]
	}
	c.mu.Unlock()
	fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s counter\n", c.n, c.help, c.n)
	for i, k := range keys {
		fmt.Fprintf(w, "%s{%s=%q} %d\n", c.n, c.label, k, vals[i])
	}
}

// Gauge is a single-value gauge.
type Gauge struct {
	n, help string

	mu    sync.Mutex
	value float64
}

func (r *Registry) NewGauge(name, help string) *Gauge {
	g := &Gauge{n: name, help: help}
	r.add(g)
	return g
}

func (g *Gauge) Set(v float64) {
	g.mu.Lock()
	g.value = v
	g.mu.Unlock()
}

func (g *Gauge) Get() float64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.value
}

func (g *Gauge) name() string { return g.n }

func (g *Gauge) write(w io.Writer) {
	g.mu.Lock()
	v := g.value
	g.mu.Unlock()
	fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s gauge\n%s %s\n", g.n, g.help, g.n, g.n, strconv.FormatFloat(v, 'g', -1, 64))
}

// DefaultRegistry returns a registry with the standard ORYN Desk metrics.
func DefaultRegistry() *Registry {
	r := NewRegistry()
	r.NewCounterVec("oryn_desk_jobs_total", "Jobs by outcome.", "outcome")
	r.NewCounterVec("oryn_desk_drafts_total", "Drafts by status.", "status")
	r.NewCounterVec("oryn_desk_escalations_total", "Escalations by category.", "category")
	r.NewHistogram("oryn_desk_http_request_duration_seconds", "HTTP request latency.", DefaultLatencyBuckets)
	r.NewHistogram("oryn_desk_ai_turn_duration_seconds", "AI turn latency.", DefaultLatencyBuckets)
	r.NewGauge("oryn_desk_queue_pending", "Pending jobs.")
	return r
}
