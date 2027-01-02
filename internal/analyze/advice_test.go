package analyze

import (
	"testing"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
)

func TestLowDuty(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 1)
	w.pod("ml", "rare-0", "n1", "", 1, always)
	// A request running at 2 of 11 steps.
	w.vllm("ml", "rare-0", "m", func(i int) float64 {
		if i == 2 || i == 7 {
			return 1
		}
		return 0
	}, nil, 300, 2)
	// The gaps between the two requests are shorter than a stretch worth scaling to zero for.
	r := w.runWith(func(th *Thresholds) { th.IdleStretch = 6 })
	got := findings(r, "GPU006")
	if len(got) != 1 || got[0].WasteGPUHours != 0 || !near(got[0].IdleGPUHours, 9) || got[0].Severity != Low {
		t.Fatalf("low duty = %+v", got)
	}
	if r.Summary.WasteGPUHours != 0 || !near(r.Summary.IdleGPUHours, 9) {
		t.Errorf("summary = %+v: idle hours must stay out of waste", r.Summary)
	}
}

// An engine asleep for 8 of the 11 hours its pod held a GPU, with a request running in one: GPU003 counts the 8
// hours asleep as waste, and they are hours with nothing running too. Reported again as idle GPU-hours, apart from
// waste, the pod's 11 GPU-hours came to 8 wasted and 10 idle. Of the 3 no rule counted, 2 are idle.
func TestLowDutyLeavesOutTheHoursCountedAsWaste(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 1)
	w.pod("rl", "policy-0", "n1", "policy", 1, always)
	first := func(n int, v float64) func(int) float64 {
		return func(i int) float64 {
			if i < n {
				return v
			}
			return 0
		}
	}
	w.vllm("rl", "policy-0", "m", first(1, 1), constant(0.1), 1e5, 50)
	w.s.Range["vllm_awake"] = append(w.s.Range["vllm_awake"], prom.Series{
		Labels: prom.Labels{"namespace": "rl", "pod": "policy-0", "engine": "0"}, Points: w.series(first(3, 1)),
	})
	w.activity("rl", "policy-0", "GPU-1", first(1, 0.5))
	r := w.runWith(func(th *Thresholds) { th.IdleStretch = 0 })
	asleep, low := findings(r, "GPU003"), findings(r, "GPU006")
	if len(asleep) != 1 || !near(asleep[0].WasteGPUHours, 8) || len(low) != 1 {
		t.Fatalf("asleep = %+v, low duty = %+v", asleep, low)
	}
	if !near(low[0].IdleGPUHours, 2) {
		t.Errorf("idle = %v GPU-hours, want the 2 that are neither waste already nor busy", low[0].IdleGPUHours)
	}
	if s := r.Summary; s.WasteGPUHours+s.IdleGPUHours > s.RequestedGPUHours+1e-9 {
		t.Errorf("%v GPU-hours wasted and %v idle, of %v requested", s.WasteGPUHours, s.IdleGPUHours, s.RequestedGPUHours)
	}
}

func TestOversized(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 2)
	w.pod("ml", "small-0", "n1", "", 1, always)
	w.activity("ml", "small-0", "GPU-1", constant(0.12))
	w.vllm("ml", "small-0", "tiny", constant(1), constant(0.05), 5000, 400)
	// Busy enough to be real work, near the threshold: not oversized.
	w.pod("ml", "fit-0", "n1", "", 1, always)
	w.activity("ml", "fit-0", "GPU-2", constant(0.6))
	r := w.run()
	got := findings(r, "GPU007")
	if len(got) != 1 || got[0].Target != "ml/Pod/small-0" || got[0].Severity != Info || got[0].WasteGPUHours != 0 {
		t.Fatalf("oversized = %+v", got)
	}
}

// Five of a pod's eleven hours asleep, two busy and four awake with nothing to do: the sleep rule has the five, and
// the two busy ones are no idle time because of it. Six were reported idle, all the sleep rule had left.
func TestLowDutyLeavesBusyHoursOutWhenAnotherRuleHasHours(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 2)
	w.pod("rl", "policy-0", "n1", "policy", 2, always)
	w.vllm("rl", "policy-0", "policy", during(0, 1), nil, 100, 2)
	w.s.Range["vllm_awake"] = append(w.s.Range["vllm_awake"], prom.Series{
		Labels: prom.Labels{"namespace": "rl", "pod": "policy-0", "engine": "0"}, Points: w.series(during(0, 5)),
	})
	r := w.runWith(func(th *Thresholds) { th.IdleStretch = 0 })
	if got := findings(r, "GPU003"); len(got) != 1 || !near(got[0].WasteGPUHours, 10) {
		t.Fatalf("asleep = %+v", got)
	}
	if got := findings(r, "GPU006"); len(got) != 1 || !near(got[0].IdleGPUHours, 8) {
		t.Errorf("low duty = %+v, want 8 idle GPU-hours", got)
	}
}
