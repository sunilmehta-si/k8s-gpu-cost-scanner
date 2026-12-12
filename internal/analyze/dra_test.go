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
