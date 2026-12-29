package analyze

import (
	"strings"
	"testing"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
)

// gpu adds a DCGM activity series for one of a pod's GPUs, with the GPU's index on the node.
func (w *world) gpu(ns, pod, index string, vals func(int) float64) {
	w.s.Range["gpu_activity"] = append(w.s.Range["gpu_activity"], prom.Series{
		Labels: prom.Labels{"exported_namespace": ns, "exported_pod": pod, "UUID": "GPU-" + pod + "-" + index, "gpu": index, "modelName": "NVIDIA H100 80GB HBM3"},
		Points: w.series(vals),
	})
}

func TestPartlyIdle(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 16)
	// Asks for four GPUs and trains on two: 2 idle GPUs × 11 h = 22 GPU-hours.
	w.pod("training", "distill-0", "n1", "", 4, always)
	w.gpu("training", "distill-0", "0", constant(0.9))
	w.gpu("training", "distill-0", "1", constant(0.85))
	w.gpu("training", "distill-0", "2", constant(0))
	w.gpu("training", "distill-0", "3", constant(0.01))
	// Uses all four, two of them lightly: nothing to report.
	w.pod("training", "even-0", "n1", "", 4, always)
	for i, v := range []float64{0.9, 0.9, 0.2, 0.2} {
		w.gpu("training", "even-0", string(rune('0'+i)), constant(v))
	}
	// Uses none: that is GPU001's finding, not this rule's.
	w.pod("research", "notebook-0", "n1", "", 2, always)
	w.gpu("research", "notebook-0", "0", constant(0))
	w.gpu("research", "notebook-0", "1", constant(0))
	// One GPU: nothing to compare.
	w.pod("ml", "single-0", "n1", "", 1, always)
	w.gpu("ml", "single-0", "0", constant(0.7))

	r := w.runWith(func(t *Thresholds) { t.MinStrandedHours = 1e9 })
	got := findings(r, "GPU010")
	if len(got) != 1 {
		t.Fatalf("findings = %+v", got)
	}
	f := got[0]
	if f.Target != "training/Pod/distill-0" || !near(f.WasteGPUHours, 22) || !near(f.WasteCost, 44) {
		t.Errorf("finding = %+v", f)
	}
	ev := strings.Join(f.Evidence, "\n")
	for _, want := range []string{"held 4 GPUs for 11.0 hours and used 2 of them: GPU 2, GPU 3 stayed under 5.0%", "(peak 1.0%)", "the 2 GPUs it used averaged up to 90.0%"} {
		if !strings.Contains(ev, want) {
			t.Errorf("evidence lacks %q:\n%s", want, ev)
		}
	}
	// The exporter reported no memory: the finding does not guess what was loaded.
	if strings.Contains(ev, "memory") {
		t.Errorf("evidence speaks of memory nobody measured:\n%s", ev)
	}
	if idle := findings(r, "GPU001"); len(idle) != 1 || idle[0].Target != "research/Pod/notebook-0" {
		t.Errorf("idle findings = %+v", idle)
	}
	// 22 GPU-hours here and 22 for the notebook, each counted once.
	if !near(r.Summary.WasteGPUHours, 44) {
		t.Errorf("waste = %v", r.Summary.WasteGPUHours)
	}
}

func TestPartlyIdleNeedsMeasuredGPUs(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 8)
	// The second GPU reported on three steps of eleven: too little to call it idle.
	w.pod("training", "gappy-0", "n1", "", 2, always)
	w.gpu("training", "gappy-0", "0", constant(0.9))
	w.s.Range["gpu_activity"] = append(w.s.Range["gpu_activity"], prom.Series{
		Labels: prom.Labels{"exported_namespace": "training", "exported_pod": "gappy-0", "UUID": "GPU-gappy-1", "gpu": "1"},
		Points: w.series(constant(0))[:3],
	})
	// A burst on the otherwise quiet GPU at the 95th percentile: it is used.
	w.pod("training", "bursty-0", "n1", "", 2, always)
	w.gpu("training", "bursty-0", "0", constant(0.9))
	w.gpu("training", "bursty-0", "1", func(i int) float64 {
		if i >= 9 {
			return 0.7
		}
		return 0
	})
	// Held for two steps, under the minimum set below.
	w.pod("training", "blip-0", "n1", "", 2, func(i int) bool { return i < 2 })
	w.gpu("training", "blip-0", "0", constant(0.9))
	w.gpu("training", "blip-0", "1", constant(0))
	if got := findings(w.runWith(func(t *Thresholds) { t.MinHours = 4 }), "GPU010"); len(got) != 0 {
		t.Errorf("findings = %+v", got)
	}
}

// A model server on four GPUs with two idle is found by this rule, and its idle GPUs' memory is read.
func TestPartlyIdleServingPod(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 4)
	w.pod("ml", "llama-0", "n1", "llama", 4, always)
	for i, v := range []float64{0.6, 0.6, 0, 0} {
		w.gpu("ml", "llama-0", string(rune('0'+i)), constant(v))
	}
	w.vllm("ml", "llama-0", "m", constant(4), constant(0.3), 2e6, 500)
	for _, idx := range []string{"2", "3"} {
		w.s.Instant["gpu_memory_total_bytes"] = append(w.s.Instant["gpu_memory_total_bytes"], prom.Sample{Labels: prom.Labels{"UUID": "GPU-llama-0-" + idx}, Value: 80e9})
		w.s.Range["gpu_memory_used_bytes"] = append(w.s.Range["gpu_memory_used_bytes"], prom.Series{Labels: prom.Labels{"UUID": "GPU-llama-0-" + idx}, Points: w.series(constant(1e9))})
	}
	got := findings(w.run(), "GPU010")
	if len(got) != 1 || got[0].Target != "ml/Deployment/llama" || !near(got[0].WasteGPUHours, 22) {
		t.Fatalf("findings = %+v", got)
	}
	if ev := strings.Join(got[0].Evidence, "\n"); !strings.Contains(ev, "the idle GPUs had next to no memory in use: the workload never touched them") {
		t.Errorf("evidence = %s", ev)
	}
}

// On a node that time-slices its GPUs a pod holds a slot of each GPU, not the GPU: two slots of a quarter each for
// 11 hours are 5.5 GPU-hours, and the slot on the idle GPU is half of them. Counted as a whole GPU it took all of
// the pod's hours, the busy slot's too.
func TestPartlyIdleOnATimeSlicedNodeCountsTheSlot(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "NVIDIA H100 80GB HBM3", 8)
	w.pool("n1", "label_nvidia_com_gpu_sharing_strategy", "time-slicing", "label_nvidia_com_gpu_count", "2", "label_nvidia_com_gpu_replicas", "4")
	w.pod("training", "sliced-0", "n1", "", 2, always)
	w.gpu("training", "sliced-0", "0", constant(0.9))
	w.gpu("training", "sliced-0", "1", constant(0))
	r := w.runWith(func(t *Thresholds) { t.MinStrandedHours = 1e9 })
	got := findings(r, "GPU010")
	if len(got) != 1 || !near(r.Summary.RequestedGPUHours, 5.5) {
		t.Fatalf("findings = %+v, requested %v", got, r.Summary.RequestedGPUHours)
	}
	if !near(got[0].WasteGPUHours, 2.75) || !near(got[0].WasteCost, 5.5) {
		t.Errorf("waste = %v GPU-hours, %v: want the idle slot's 2.75 and 5.50", got[0].WasteGPUHours, got[0].WasteCost)
	}
}

// Two pods share one ResourceClaim of two GPUs, so each holds half of each GPU. One of the GPUs is idle: that is
// 11 GPU-hours between the two pods, not the 22 both GPUs come to.
func TestPartlyIdleOnASharedClaimCountsThePodsPart(t *testing.T) {
	w := newWorld(t)
	w.s.Range["node_dra_devices"] = []prom.Series{{Labels: prom.Labels{"node": "n1", "pool": "n1"}, Points: w.series(constant(2))}}
	for _, device := range []string{"gpu-0", "gpu-1"} {
		w.s.Range["dra_claim_devices"] = append(w.s.Range["dra_claim_devices"], prom.Series{
			Labels: prom.Labels{"namespace": "ml", "resourceclaim": "pair", "pool": "n1", "device": device}, Points: w.series(constant(1)),
		})
	}
	for _, pod := range []string{"worker-0", "worker-1"} {
		w.s.Range["dra_claim_pods"] = append(w.s.Range["dra_claim_pods"], prom.Series{
			Labels: prom.Labels{"namespace": "ml", "resourceclaim": "pair", "pod": pod, "node": "n1"}, Points: w.series(constant(1)),
		})
		w.loose("n1", "0", "ml", pod, constant(0.9))
		w.loose("n1", "1", "ml", pod, constant(0))
	}
	r := w.runWith(func(t *Thresholds) { t.MinStrandedHours = 1e9 })
	got := findings(r, "GPU010")
	if len(got) != 2 || !near(r.Summary.RequestedGPUHours, 22) {
		t.Fatalf("findings = %+v, requested %v", got, r.Summary.RequestedGPUHours)
	}
	for _, f := range got {
		if !near(f.WasteGPUHours, 5.5) {
			t.Errorf("%s: waste = %v GPU-hours, want its half of the idle GPU, 5.5", f.Target, f.WasteGPUHours)
		}
	}
	if !near(r.Summary.WasteGPUHours, 11) {
		t.Errorf("waste = %v GPU-hours, want the one idle GPU's 11", r.Summary.WasteGPUHours)
	}
}

// A model server on two GPUs uses one, for the four hours it has traffic. The idle-stretch rule has both GPUs for
// the seven idle hours less its half hour of grace; the unused GPU is this rule's for the rest, 4.5 hours. It took
// all the pod's hours, the busy GPU's busy ones too.
func TestPartlyIdleDoesNotCountAnIdleStretchAgain(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 2)
	w.pod("ml", "tp-0", "n1", "tp", 2, always)
	w.gpu("ml", "tp-0", "0", during(0, 3))
	w.gpu("ml", "tp-0", "1", constant(0))
	w.vllm("ml", "tp-0", "m", during(0, 3), nil, 9000, 40)
	r := w.run()
	if got := findings(r, "GPU008"); len(got) != 1 || !near(got[0].WasteGPUHours, 13) {
		t.Fatalf("idle stretch = %+v", got)
	}
	if got := findings(r, "GPU010"); len(got) != 1 || !near(got[0].WasteGPUHours, 4.5) {
		t.Errorf("partly idle = %+v", got)
	}
	if !near(r.Summary.WasteGPUHours, 17.5) {
		t.Errorf("waste = %v of 22 GPU-hours, want 17.5", r.Summary.WasteGPUHours)
	}
}
