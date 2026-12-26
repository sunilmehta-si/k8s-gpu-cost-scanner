package analyze

import (
	"math"
	"testing"
	"time"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
)

var nan = math.NaN()

func TestIdleGPU(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 8)
	// Idle for the whole window: 11 points × 1 h × 2 GPUs = 22 GPU-hours.
	w.pod("research", "notebook-0", "n1", "", 2, always)
	w.activity("research", "notebook-0", "GPU-1", constant(0.01))
	w.activity("research", "notebook-0", "GPU-2", constant(0.0))
	// Busy: not idle.
	w.pod("ml", "trainer-0", "n1", "", 1, always)
	w.activity("ml", "trainer-0", "GPU-3", constant(0.9))
	// Idle, but held for one hourly step, under the two-hour minimum set below: not judged.
	w.pod("ml", "blip", "n1", "", 1, func(i int) bool { return i == 0 })
	w.activity("ml", "blip", "GPU-4", constant(0))
	// Idle on most steps but with a burst at the 95th percentile: not idle.
	w.pod("ml", "bursty", "n1", "", 1, always)
	w.activity("ml", "bursty", "GPU-5", func(i int) float64 {
		if i == 10 {
			return 0.8
		}
		return 0
	})

	r := w.runWith(func(t *Thresholds) {
		t.MinHours = 2
		// Leave the node's unrequested GPUs out of this test's totals.
		t.MinStrandedHours = 1e9
	})
	got := findings(r, "GPU001")
	if len(got) != 1 {
		t.Fatalf("idle findings = %+v", got)
	}
	f := got[0]
	if f.Target != "research/Pod/notebook-0" || !near(f.WasteGPUHours, 22) || !near(f.WasteCost, 44) || !f.Priced {
		t.Errorf("finding = %+v", f)
	}
	if f.Severity != Medium {
		t.Errorf("severity = %s, want medium for 22 GPU-hours", f.Severity)
	}
	if !near(r.Summary.WasteGPUHours, 22) || r.Summary.Findings[Medium] != 1 {
		t.Errorf("summary = %+v", r.Summary)
	}
}

func TestIdleNeedsCoverage(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 8)
	w.pod("ml", "half-seen", "n1", "", 1, always)
	// DCGM measured 3 of 11 steps: too little to call the GPU idle.
	w.activity("ml", "half-seen", "GPU-1", func(i int) float64 {
		if i < 3 {
			return 0
		}
		return nan
	})
	if got := findings(w.run(), "GPU001"); len(got) != 0 {
		t.Errorf("judged on 3 of 11 steps: %+v", got)
	}
}

func TestIdleServingPodIsLeftToServingRules(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 8)
	w.pod("ml", "llm-0", "n1", "", 1, always)
	w.activity("ml", "llm-0", "GPU-1", constant(0.01))
	w.vllm("ml", "llm-0", "m", constant(1), nil, 500, 10)
	if got := findings(w.run(), "GPU001"); len(got) != 0 {
		t.Errorf("a pod that served requests was called idle: %+v", got)
	}
}

func TestSummary(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 8)
	w.pod("ml", "a", "n1", "", 2, always)
	w.activity("ml", "a", "GPU-1", constant(0.5))
	w.activity("ml", "a", "GPU-2", constant(0.3))
	s := w.run().Summary
	// 8 GPUs × 11 h offered; 2 × 11 requested at a flat price of 2.
	if !near(s.OfferedGPUHours, 88) || !near(s.RequestedGPUHours, 22) || !near(s.Cost, 44) || !near(s.OfferedCost, 176) {
		t.Errorf("summary = %+v", s)
	}
	if !near(s.Activity, 0.4) || !near(s.MeasuredGPUHours, 22) || s.PricedShare != 1 {
		t.Errorf("activity = %+v", s)
	}
}

// Waste is also given at the window's rate over a month of 730 hours.
func TestWastePerMonth(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 1)
	w.pod("research", "notebook-0", "n1", "", 1, always)
	w.activity("research", "notebook-0", "GPU-1", constant(0))
	s := w.run().Summary
	// 11 GPU-hours and $22 in a 10-hour window.
	if !near(s.WasteGPUHours, 11) || !near(s.WasteGPUHoursPerMonth, 11*73) || !near(s.WasteCostPerMonth, 22*73) {
		t.Errorf("summary = %+v", s)
	}
}

// GPU-hours are added up step by step, and 288 steps of five minutes come to 23.99999999999993, not 24. A pod
// that held one idle GPU for exactly a day is a finding of 24.0 GPU-hours, which is high from 24; and a pod that
// held its GPU for exactly the two hours of --min-hours 2, 24 steps that add up to 1.9999999999999991, is judged.
func TestThresholdsHoldAtTheHoursTheReportPrints(t *testing.T) {
	w := newWorld(t)
	win, err := snapshot.PlanWindow(48*time.Hour, 5*time.Minute, w.s.Window.End)
	if err != nil {
		t.Fatal(err)
	}
	w.s = snapshot.New("gpucost test", "synthetic", win)
	w.ts = w.ts[:0]
	for at := win.Start; !at.After(win.End); at = at.Add(5 * time.Minute) {
		w.ts = append(w.ts, at.UnixMilli())
	}
	w.node("n1", "", 2)
	w.pod("research", "a-day", "n1", "", 1, func(i int) bool { return i < 288 })
	w.activity("research", "a-day", "GPU-1", constant(0))
	w.pod("research", "two-hours", "n1", "", 1, func(i int) bool { return i < 24 })
	w.activity("research", "two-hours", "GPU-2", constant(0))
	r := w.runWith(func(t *Thresholds) { t.MinHours, t.MinStrandedHours = 2, 1e9 })
	got := map[string]Finding{}
	for _, f := range findings(r, "GPU001") {
		got[f.Target] = f
	}
	day, ok := got["research/Pod/a-day"]
	if !ok || !near(day.WasteGPUHours, 24) || day.Severity != High {
		t.Errorf("a day of one idle GPU: %v GPU-hours, severity %q, want 24 and high", day.WasteGPUHours, day.Severity)
	}
	if f, ok := got["research/Pod/two-hours"]; !ok || !near(f.WasteGPUHours, 2) {
		t.Errorf("a pod that held its GPU for the two hours of --min-hours 2 was not judged: %+v", got)
	}
}
