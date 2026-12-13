package analyze

import (
	"math"
	"strings"
	"testing"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
)

// ready records a pod's Ready condition at each step: 1 when ready(i), 0 when not, nothing when ready is nil at
// that step (NaN).
func (w *world) ready(ns, pod string, vals func(int) float64) {
	w.s.Range["pod_ready"] = append(w.s.Range["pod_ready"], prom.Series{
		Labels: prom.Labels{"namespace": ns, "pod": pod}, Points: w.series(vals),
	})
}

func readyFrom(i0 int) func(int) float64 {
	return func(i int) float64 {
		if i >= i0 {
			return 1
		}
		return 0
	}
}

func TestNotReady(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 16)
	// A server whose readiness probe never passes: 11 hours, 2 GPUs, nothing on them.
	w.pod("ml", "stuck-0", "n1", "stuck", 2, always)
	w.activity("ml", "stuck-0", "GPU-1", constant(0.01))
	w.activity("ml", "stuck-0", "GPU-2", constant(0.01))
	w.ready("ml", "stuck-0", constant(0))
	// A server that took four hours to load and then served.
	w.pod("ml", "slow-0", "n1", "slow", 1, always)
	w.activity("ml", "slow-0", "GPU-3", func(i int) float64 {
		if i < 4 {
			return 0
		}
		return 0.6
	})
	w.ready("ml", "slow-0", readyFrom(4))
	w.vllm("ml", "slow-0", "m", constant(2), constant(0.3), 1e6, 500)
	// A job that trains while a sidecar keeps it from being ready: the GPUs work, nothing is counted.
	w.pod("training", "sidecar-0", "n1", "", 1, always)
	w.activity("training", "sidecar-0", "GPU-4", constant(0.9))
	w.ready("training", "sidecar-0", constant(0))
	// Not ready, and nothing measured its GPU.
	w.pod("training", "blind-0", "n1", "", 1, always)
	w.ready("training", "blind-0", constant(0))
	// Ready all along, and one that was not ready for a single step: under --min-hours.
	w.pod("ml", "fine-0", "n1", "fine", 1, always)
	w.activity("ml", "fine-0", "GPU-5", constant(0.5))
	w.ready("ml", "fine-0", constant(1))
	w.pod("ml", "quick-0", "n1", "quick", 1, always)
	w.activity("ml", "quick-0", "GPU-6", constant(0.5))
	w.ready("ml", "quick-0", func(i int) float64 {
		if i == 0 {
			return math.NaN()
		}
		return 1
	})

	r := w.runWith(func(t *Thresholds) { t.MinStrandedHours = 1e9 })
	got := map[string]Finding{}
	for _, f := range findings(r, "GPU013") {
		got[f.Target] = f
	}
	if len(got) != 4 {
		t.Fatalf("findings = %+v", got)
	}
	f := got["ml/Deployment/stuck"]
	if !near(f.WasteGPUHours, 22) || f.Severity != Medium {
		t.Errorf("stuck = %+v", f)
	}
	ev := strings.Join(f.Evidence, "\n")
	for _, want := range []string{
		"Running and not Ready for 11.0 of the 11.0 hours it held 2 GPUs",
		"it was ready at no time in the window",
		"GPU activity while not ready: average 1.0%, 95th percentile 1.0%",
	} {
		if !strings.Contains(ev, want) {
			t.Errorf("stuck evidence lacks %q:\n%s", want, ev)
		}
	}
	if !strings.Contains(f.Recommendation, "why the readiness check fails") {
		t.Errorf("stuck fix = %s", f.Recommendation)
	}
	// The idle rule does not count the stuck pod's hours again.
	if len(findings(r, "GPU001")) != 0 {
		t.Errorf("GPU001 = %+v", findings(r, "GPU001"))
	}

	f = got["ml/Deployment/slow"]
	if !near(f.WasteGPUHours, 4) || f.Severity != Medium {
		t.Errorf("slow = %+v", f)
	}
	ev = strings.Join(f.Evidence, "\n")
	if !strings.Contains(ev, "not ready Nov 12 00:00 to 03:00 UTC") || !strings.Contains(f.Recommendation, "weights on a volume") {
		t.Errorf("slow evidence:\n%s\nfix: %s", ev, f.Recommendation)
	}

	f = got["training/Pod/sidecar-0"]
	if f.WasteGPUHours != 0 || f.Severity != Info || !strings.Contains(strings.Join(f.Evidence, "\n"), "its GPUs worked while it was not ready (activity averaged 90.0%)") {
		t.Errorf("sidecar = %+v", f)
	}
	f = got["training/Pod/blind-0"]
	if f.WasteGPUHours != 0 || !strings.Contains(strings.Join(f.Evidence, "\n"), "GPU activity was not measured while it was not ready") {
		t.Errorf("blind = %+v", f)
	}
	if !near(r.Summary.WasteGPUHours, 26) {
		t.Errorf("waste = %v", r.Summary.WasteGPUHours)
	}
}

// A pod in a restart loop is not ready either; the restart rule has it, and it is reported once.
func TestNotReadyLeavesRestartLoops(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 8)
	w.pod("ml", "loader-0", "n1", "loader", 1, always)
	w.activity("ml", "loader-0", "GPU-1", constant(0))
	w.restarts("ml", "loader-0", 30, "Error")
	w.ready("ml", "loader-0", constant(0))
	r := w.runWith(func(t *Thresholds) { t.MinStrandedHours = 1e9 })
	if len(findings(r, "GPU011")) != 1 || len(findings(r, "GPU013")) != 0 {
		t.Fatalf("findings = %+v", r.Findings)
	}
	// With the restart rule off, the not-ready rule reports the pod.
	r = w.runOpts(Options{SkipRules: map[string]bool{"GPU011": true}, Thresholds: func() Thresholds { t := Defaults(); t.MinStrandedHours = 1e9; return t }()})
	if len(findings(r, "GPU013")) != 1 || !near(findings(r, "GPU013")[0].WasteGPUHours, 11) {
		t.Fatalf("findings = %+v", r.Findings)
	}
}

func TestRunsOf(t *testing.T) {
	got := runsOf([]int64{10, 20, 30, 60, 70, 100}, 10)
	if len(got) != 3 || got[0].from != 0 || got[0].to != 30 || got[1].from != 50 || got[1].to != 70 || got[2].from != 90 || got[2].to != 100 {
		t.Errorf("runs = %+v", got)
	}
	if runsOf(nil, 10) != nil {
		t.Error("no steps, no runs")
	}
}
