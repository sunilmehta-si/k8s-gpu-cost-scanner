package analyze

import (
	"reflect"
	"testing"
)

func TestByTargetMergesOneWorkloadsPods(t *testing.T) {
	a := Finding{Rule: "GPU001", Target: "ml/Deployment/batch", Severity: Low, Pods: []string{"batch-0"}, Node: "gpu-a",
		Evidence: []string{"idle"}, WasteGPUHours: 2, WasteCost: 8, Priced: true}
	b := Finding{Rule: "GPU001", Target: "ml/Deployment/batch", Severity: Medium, Pods: []string{"batch-1"}, Node: "gpu-b",
		Evidence: []string{"idle", "no memory"}, WasteGPUHours: 5, WasteCost: 20, Priced: true}
	other := Finding{Rule: "GPU011", Target: "ml/Deployment/batch", Severity: High, WasteGPUHours: 30}
	got := ByTarget([]Finding{a, other, b})
	if len(got) != 2 || got[0].Rule != "GPU001" || got[1].Rule != "GPU011" {
		t.Fatalf("got %+v", got)
	}
	m := got[0]
	if m.WasteGPUHours != 7 || m.WasteCost != 28 || !m.Priced || m.Severity != Medium || m.Node != "" ||
		!reflect.DeepEqual(m.Pods, []string{"batch-0", "batch-1"}) || !reflect.DeepEqual(m.Evidence, []string{"idle", "no memory"}) {
		t.Errorf("merged = %+v", m)
	}
	// The input is left as it was.
	if len(a.Pods) != 1 || len(a.Evidence) != 1 {
		t.Errorf("input changed: %+v", a)
	}
	// One part without a price leaves the sum without one.
	b.Priced = false
	if ByTarget([]Finding{a, b})[0].Priced {
		t.Error("partly priced merge is priced")
	}
}
