package analyze

import (
	"math"
	"testing"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
)

func TestHours(t *testing.T) {
	// The test window runs from 00:00 to 10:00 UTC, a point on each hour.
	w := newWorld(t)
	w.node("n1", "", 8)
	// Four GPUs all along, busy from 06:00.
	w.pod("ml", "server-0", "n1", "server", 4, always)
	for _, idx := range []string{"0", "1", "2", "3"} {
		w.gpu("ml", "server-0", idx, func(i int) float64 {
			if i >= 6 {
				return 0.5
			}
			return 0
		})
	}
	// Two GPUs from 08:00, which nothing measures.
	w.pod("batch", "job-0", "n1", "", 2, func(i int) bool { return i >= 8 })

	r := w.run()
	if len(r.Hours) != 11 {
		t.Fatalf("hours = %+v", r.Hours)
	}
	for _, want := range []HourUse{
		{Hour: 0, OfferedGPUs: 8, RequestedGPUs: 4, ActiveGPUs: 0, Measured: true},
		{Hour: 6, OfferedGPUs: 8, RequestedGPUs: 4, ActiveGPUs: 2, Measured: true},
		// Six requested, four measured at 50%: the measured activity stands for all six.
		{Hour: 9, OfferedGPUs: 8, RequestedGPUs: 6, ActiveGPUs: 3, Measured: true},
	} {
		got := r.Hours[want.Hour]
		if got.Hour != want.Hour || !near(got.OfferedGPUs, want.OfferedGPUs) || !near(got.RequestedGPUs, want.RequestedGPUs) ||
			!near(got.ActiveGPUs, want.ActiveGPUs) || got.Measured != want.Measured {
			t.Errorf("hour %d = %+v, want %+v", want.Hour, got, want)
		}
	}
	// One namespace's share of the fleet: its pods, every node.
	only := w.runIn("batch").Hours
	if len(only) != 11 || !near(only[9].RequestedGPUs, 2) || only[9].Measured || only[9].ActiveGPUs != 0 || !near(only[0].OfferedGPUs, 8) || only[0].RequestedGPUs != 0 {
		t.Errorf("batch hours = %+v", only)
	}
}

// A window of several days averages each hour of the day over the days.
func TestHoursAverageOverDays(t *testing.T) {
	w := newWorld(t)
	w.widen(t, 48)
	w.node("n1", "", 4)
	// Two GPUs on the first day, four on the second.
	w.pod("ml", "a-0", "n1", "a", 2, always)
	w.pod("ml", "b-0", "n1", "b", 2, func(i int) bool { return i >= 24 })
	r := w.run()
	if len(r.Hours) != 24 {
		t.Fatalf("hours = %d", len(r.Hours))
	}
	// Hour 5 has a point on each day: 2 and 4 requested.
	if h := r.Hours[5]; !near(h.RequestedGPUs, 3) || !near(h.OfferedGPUs, 4) || h.Measured {
		t.Errorf("hour 5 = %+v", h)
	}
}

// A fleet that scales its GPU nodes to zero has steps with no node and no pod. They are steps of the window like
// any other, with no GPU in them: an hour's average counts them, and an hour with nothing in it is still an hour
// the window reached.
func TestHoursCountTheStepsWithNoGPUs(t *testing.T) {
	w := newWorld(t)
	w.widen(t, 48)
	// The window runs from 10:00 to 10:00 two days on, a point on each hour. One node of four GPUs, two of them
	// requested, from 10:00 to 21:00 on the first day and from 04:00 to 08:00 on the last; no GPU node otherwise.
	up := func(i int) bool { return i < 12 || (i >= 42 && i <= 46) }
	w.s.Range["node_gpu_allocatable"] = []prom.Series{{
		Labels: prom.Labels{"node": "n1", "resource": "nvidia_com_gpu"},
		Points: w.series(func(i int) float64 {
			if up(i) {
				return 4
			}
			return math.NaN()
		}),
	}}
	w.pod("ml", "a-0", "n1", "a", 2, up)
	r := w.run()
	if len(r.Hours) != 24 {
		t.Fatalf("hours = %d of the 24 the window reaches: %+v", len(r.Hours), r.Hours)
	}
	// 05:00 and 12:00 came twice, once with the node up; 10:00 three times, once up; 00:00 and 09:00 never up.
	for hour, want := range map[int]HourUse{
		5:  {OfferedGPUs: 2, RequestedGPUs: 1},
		12: {OfferedGPUs: 2, RequestedGPUs: 1},
		10: {OfferedGPUs: 4.0 / 3, RequestedGPUs: 2.0 / 3},
		0:  {},
		9:  {},
	} {
		if got := r.Hours[hour]; got.Hour != hour || !near(got.OfferedGPUs, want.OfferedGPUs) || !near(got.RequestedGPUs, want.RequestedGPUs) {
			t.Errorf("hour %d = %+v, want %v offered and %v requested", hour, got, want.OfferedGPUs, want.RequestedGPUs)
		}
	}
}
