package analyze

import (
	"strings"
	"testing"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
)

// restarts records container restarts for a pod and, when reason is set, why a container last terminated.
func (w *world) restarts(ns, pod string, n float64, reason string) {
	w.s.Instant["pod_restarts"] = append(w.s.Instant["pod_restarts"], prom.Sample{Labels: prom.Labels{"namespace": ns, "pod": pod}, Value: n})
	if reason != "" {
		w.s.Instant["pod_last_terminated"] = append(w.s.Instant["pod_last_terminated"],
			prom.Sample{Labels: prom.Labels{"namespace": ns, "pod": pod, "reason": reason}, Value: 1})
	}
}

func TestRestartLoop(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 16)
	// A server that is OOM-killed while loading, 44 times in 11 hours: never serves, never shows an engine.
	w.pod("ml", "loader-0", "n1", "loader", 2, always)
	w.activity("ml", "loader-0", "GPU-1", constant(0.01))
	w.activity("ml", "loader-0", "GPU-2", constant(0.01))
	w.restarts("ml", "loader-0", 44, "OOMKilled")
	// A server that crashes now and then and serves in between: reported, nothing counted.
	w.pod("ml", "flaky-0", "n1", "flaky", 1, always)
	w.activity("ml", "flaky-0", "GPU-3", constant(0.5))
	w.vllm("ml", "flaky-0", "m", constant(3), constant(0.4), 2e6, 900)
	w.restarts("ml", "flaky-0", 6, "Error")
	// A training job that crashes and trains again.
	w.pod("training", "sweep-0", "n1", "", 1, always)
	w.activity("training", "sweep-0", "GPU-4", constant(0.8))
	w.restarts("training", "sweep-0", 5, "")
	// Four restarts: under the threshold. An idle pod all the same, so GPU001 has it.
	w.pod("research", "notebook-0", "n1", "", 1, always)
	w.activity("research", "notebook-0", "GPU-5", constant(0))
	w.restarts("research", "notebook-0", 4, "Error")
	// In a loop, and nothing measured its GPU: no waste on a guess.
	w.pod("training", "blind-0", "n1", "", 1, always)
	w.restarts("training", "blind-0", 9, "Error")

	r := w.runWith(func(t *Thresholds) { t.MinStrandedHours = 1e9 })
	got := map[string]Finding{}
	for _, f := range findings(r, "GPU011") {
		got[f.Target] = f
	}
	if len(got) != 4 {
		t.Fatalf("findings = %+v", got)
	}
	f := got["ml/Deployment/loader"]
	if !near(f.WasteGPUHours, 22) || f.Severity != Medium {
		t.Errorf("loader = %+v", f)
	}
	ev := strings.Join(f.Evidence, "\n")
	for _, want := range []string{
		"its containers restarted 44 times in the 11.0 hours it held 2 GPUs: one restart every 15m0s",
		"last termination: OOMKilled (the kernel enforcing the container's limit on host memory, not GPU memory)",
		"GPU activity stayed idle: average 1.0%, 95th percentile 1.0%",
	} {
		if !strings.Contains(ev, want) {
			t.Errorf("evidence lacks %q:\n%s", want, ev)
		}
	}
	if !strings.Contains(f.Recommendation, "memory limit") || !strings.Contains(f.Recommendation, "scale the workload to zero") {
		t.Errorf("recommendation = %s", f.Recommendation)
	}
	for target, want := range map[string]string{
		"ml/Deployment/flaky":  "vLLM (m) still answered requests between restarts",
		"training/Pod/sweep-0": "GPU activity averaged 80.0% between restarts",
		"training/Pod/blind-0": "GPU activity was not measured",
	} {
		f := got[target]
		if f.WasteGPUHours != 0 || f.Severity != Info || !strings.Contains(strings.Join(f.Evidence, "\n"), want) {
			t.Errorf("%s = %+v", target, f)
		}
		if !strings.Contains(f.Recommendation, "kubectl logs --previous") || strings.Contains(f.Recommendation, "scale the workload to zero") {
			t.Errorf("%s recommendation = %s", target, f.Recommendation)
		}
	}
	// The loader's hours are counted once, here, and not again as an idle pod; the notebook is GPU001's.
	idle := findings(r, "GPU001")
	if len(idle) != 1 || idle[0].Target != "research/Pod/notebook-0" {
		t.Errorf("idle = %+v", idle)
	}
	if !near(r.Summary.WasteGPUHours, 22+11) {
		t.Errorf("waste = %v", r.Summary.WasteGPUHours)
	}
}

func TestRestartLoopServerThatNeverServed(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 4)
	// The server comes up between crashes, long enough to be scraped, and answers nothing.
	w.pod("ml", "broken-0", "n1", "broken", 1, always)
	w.activity("ml", "broken-0", "GPU-1", constant(0.3))
	w.vllm("ml", "broken-0", "m", constant(0), constant(0), 0, 0)
	w.restarts("ml", "broken-0", 20, "Error")
	r := w.run()
	got := findings(r, "GPU011")
	if len(got) != 1 || !near(got[0].WasteGPUHours, 11) {
		t.Fatalf("findings = %+v", got)
	}
	if !strings.Contains(strings.Join(got[0].Evidence, "\n"), "vLLM (m) answered no request in the window") {
		t.Errorf("evidence = %v", got[0].Evidence)
	}
	// Named once, by its cause: not also as a model with no traffic.
	if other := findings(r, "GPU002"); len(other) != 0 {
		t.Errorf("GPU002 = %+v", other)
	}
}

func TestRestartLoopCanBeTurnedOff(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 4)
	w.pod("ml", "loader-0", "n1", "loader", 1, always)
	w.activity("ml", "loader-0", "GPU-1", constant(0))
	w.restarts("ml", "loader-0", 44, "OOMKilled")
	r := w.runWith(func(t *Thresholds) { t.RestartLoop = 0 })
	if got := findings(r, "GPU011"); len(got) != 0 {
		t.Errorf("findings = %+v", got)
	}
	// The idle rule still has the pod.
	if got := findings(r, "GPU001"); len(got) != 1 {
		t.Errorf("idle = %+v", got)
	}
}
