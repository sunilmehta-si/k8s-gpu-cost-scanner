package analyze

import (
	"strings"
	"testing"
)

// during returns 1 request running in the steps from lo to hi, inclusive, and none otherwise.
func during(lo, hi int) func(int) float64 {
	return func(i int) float64 {
		if i >= lo && i <= hi {
			return 1
		}
		return 0
	}
}

func TestIdleStretch(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 2)
	// Two GPUs, busy for the first four hours, then nothing for seven.
	w.pod("support", "helpdesk-0", "n1", "helpdesk", 2, always)
	w.vllm("support", "helpdesk-0", "phi-4", during(0, 3), nil, 9000, 40)
	w.activity("support", "helpdesk-0", "GPU-1", func(i int) float64 { return 0.5 * during(0, 3)(i) })
	r := w.run()
	got := findings(r, "GPU008")
	// Seven idle hours less the half hour of grace, on two GPUs.
	if len(got) != 1 || got[0].Target != "support/Deployment/helpdesk" || !near(got[0].WasteGPUHours, 13) || !near(got[0].WasteCost, 26) {
		t.Fatalf("idle stretch = %+v", got)
	}
	ev := strings.Join(got[0].Evidence, "\n")
	for _, want := range []string{"no request running on any replica for 7.0 hours, in 1 stretch", "idle Nov 12 03:00 to 10:00 UTC (7.0 h)", "GPU activity averaged 0.0%", "first 30 minutes"} {
		if !strings.Contains(ev, want) {
			t.Errorf("evidence lacks %q:\n%s", want, ev)
		}
	}
	// The same hours are not reported again as low duty or as an idle GPU.
	if other := append(findings(r, "GPU006"), findings(r, "GPU001")...); len(other) != 0 {
		t.Errorf("counted twice: %+v", other)
	}
	if !near(r.Summary.WasteGPUHours, 13) {
		t.Errorf("total waste = %v, want 13", r.Summary.WasteGPUHours)
	}
}

func TestIdleStretchNeedsEveryReplicaIdle(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 2)
	// One replica works all day while the other has nothing: that is a replica too many, not a model to scale to
	// zero.
	w.pod("ml", "chat-a", "n1", "chat", 1, always)
	w.vllm("ml", "chat-a", "m", constant(2), nil, 9000, 40)
	w.pod("ml", "chat-b", "n1", "chat", 1, always)
	w.vllm("ml", "chat-b", "m", during(0, 1), nil, 100, 2)
	if got := findings(w.run(), "GPU008"); len(got) != 0 {
		t.Fatalf("idle stretch = %+v", got)
	}
}

func TestIdleStretchCountsARequestBetweenSamples(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 1)
	w.pod("ml", "batch-0", "n1", "batch", 1, always)
	// The gauge reads zero from the fifth step on, but requests finished in steps 6 and 8: the longest run with
	// nothing at all is one step.
	w.vllm("ml", "batch-0", "m", during(0, 3), nil, 9000, 40)
	w.finished("ml", "batch-0", func(i int) float64 {
		if i <= 4 || i == 6 || i == 8 || i == 10 {
			return 3
		}
		return 0
	})
	if got := findings(w.run(), "GPU008"); len(got) != 0 {
		t.Fatalf("idle stretch = %+v", got)
	}
}

func TestIdleStretchLeavesBusyGPUsAlone(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 1)
	w.pod("ml", "mixed-0", "n1", "mixed", 1, always)
	w.vllm("ml", "mixed-0", "m", during(0, 3), nil, 9000, 40)
	// Nothing runs on the engine after step 3, yet the GPU stays busy: something else in the pod uses it.
	w.activity("ml", "mixed-0", "GPU-1", constant(0.6))
	if got := findings(w.run(), "GPU008"); len(got) != 0 {
		t.Fatalf("idle stretch = %+v", got)
	}
}

func TestIdleStretchThreshold(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 1)
	w.pod("ml", "day-0", "n1", "day", 1, always)
	// Idle for steps 0 to 2 and 8 to 10: two stretches of three hours.
	w.vllm("ml", "day-0", "m", during(3, 7), nil, 9000, 40)
	got := findings(w.run(), "GPU008")
	if len(got) != 1 || !near(got[0].WasteGPUHours, 5) || !strings.Contains(strings.Join(got[0].Evidence, "\n"), "in 2 stretches") {
		t.Fatalf("idle stretch = %+v", got)
	}
	// With a longer threshold neither stretch counts, and with 0 the rule is off.
	for _, hours := range []float64{4, 0} {
		r := w.runWith(func(th *Thresholds) { th.IdleStretch = hours })
		if got := findings(r, "GPU008"); len(got) != 0 {
			t.Errorf("--idle-stretch %g: %+v", hours, got)
		}
	}
}

func TestIdleStretchFromTheWindowsStart(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 1)
	w.pod("ml", "late-0", "n1", "late", 1, always)
	w.vllm("ml", "late-0", "m", during(5, 10), nil, 9000, 40)
	got := findings(w.run(), "GPU008")
	// The first sample stands for the step before the window; the stretch is shown from the window's start.
	if len(got) != 1 || !strings.Contains(strings.Join(got[0].Evidence, "\n"), "idle Nov 12 00:00 to 04:00 UTC (5.0 h)") {
		t.Fatalf("idle stretch = %+v", got)
	}
}

func TestIdleStretchSkipsAModelWithNoTraffic(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 1)
	w.pod("ml", "old-0", "n1", "old", 1, always)
	w.vllm("ml", "old-0", "m", constant(0), nil, 0, 0)
	r := w.run()
	// The no-traffic rule names the cause and takes every hour; nothing is left for a stretch.
	if got := findings(r, "GPU008"); len(got) != 0 || len(findings(r, "GPU002")) != 1 {
		t.Fatalf("findings = %+v", r.Findings)
	}
}

// A pod not ready for the first six hours, idle in them, and busy in the last five: the not-ready rule has the six
// hours, and the idle stretch they also are is the same hours, not six of the pod's others.
func TestIdleStretchDoesNotCountNotReadyHoursAgain(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 1)
	w.pod("ml", "probe-0", "n1", "probe", 1, always)
	w.vllm("ml", "probe-0", "m", during(6, 10), nil, 9000, 40)
	w.activity("ml", "probe-0", "GPU-1", during(6, 10))
	w.ready("ml", "probe-0", readyFrom(6))
	r := w.run()
	if got := findings(r, "GPU013"); len(got) != 1 || !near(got[0].WasteGPUHours, 6) {
		t.Fatalf("not ready = %+v", got)
	}
	if got := findings(r, "GPU008"); len(got) != 0 || !near(r.Summary.WasteGPUHours, 6) {
		t.Errorf("waste = %v GPU-hours, want the 6 not ready; idle stretch = %+v", r.Summary.WasteGPUHours, got)
	}
	// Not ready for the first three of the six only: the other three are the stretch's; its half hour of
	// grace is the first, which the not-ready rule has.
	w.s.Range["pod_ready"] = nil
	w.ready("ml", "probe-0", readyFrom(3))
	r = w.run()
	if got := findings(r, "GPU008"); len(got) != 1 || !near(got[0].WasteGPUHours, 3) || !near(r.Summary.WasteGPUHours, 6) {
		t.Errorf("waste = %v GPU-hours, want 6; idle stretch = %+v", r.Summary.WasteGPUHours, got)
	}
}

// Two replicas of which one was never scraped: that no request ran on any replica is not known, for the silent one
// may have had them all.
func TestIdleStretchNeedsEveryReplicaToReport(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 2)
	w.pod("ml", "chat-a", "n1", "chat", 1, always)
	w.vllm("ml", "chat-a", "m", during(0, 1), nil, 100, 2)
	w.pod("ml", "chat-b", "n1", "chat", 1, func(i int) bool { return i >= 4 })
	got := findings(w.run(), "GPU008")
	// The stretch is the two hours before the second replica came, less the half hour of grace.
	if len(got) != 1 || !near(got[0].WasteGPUHours, 1.5) {
		t.Errorf("idle stretch = %+v, want the 1.5 GPU-hours before the silent replica", got)
	}
}
