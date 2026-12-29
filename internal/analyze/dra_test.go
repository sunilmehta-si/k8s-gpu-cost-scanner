package analyze

import (
	"strings"
	"testing"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
)

// Pods refer to ResourceClaims and the claims themselves are not exported: the report says what it cannot see.
func TestBlindSpotForClaimsNotExported(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "NVIDIA A100-SXM4-80GB", 2)
	w.pod("ml", "llama-0", "n1", "llama", 1, func(int) bool { return true })
	w.activity("ml", "llama-0", "GPU-1", func(int) float64 { return 0.8 })
	spot := func() *BlindSpot {
		for _, b := range w.run().BlindSpots {
			if b.Code == "B006" {
				return &b
			}
		}
		return nil
	}
	if b := spot(); b != nil {
		t.Fatalf("no pod refers to a claim, yet: %+v", b)
	}
	w.s.Instant["pod_resource_claims"] = []prom.Sample{
		{Labels: prom.Labels{"namespace": "ml", "pod": "train-0"}, Value: 1},
		{Labels: prom.Labels{"namespace": "ml", "pod": "train-1"}, Value: 2},
	}
	b := spot()
	if b == nil || !strings.Contains(b.Detail, "2 pods refer to ResourceClaims") || !strings.Contains(b.Detail, "--resources") {
		t.Fatalf("blind spot = %+v", b)
	}
	w.s.Instant["pod_resource_claims"] = w.s.Instant["pod_resource_claims"][:1]
	if b := spot(); b == nil || !strings.Contains(b.Detail, "1 pod refers to ResourceClaims") {
		t.Errorf("blind spot = %+v", b)
	}
	// With the claims exported and read, there is nothing the report cannot see, whatever the claims hold.
	w.s.Queries["dra_claim_devices"] = "max by (namespace, resourceclaim, pool, device, share_id) (...)"
	if b := spot(); b != nil {
		t.Errorf("claims were read, yet: %+v", b)
	}
}

// A node that offers its GPUs through ResourceSlices, with one of its four claimed: the three left are a finding
// when the DCGM exporter confirms the node has four GPUs, and none when it reports no GPU of the node.
func TestUnclaimedGPUsOnADRANode(t *testing.T) {
	build := func(exporter bool) *Report {
		w := newWorld(t)
		w.s.Range["node_dra_devices"] = []prom.Series{{Labels: prom.Labels{"node": "n1", "pool": "n1"}, Points: w.series(func(int) float64 { return 4 })}}
		w.s.Range["dra_claim_devices"] = []prom.Series{{
			Labels: prom.Labels{"namespace": "ml", "resourceclaim": "llama-gpu", "pool": "n1", "device": "gpu-0"}, Points: w.series(func(int) float64 { return 1 }),
		}}
		w.s.Range["dra_claim_pods"] = []prom.Series{{
			Labels: prom.Labels{"namespace": "ml", "resourceclaim": "llama-gpu", "pod": "llama-0", "node": "n1"}, Points: w.series(func(int) float64 { return 1 }),
		}}
		if exporter {
			w.loose("n1", "0", "ml", "llama-0", func(int) float64 { return 0.8 })
			for _, index := range []string{"1", "2", "3"} {
				w.loose("n1", index, "", "", func(int) float64 { return 0 })
			}
		}
		return w.run()
	}
	var stranded *Finding
	for _, fd := range build(true).Findings {
		if fd.Rule == "GPU004" {
			stranded = &fd
		}
	}
	// Eleven hourly steps of three GPUs.
	if stranded == nil || stranded.Target != "node/n1" || stranded.WasteGPUHours != 33 {
		t.Fatalf("with the exporter: %+v", stranded)
	}
	r := build(false)
	for _, fd := range r.Findings {
		if fd.Rule == "GPU004" {
			t.Errorf("without the exporter the slice's count is unchecked, yet: %+v", fd)
		}
	}
	noted := false
	for _, b := range r.BlindSpots {
		noted = noted || strings.Contains(b.Detail, "the GPUs no pod claimed on it are not reported")
	}
	if !noted {
		t.Errorf("no blind spot says the node's unclaimed GPUs are left out: %+v", r.BlindSpots)
	}
}

// A finding about pods that hold their GPUs through ResourceClaims names the claims.
func TestFindingsNameTheClaims(t *testing.T) {
	w := newWorld(t)
	w.s.Range["node_dra_devices"] = []prom.Series{{Labels: prom.Labels{"node": "n1", "pool": "n1"}, Points: w.series(func(int) float64 { return 3 })}}
	claim := func(name, device string, pods ...string) {
		w.s.Range["dra_claim_devices"] = append(w.s.Range["dra_claim_devices"], prom.Series{
			Labels: prom.Labels{"namespace": "ml", "resourceclaim": name, "pool": "n1", "device": device}, Points: w.series(func(int) float64 { return 1 }),
		})
		for _, pod := range pods {
			w.s.Range["dra_claim_pods"] = append(w.s.Range["dra_claim_pods"], prom.Series{
				Labels: prom.Labels{"namespace": "ml", "resourceclaim": name, "pod": pod, "node": "n1"}, Points: w.series(func(int) float64 { return 1 }),
			})
		}
	}
	// One idle pod with a claim of its own, and one pod that requests its GPU the old way.
	claim("notebook-gpu-x7k2p", "gpu-0", "notebook-0")
	w.loose("n1", "0", "ml", "notebook-0", func(int) float64 { return 0 })
	w.pod("ml", "plain-0", "n1", "", 1, func(int) bool { return true })
	w.loose("n1", "1", "ml", "plain-0", func(int) float64 { return 0 })
	w.loose("n1", "2", "", "", func(int) float64 { return 0 })

	found := map[string]Finding{}
	for _, fd := range w.run().Findings {
		found[fd.Target] = fd
	}
	nb := found["ml/Pod/notebook-0"]
	if nb.Rule != "GPU001" || len(nb.Claims) != 1 || nb.Claims[0] != "notebook-gpu-x7k2p" ||
		!strings.Contains(strings.Join(nb.Evidence, "\n"), "it holds its GPUs through ResourceClaim notebook-gpu-x7k2p (Dynamic Resource Allocation)") {
		t.Errorf("notebook-0: %+v", nb)
	}
	plain := found["ml/Pod/plain-0"]
	if plain.Rule != "GPU001" || len(plain.Claims) != 0 || strings.Contains(strings.Join(plain.Evidence, "\n"), "ResourceClaim") {
		t.Errorf("plain-0: %+v", plain)
	}
}

// The rules that record their findings themselves name the claims too: a model idle for hours at a stretch, a
// server busy for little of its time, and work much smaller than its GPU.
func TestWorkloadAndAdviceFindingsNameTheClaims(t *testing.T) {
	w := newWorld(t)
	w.widen(t, 24)
	w.s.Range["node_dra_devices"] = []prom.Series{{Labels: prom.Labels{"node": "n1", "pool": "n1"}, Points: w.series(constant(3))}}
	claim := func(name, device, pod string) {
		w.s.Range["dra_claim_devices"] = append(w.s.Range["dra_claim_devices"], prom.Series{
			Labels: prom.Labels{"namespace": "ml", "resourceclaim": name, "pool": "n1", "device": device}, Points: w.series(constant(1)),
		})
		w.s.Range["dra_claim_pods"] = append(w.s.Range["dra_claim_pods"], prom.Series{
			Labels: prom.Labels{"namespace": "ml", "resourceclaim": name, "pod": pod, "node": "n1"}, Points: w.series(constant(1)),
		})
	}
	firstEight := func(v float64) func(int) float64 {
		return func(i int) float64 {
			if i < 8 {
				return v
			}
			return 0
		}
	}
	// Busy for eight hours, then idle for the rest of the day.
	claim("nightly-gpu", "gpu-0", "nightly-0")
	w.loose("n1", "0", "ml", "nightly-0", firstEight(0.5))
	w.vllm("ml", "nightly-0", "m", firstEight(2), constant(0.2), 1e6, 500)
	// A request in every other hour, each on a GPU it loads lightly.
	claim("bursts-gpu", "gpu-1", "bursts-0")
	w.loose("n1", "1", "ml", "bursts-0", constant(0.5))
	w.vllm("ml", "bursts-0", "m", func(i int) float64 { return float64(i % 6 / 5) }, constant(0.2), 1e6, 500)
	// Always answering, at a tenth of the GPU.
	claim("small-gpu", "gpu-2", "small-0")
	w.loose("n1", "2", "ml", "small-0", constant(0.1))
	w.vllm("ml", "small-0", "m", constant(1), constant(0.1), 1e6, 500)

	r := w.runWith(func(t *Thresholds) { t.IdleStretch = 6 })
	for rule, want := range map[string][2]string{
		"GPU008": {"ml/Pod/nightly-0", "nightly-gpu"},
		"GPU006": {"ml/Pod/bursts-0", "bursts-gpu"},
		"GPU007": {"ml/Pod/small-0", "small-gpu"},
	} {
		var fd *Finding
		for _, f := range findings(r, rule) {
			if f.Target == want[0] {
				fd = &f
			}
		}
		if fd == nil {
			t.Errorf("no %s finding on %s: %+v", rule, want[0], findings(r, rule))
			continue
		}
		if len(fd.Claims) != 1 || fd.Claims[0] != want[1] ||
			!strings.Contains(strings.Join(fd.Evidence, "\n"), "it holds its GPUs through ResourceClaim "+want[1]+" (Dynamic Resource Allocation)") {
			t.Errorf("%s on %s names no claim: claims %v, evidence %q", rule, want[0], fd.Claims, fd.Evidence)
		}
	}
}

// A node whose ResourceSlices list 14 devices, with no GPU of it reported to check them against: they may be two
// GPUs cut into seven. A pod that waits for four GPUs is not told the node had them free.
func TestUncheckedSlicesAreNoFreeGPUs(t *testing.T) {
	w := newWorld(t)
	w.s.Range["node_dra_devices"] = []prom.Series{{Labels: prom.Labels{"node": "n1", "pool": "n1"}, Points: w.series(constant(14))}}
	w.unschedulable("ml", "train-0", "train", 4, always)
	if got := findings(w.run(), "GPU009"); len(got) != 0 {
		t.Errorf("unschedulable while free = %+v", got)
	}
	// Reported by the exporter, the same node's GPUs are known, and free.
	for _, index := range []string{"0", "1", "2", "3"} {
		w.loose("n1", index, "", "", constant(0))
	}
	if got := findings(w.run(), "GPU009"); len(got) != 1 {
		t.Errorf("unschedulable while free = %+v", got)
	}
}
