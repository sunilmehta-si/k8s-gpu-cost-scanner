package analyze

import "testing"

func TestWasteByRule(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 4)
	// Two idle notebooks, a busy trainer, and one GPU nobody requested.
	w.pod("research", "notebook-0", "n1", "", 1, always)
	w.activity("research", "notebook-0", "GPU-1", constant(0))
	w.pod("research", "notebook-1", "n1", "", 1, always)
	w.activity("research", "notebook-1", "GPU-2", constant(0))
	w.pod("ml", "trainer-0", "n1", "", 1, always)
	w.activity("ml", "trainer-0", "GPU-3", constant(0.9))
	r := w.run()

	if len(r.WasteByRule) != 2 {
		t.Fatalf("by rule = %+v", r.WasteByRule)
	}
	idle, stranded := r.WasteByRule[0], r.WasteByRule[1]
	if idle.Rule != "GPU001" || idle.Slug != "idle-gpu" || idle.Title == "" || idle.Findings != 2 || !near(idle.WasteGPUHours, 22) || !near(idle.WasteCost, 44) || !idle.Priced {
		t.Errorf("idle = %+v", idle)
	}
	if stranded.Rule != "GPU004" || stranded.Findings != 1 || !near(stranded.WasteGPUHours, 11) {
		t.Errorf("stranded = %+v", stranded)
	}
	// The rules add up to the total.
	if !near(idle.WasteGPUHours+stranded.WasteGPUHours, r.Summary.WasteGPUHours) || !near(idle.WasteCost+stranded.WasteCost, r.Summary.WasteCost) {
		t.Errorf("by rule %v + %v, total %v", idle.WasteGPUHours, stranded.WasteGPUHours, r.Summary.WasteGPUHours)
	}
}

func TestWasteByRuleLeavesOutAdviceAndMarksUnpriced(t *testing.T) {
	got := wasteByRule([]Finding{
		{Rule: "GPU001", WasteGPUHours: 5, WasteCost: 10, Priced: true},
		{Rule: "GPU001", WasteGPUHours: 7},
		{Rule: "GPU007"},
		{Rule: "GPU006", IdleGPUHours: 20},
		{Rule: "GPU004", WasteGPUHours: 12, WasteCost: 24, Priced: true},
	})
	if len(got) != 2 || got[0].Rule != "GPU001" || got[0].Priced || got[0].WasteCost != 10 || got[0].Findings != 2 || got[1].Rule != "GPU004" || !got[1].Priced {
		t.Errorf("by rule = %+v", got)
	}
	if got := wasteByRule(nil); got == nil || len(got) != 0 {
		t.Errorf("no findings = %#v, want an empty list", got)
	}
}
