// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"math"
	"runtime/metrics"

	"github.com/xogium/skywave/internal/observe"
)

// runtimeMetric is a Go runtime metric that /metrics exposes.
type runtimeMetric struct {
	// source is the runtime/metrics name, and name and help the
	// exposed metric's.
	source, name, help string
	counter            bool
}

// runtimeMetrics are the Go runtime metrics exposed, in order. Reading
// them does not stop the program.
var runtimeMetrics = []runtimeMetric{
	{source: "/gc/heap/live:bytes", name: "skywave_go_heap_live_bytes", help: "Heap memory the last garbage collection found in use."},
	{source: "/gc/heap/goal:bytes", name: "skywave_go_heap_goal_bytes", help: "Heap size at which the next garbage collection is due."},
	{source: "/memory/classes/heap/objects:bytes", name: "skywave_go_heap_objects_bytes", help: "Heap memory held by objects, in use or not yet collected."},
	{source: "/memory/classes/heap/stacks:bytes", name: "skywave_go_stack_bytes", help: "Memory held by goroutine stacks."},
	{source: "/memory/classes/total:bytes", name: "skywave_go_memory_bytes", help: "All memory the Go runtime has mapped, released memory included."},
	{source: "/memory/classes/heap/released:bytes", name: "skywave_go_memory_released_bytes", help: "Memory the Go runtime has returned to the system."},
	{source: "/sched/goroutines:goroutines", name: "skywave_go_goroutines", help: "Goroutines that exist."},
	{source: "/sched/gomaxprocs:threads", name: "skywave_go_maxprocs", help: "How many threads may run Go code at once, GOMAXPROCS."},
	{source: "/gc/cycles/total:gc-cycles", name: "skywave_go_gc_cycles_total", help: "Garbage collections completed.", counter: true},
	{source: "/cpu/classes/gc/total:cpu-seconds", name: "skywave_go_gc_cpu_seconds_total", help: "Estimated CPU time spent on garbage collection.", counter: true},
	{source: "/gc/gomemlimit:bytes", name: "skywave_go_memory_limit_bytes", help: "The Go runtime's soft memory limit, GOMEMLIMIT, when one is set."},
}

// writeRuntimeMetrics writes the Go runtime metrics to m. A metric this
// Go version does not provide is left out, and so is the memory limit
// when none is set.
func writeRuntimeMetrics(m *observe.MetricWriter) {
	samples := make([]metrics.Sample, len(runtimeMetrics))
	for i, rm := range runtimeMetrics {
		samples[i].Name = rm.source
	}
	metrics.Read(samples)
	for i, rm := range runtimeMetrics {
		var v float64
		switch samples[i].Value.Kind() {
		case metrics.KindUint64:
			u := samples[i].Value.Uint64()
			if rm.source == "/gc/gomemlimit:bytes" && u >= math.MaxInt64 {
				continue
			}
			v = float64(u)
		case metrics.KindFloat64:
			v = samples[i].Value.Float64()
		default:
			continue
		}
		if rm.counter {
			m.Counter(rm.name, rm.help, nil, v)
		} else {
			m.Gauge(rm.name, rm.help, nil, v)
		}
	}
}

// writeProcessMetrics writes what the system reports about the process
// to m. Each metric is left out where the platform does not provide it.
func writeProcessMetrics(m *observe.MetricWriter) {
	if n, ok := openFiles(); ok {
		m.Gauge("skywave_process_open_fds", "File descriptors the process has open.", nil, float64(n))
	}
	if limit, ok, err := fileLimit(); err == nil && ok && limit < 1<<53 {
		m.Gauge("skywave_process_max_fds", "The process's open-file limit.", nil, float64(limit))
	}
	if s, ok := cpuSeconds(); ok {
		m.Counter("skywave_process_cpu_seconds_total", "CPU time the process has used, user and system.", nil, s)
	}
	if b, ok := residentMemory(); ok {
		m.Gauge("skywave_process_resident_memory_bytes", "Memory of the process held in RAM.", nil, float64(b))
	}
}
