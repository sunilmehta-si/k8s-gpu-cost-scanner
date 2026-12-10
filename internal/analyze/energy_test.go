package analyze

import (
	"testing"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
)

// power adds the DCGM exporter's average power for one of a pod's GPUs.
func (w *world) power(ns, pod, uuid string, watts float64) {
	w.s.Instant["gpu_power_watts"] = append(w.s.Instant["gpu_power_watts"], prom.Sample{
		Labels: prom.Labels{"exported_namespace": ns, "exported_pod": pod, "UUID": uuid}, Value: watts,
	})
}

func TestEnergyIsPowerTimesTheHoursHeld(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 4)
	w.pod("ml", "chat-0", "n1", "chat", 2, always)
	w.activity("ml", "chat-0", "GPU-a", constant(0.6))
	w.activity("ml", "chat-0", "GPU-b", constant(0.6))
	w.power("ml", "chat-0", "GPU-a", 300)
	w.power("ml", "chat-0", "GPU-b", 200)
	w.vllm("ml", "chat-0", "m", constant(2), nil, 2e6, 500)
	// A pod the exporter reported no power for: its GPU-hours count against the powered share.
	w.pod("batch", "train-0", "n1", "", 2, always)
	w.activity("batch", "train-0", "GPU-c", constant(0.9))
	r := w.run()

	hours := r.Summary.RequestedGPUHours / 4
	want := 500 * hours / 1000
	if !near(r.Summary.EnergyKWh, want) || !near(r.Summary.PoweredShare, 0.5) {
		t.Errorf("summary energy = %v kWh over %v of GPU-hours, want %v over 0.5", r.Summary.EnergyKWh, r.Summary.PoweredShare, want)
	}
	if len(r.Models) != 1 || !near(r.Models[0].EnergyKWh, want) || !near(r.Models[0].KWhPerMillionTokens, want/2) {
		t.Errorf("models = %+v", r.Models)
	}
	for _, ns := range r.Namespaces {
		if ns.Namespace == "ml" && !near(ns.EnergyKWh, want) || ns.Namespace == "batch" && ns.EnergyKWh != 0 {
			t.Errorf("namespace %s energy = %v", ns.Namespace, ns.EnergyKWh)
		}
	}
	for _, wl := range r.Workloads {
		if wl.Name == "chat" && !near(wl.EnergyKWh, want) {
			t.Errorf("workload energy = %v", wl.EnergyKWh)
		}
	}
}

func TestNoPowerMeansNoEnergy(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 1)
	w.pod("ml", "chat-0", "n1", "chat", 1, always)
	w.activity("ml", "chat-0", "GPU-a", constant(0.6))
	r := w.run()
	if r.Summary.EnergyKWh != 0 || r.Summary.PoweredShare != 0 {
		t.Errorf("summary = %+v", r.Summary)
	}
}
