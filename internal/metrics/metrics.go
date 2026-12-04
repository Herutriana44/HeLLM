// Package metrics is a small dependency-free Prometheus text-format registry.
//
// It exposes the gateway metrics defined in PRD section 7.4 without pulling a
// client library into the hot path.
package metrics

import (
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"
)

type series struct {
	labels map[string]string
	value  float64
	sum    float64
	count  float64
}

// Registry collects counters, gauges and observations.
type Registry struct {
	mu        sync.Mutex
	counters  map[string]*series
	gauges    map[string]*series
	summaries map[string]*series
}

// New builds an empty registry.
func New() *Registry {
	return &Registry{
		counters:  map[string]*series{},
		gauges:    map[string]*series{},
		summaries: map[string]*series{},
	}
}

func seriesKey(labels map[string]string) string {
	if len(labels) == 0 {
		return ""
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(labels[k])
		b.WriteByte(',')
	}
	return b.String()
}

func clone(labels map[string]string) map[string]string {
	if len(labels) == 0 {
		return nil
	}
	cp := make(map[string]string, len(labels))
	for k, v := range labels {
		cp[k] = v
	}
	return cp
}

// Inc increments a counter by one.
func (r *Registry) Inc(name string, labels map[string]string) { r.Add(name, labels, 1) }

// Add increments a counter.
func (r *Registry) Add(name string, labels map[string]string, delta float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := name + "\x00" + seriesKey(labels)
	s, ok := r.counters[key]
	if !ok {
		s = &series{labels: clone(labels)}
		r.counters[key] = s
	}
	s.value += delta
}

// Gauge sets a gauge value.
func (r *Registry) Gauge(name string, labels map[string]string, value float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := name + "\x00" + seriesKey(labels)
	s, ok := r.gauges[key]
	if !ok {
		s = &series{labels: clone(labels)}
		r.gauges[key] = s
	}
	s.value = value
}

// Observe records a value in a summary (sum + count).
func (r *Registry) Observe(name string, labels map[string]string, value float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := name + "\x00" + seriesKey(labels)
	s, ok := r.summaries[key]
	if !ok {
		s = &series{labels: clone(labels)}
		r.summaries[key] = s
	}
	s.sum += value
	s.count++
}

func formatLabels(labels map[string]string) string {
	if len(labels) == 0 {
		return ""
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		v := strings.ReplaceAll(labels[k], "\\", "\\\\")
		v = strings.ReplaceAll(v, "\"", "\\\"")
		parts = append(parts, fmt.Sprintf("%s=%q", k, v))
	}
	return "{" + strings.Join(parts, ",") + "}"
}

type family struct {
	name string
	typ  string
	rows []string
}

func (r *Registry) families() []family {
	r.mu.Lock()
	defer r.mu.Unlock()
	group := func(typ string, source map[string]*series) []family {
		byName := map[string]*family{}
		for key, s := range source {
			name := strings.SplitN(key, "\x00", 2)[0]
			f, ok := byName[name]
			if !ok {
				f = &family{name: name, typ: typ}
				byName[name] = f
			}
			switch typ {
			case "summary":
				f.rows = append(f.rows,
					fmt.Sprintf("%s_sum%s %s", name, formatLabels(s.labels), strconv.FormatFloat(s.sum, 'g', -1, 64)),
					fmt.Sprintf("%s_count%s %s", name, formatLabels(s.labels), strconv.FormatFloat(s.count, 'g', -1, 64)))
			default:
				f.rows = append(f.rows, fmt.Sprintf("%s%s %s", name, formatLabels(s.labels), strconv.FormatFloat(s.value, 'g', -1, 64)))
			}
		}
		out := make([]family, 0, len(byName))
		for _, f := range byName {
			out = append(out, *f)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
		return out
	}
	var all []family
	all = append(all, group("counter", r.counters)...)
	all = append(all, group("gauge", r.gauges)...)
	all = append(all, group("summary", r.summaries)...)
	return all
}

// Render writes the Prometheus text exposition format.
func (r *Registry) Render(w io.Writer) {
	for _, f := range r.families() {
		fmt.Fprintf(w, "# TYPE %s %s\n", f.name, f.typ)
		for _, row := range f.rows {
			fmt.Fprintln(w, row)
		}
	}
}
