package analyze

import (
	"strings"
	"testing"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
)

func TestStranded(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 8)
	w.node("n2", "", 4)
	// n1: 3 GPUs requested all window; 5 GPUs × 11 h = 55 GPU-hours stranded.
	w.pod("ml", "a", "n1", "", 3, always)
	// n2: fully requested.
	w.pod("ml", "b", "n2", "", 4, always)
	// DCGM sees one of n1's free GPUs, with no pod.
	w.s.Range["gpu_activity"] = append(w.s.Range["gpu_activity"], prom.Series{
		Labels: prom.Labels{"UUID": "GPU-free", "Hostname": "n1"}, Points: w.series(constant(0)),
	})
	r := w.run()
	got := findings(r, "GPU004")
	if len(got) != 1 || got[0].Target != "node/n1" || !near(got[0].WasteGPUHours, 55) || !near(got[0].WasteCost, 110) {
		t.Fatalf("stranded = %+v", got)
	}
	if got[0].Severity != High {
		t.Errorf("severity = %s", got[0].Severity)
	}
	ev := strings.Join(got[0].Evidence, " | ")
	if !strings.Contains(ev, "62.5%") || !strings.Contains(ev, "the DCGM exporter measured the node's GPUs for 11.0 GPU-hours of that: they averaged 0.0% activity") {
		t.Errorf("evidence = %s", ev)
	}
}

// The finding says how many GPUs the node offered, beside the GPU-hours they came to. On a node that time-slices
// two GPUs into eight slots that is 2 GPUs, not 8; on one that offers four 1g and two 3g slices of an A100, ten
// sevenths of a GPU, not 4; and one GPU is not "1 GPUs".
func TestStrandedCountsTheGPUsOfferedAsGPUs(t *testing.T) {
	w := newWorld(t)
	w.node("sliced", "NVIDIA H100 80GB HBM3", 8)
	w.pool("sliced", "label_nvidia_com_gpu_sharing_strategy", "time-slicing", "label_nvidia_com_gpu_count", "2", "label_nvidia_com_gpu_replicas", "4")
	w.pod("ml", "a", "sliced", "", 2, always)
	for res, n := range map[string]float64{"nvidia_com_mig_1g_10gb": 4, "nvidia_com_mig_3g_40gb": 2} {
		w.s.Range["node_gpu_allocatable"] = append(w.s.Range["node_gpu_allocatable"], prom.Series{
			Labels: prom.Labels{"node": "mig", "resource": res}, Points: w.series(constant(n)),
		})
	}
	w.s.Instant["node_labels"] = append(w.s.Instant["node_labels"], prom.Sample{Labels: prom.Labels{"node": "mig", "label_nvidia_com_gpu_product": "NVIDIA-A100-SXM4-80GB"}, Value: 1})
	w.node("single", "", 1)
	got := map[string]string{}
	for _, f := range findings(w.run(), "GPU004") {
		got[f.Target] = f.Evidence[0]
	}
	for target, want := range map[string]string{
		"node/sliced": "offered 22.0 GPU-hours (2 GPUs at most); pods requested 5.5 GPU-hours",
		"node/mig":    "offered 15.7 GPU-hours (1.4 GPUs at most); pods requested 0.0 GPU-hours",
		"node/single": "offered 11.0 GPU-hours (1 GPU at most); pods requested 0.0 GPU-hours",
	} {
		if !strings.HasPrefix(got[target], want) {
			t.Errorf("%s: evidence %q, want %q", target, got[target], want)
		}
	}
}
