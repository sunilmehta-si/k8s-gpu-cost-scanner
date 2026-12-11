package analyze

import (
	"strings"
	"testing"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
)

// loose adds a DCGM activity series for a GPU the exporter maps to no pod that requested GPUs. When pod is set
// the exporter names it, in namespace ns.
func (w *world) loose(node, index, ns, pod string, vals func(int) float64) {
	l := prom.Labels{"Hostname": node, "UUID": "GPU-" + node + "-" + index, "gpu": index, "namespace": "gpu-operator", "pod": "nvidia-dcgm-exporter-" + node}
	if pod != "" {
		l["exported_namespace"], l["exported_pod"] = ns, pod
	}
	w.s.Range["gpu_activity"] = append(w.s.Range["gpu_activity"], prom.Series{Labels: l, Points: w.series(vals)})
}

func TestOffBooks(t *testing.T) {
	w := newWorld(t)
	// Eight GPUs: two requested and busy, two busy with no request, four idle.
	w.node("n1", "", 8)
	w.pod("ml", "trainer-0", "n1", "", 2, always)
	w.gpu("ml", "trainer-0", "0", constant(0.9))
	w.gpu("ml", "trainer-0", "1", constant(0.9))
	w.loose("n1", "2", "", "", constant(0.7))
	w.loose("n1", "3", "", "", func(i int) float64 {
		if i < 5 {
			return 0.5
		}
		return 0
	})
	for _, idx := range []string{"4", "5", "6", "7"} {
		w.loose("n1", idx, "", "", constant(0))
	}
	r := w.run()
	got := findings(r, "GPU012")
	if len(got) != 1 {
		t.Fatalf("findings = %+v", got)
	}
	f := got[0]
	// GPU 2 for 11 steps and GPU 3 for 5, an hour each.
	if f.Target != "node/n1" || !near(f.BusyGPUHours, 16) || !near(f.BusyCost, 32) || f.WasteGPUHours != 0 || f.Severity != Medium {
		t.Errorf("finding = %+v", f)
	}
	ev := strings.Join(f.Evidence, "\n")
	for _, want := range []string{
		"2 GPUs ran work for 16.0 GPU-hours while no pod had requested them: GPU 2 (11.0 hours, 70.0% busy), GPU 3 (5.0 hours, 50.0% busy)",
		"the DCGM exporter names no pod on them",
	} {
		if !strings.Contains(ev, want) {
			t.Errorf("evidence lacks %q:\n%s", want, ev)
		}
	}
	// 8 GPUs × 11 h offered, 22 requested, 16 in use off the books: 50 sat idle, and only those are waste.
	stranded := findings(r, "GPU004")
	if len(stranded) != 1 || !near(stranded[0].WasteGPUHours, 50) {
		t.Fatalf("stranded = %+v", stranded)
	}
	sev := strings.Join(stranded[0].Evidence, "\n")
	for _, want := range []string{"75.0% of the node's GPU time (66.0 GPU-hours) no pod requested", "16.0 GPU-hours of it ran work all the same (see GPU012) and is not counted here: 50.0 GPU-hours sat idle"} {
		if !strings.Contains(sev, want) {
			t.Errorf("stranded evidence lacks %q:\n%s", want, sev)
		}
	}
	if !near(r.Summary.WasteGPUHours, 50) {
		t.Errorf("waste = %v", r.Summary.WasteGPUHours)
	}
}

// A pod the exporter names, which requested no GPU, is named in the finding.
func TestOffBooksNamesThePod(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 2)
	w.loose("n1", "0", "research", "sneaky-0", constant(0.8))
	w.loose("n1", "1", "", "", constant(0))
	got := findings(w.run(), "GPU012")
	if len(got) != 1 || !near(got[0].BusyGPUHours, 11) {
		t.Fatalf("findings = %+v", got)
	}
	if ev := strings.Join(got[0].Evidence, "\n"); !strings.Contains(ev, "names the pods on them, which request no nvidia.com/gpu: research/sneaky-0") {
		t.Errorf("evidence = %s", ev)
	}
}

// With the exporter's pod mapping off, every GPU looks unrequested and busy. A node is credited no more busy
// GPUs than it had unrequested, so nothing is reported for GPUs pods did request.
func TestOffBooksIsCappedByUnrequestedGPUs(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 2)
	w.pod("ml", "a-0", "n1", "a", 1, always)
	w.pod("ml", "b-0", "n1", "b", 1, always)
	w.loose("n1", "0", "", "", constant(0.9))
	w.loose("n1", "1", "", "", constant(0.9))
	if got := findings(w.run(), "GPU012"); len(got) != 0 {
		t.Errorf("findings = %+v", got)
	}
}

func TestOffBooksLeavesOutIdleAndBriefUse(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 2)
	// A health check's blip at 3%, and half an hour of real use: under --min-hours.
	w.loose("n1", "0", "", "", constant(0.03))
	w.loose("n1", "1", "", "", func(i int) float64 {
		if i == 4 {
			return 0.9
		}
		return 0
	})
	r := w.runWith(func(t *Thresholds) { t.MinHours = 2 })
	if got := findings(r, "GPU012"); len(got) != 0 {
		t.Errorf("findings = %+v", got)
	}
	if st := findings(r, "GPU004"); len(st) != 1 || !near(st[0].WasteGPUHours, 22) {
		t.Errorf("stranded = %+v", st)
	}
}
