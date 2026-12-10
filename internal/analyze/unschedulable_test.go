package analyze

import (
	"strings"
	"testing"
)

func steps(lo, hi int) func(int) bool { return func(i int) bool { return i >= lo && i <= hi } }

// Two nodes with two GPUs free each, and a pod that wants four: enough in all, never on one node.
func TestUnschedulableBecauseFreeGPUsAreInPieces(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 8)
	w.node("n2", "", 8)
	w.pod("ml", "a-0", "n1", "a", 6, always)
	w.pod("ml", "b-0", "n2", "b", 6, always)
	w.activity("ml", "a-0", "GPU-1", constant(0.8))
	w.activity("ml", "b-0", "GPU-2", constant(0.8))
	w.unschedulable("ml", "train-big-0", "train-big", 4, steps(2, 7))
	r := w.run()
	got := findings(r, "GPU009")
	if len(got) != 1 || got[0].Target != "ml/Job/train-big" || got[0].WasteGPUHours != 0 || got[0].Severity != Medium {
		t.Fatalf("unschedulable = %+v", got)
	}
	ev := strings.Join(got[0].Evidence, "\n")
	for _, want := range []string{
		"1 pod asking for 4 GPUs could be scheduled on no node for 6.0 pod-hours",
		"for 6.0 of those hours the fleet had enough GPUs free in all (up to 4) and no node had enough (at most 2 on one): the free GPUs were in pieces",
	} {
		if !strings.Contains(ev, want) {
			t.Errorf("evidence lacks %q:\n%s", want, ev)
		}
	}
	if !strings.Contains(got[0].Recommendation, "Pack GPU pods onto fewer nodes") {
		t.Errorf("recommendation = %q", got[0].Recommendation)
	}
	// The free GPU-hours are GPU004's; this finding adds nothing to the waste.
	if stranded := findings(r, "GPU004"); len(stranded) != 2 || !near(r.Summary.WasteGPUHours, 44) {
		t.Errorf("waste = %v, stranded = %+v", r.Summary.WasteGPUHours, stranded)
	}
}

// A node had the GPUs all along: the count is not what kept the pods off it.
func TestUnschedulableThoughANodeHadRoom(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 4)
	w.node("n2", "", 8)
	w.pod("ml", "a-0", "n1", "a", 4, always)
	w.activity("ml", "a-0", "GPU-1", constant(0.8))
	w.unschedulable("ml", "eval-0", "eval", 1, steps(0, 4))
	w.unschedulable("ml", "eval-1", "eval", 2, steps(0, 4))
	got := findings(w.run(), "GPU009")
	if len(got) != 1 || len(got[0].Pods) != 2 {
		t.Fatalf("unschedulable = %+v", got)
	}
	ev := strings.Join(got[0].Evidence, "\n")
	for _, want := range []string{
		"2 pods asking for 1 to 2 GPUs each could be scheduled on no node for 10.0 pod-hours",
		"for 10.0 of those hours a node had enough GPUs free (n2, up to 8): the GPU count did not keep the pod off it",
	} {
		if !strings.Contains(ev, want) {
			t.Errorf("evidence lacks %q:\n%s", want, ev)
		}
	}
	if !strings.Contains(got[0].Recommendation, "a taint it does not tolerate") {
		t.Errorf("recommendation = %q", got[0].Recommendation)
	}
}

// Three GPUs free and a pod that wants four: the fleet is one short while three sit unrequested.
func TestUnschedulableWithTooFewFree(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 8)
	w.pod("ml", "a-0", "n1", "a", 5, always)
	w.activity("ml", "a-0", "GPU-1", constant(0.8))
	w.unschedulable("ml", "sweep-0", "sweep", 4, steps(0, 5))
	got := findings(w.run(), "GPU009")
	if len(got) != 1 || got[0].Severity != Info {
		t.Fatalf("unschedulable = %+v", got)
	}
	if ev := strings.Join(got[0].Evidence, "\n"); !strings.Contains(ev, "for 6.0 of those hours 3 GPUs were free in the fleet, fewer than the pod asks for") {
		t.Errorf("evidence:\n%s", ev)
	}
	if !strings.Contains(got[0].Recommendation, "before adding nodes") {
		t.Errorf("recommendation = %q", got[0].Recommendation)
	}
}

// A full fleet makes pods wait for a plain reason; that is not this finding.
func TestUnschedulableOnAFullFleetIsNotReported(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 4)
	w.pod("ml", "a-0", "n1", "a", 4, always)
	w.activity("ml", "a-0", "GPU-1", constant(0.8))
	w.unschedulable("ml", "late-0", "late", 1, always)
	// Waiting for less than --min-hours with a GPU free is not reported either.
	w.node("n2", "", 1)
	w.pod("ml", "b-0", "n2", "b", 1, steps(1, 10))
	w.activity("ml", "b-0", "GPU-2", constant(0.8))
	r := w.runWith(func(th *Thresholds) { th.MinHours = 2 })
	if got := findings(r, "GPU009"); len(got) != 0 {
		t.Fatalf("unschedulable = %+v", got)
	}
}

func TestUnschedulableRespectsTheNamespaceFilter(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 4)
	w.unschedulable("ml", "x-0", "x", 1, always)
	w.unschedulable("research", "y-0", "y", 1, always)
	r := w.runIn("research")
	if got := findings(r, "GPU009"); len(got) != 1 || got[0].Namespace != "research" {
		t.Fatalf("unschedulable = %+v", got)
	}
}
