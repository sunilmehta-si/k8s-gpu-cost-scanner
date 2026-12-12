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
