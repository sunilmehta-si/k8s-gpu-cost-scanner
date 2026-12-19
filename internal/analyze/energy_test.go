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

// A replica the exporter reported no power for adds tokens and no energy: the energy per token is of the
// replicas that have both.
func TestEnergyPerTokenCountsThePoweredReplicasTokens(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 4)
	w.pod("ml", "chat-0", "n1", "chat", 2, always)
	w.activity("ml", "chat-0", "GPU-a", constant(0.6))
	w.activity("ml", "chat-0", "GPU-b", constant(0.6))
	w.power("ml", "chat-0", "GPU-a", 300)
	w.power("ml", "chat-0", "GPU-b", 200)
	w.vllm("ml", "chat-0", "m", constant(2), nil, 2e6, 500)
	w.pod("ml", "chat-1", "n1", "chat", 2, always)
	w.activity("ml", "chat-1", "GPU-c", constant(0.6))
	w.activity("ml", "chat-1", "GPU-d", constant(0.6))
	w.vllm("ml", "chat-1", "m", constant(2), nil, 2e6, 500)
	r := w.run()
	if len(r.Models) != 1 {
		t.Fatalf("models = %+v", r.Models)
	}
	m := r.Models[0]
	if want := m.EnergyKWh / 2; m.GenerationTokens != 4e6 || !near(m.KWhPerMillionTokens, want) {
		t.Errorf("%v kWh per million tokens, want %v (model %+v)", m.KWhPerMillionTokens, want, m)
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

// Emissions and the price of electricity come from figures the caller gives; without them the report has neither.
func TestEmissionsAndEnergyCost(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 2)
	w.pod("ml", "chat-0", "n1", "chat", 2, always)
	w.activity("ml", "chat-0", "GPU-a", constant(0.6))
	w.activity("ml", "chat-0", "GPU-b", constant(0.6))
	w.power("ml", "chat-0", "GPU-a", 300)
	w.power("ml", "chat-0", "GPU-b", 200)
	// 500 W for 11 hours: 5.5 kWh.
	plain := w.run().Summary
	if !near(plain.EnergyKWh, 5.5) || plain.EmissionsKg != 0 || plain.EnergyCost != 0 {
		t.Fatalf("summary = %+v", plain)
	}
	s := w.runOpts(Options{CarbonIntensity: 400, EnergyPrice: 0.2}).Summary
	if !near(s.EmissionsKg, 2.2) || !near(s.EnergyCost, 1.1) || s.CarbonIntensity != 400 || s.EnergyPrice != 0.2 {
		t.Errorf("summary = %+v", s)
	}
	// No power reported: nothing to convert, and no figure of zero that reads as a measurement.
	w.s.Instant["gpu_power_watts"] = nil
	none := w.runOpts(Options{CarbonIntensity: 400, EnergyPrice: 0.2}).Summary
	if none.EmissionsKg != 0 || none.CarbonIntensity != 0 || none.EnergyCost != 0 || none.EnergyPrice != 0 {
		t.Errorf("without power: %+v", none)
	}
}
