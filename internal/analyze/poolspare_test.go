package analyze

import (
	"strings"
	"testing"
)

// poolWorld is a pool of three nodes of four GPUs, with a one-GPU pod on each node.
func poolWorld(t *testing.T) *world {
	w := newWorld(t)
	for _, n := range []string{"n1", "n2", "n3"} {
		w.node(n, "NVIDIA-L4", 4)
		w.pool(n, "label_cloud_google_com_gke_nodepool", "l4-pool", "label_cloud_google_com_gke_spot", "true")
	}
	w.pod("ml", "a-0", "n1", "a", 1, always)
	w.pod("ml", "b-0", "n2", "b", 1, always)
	w.pod("ml", "c-0", "n3", "c", 1, always)
	return w
}

func TestPoolCouldRunOnFewerNodes(t *testing.T) {
	w := poolWorld(t)
	r := w.run()
	fd := find(r, "GPU014", "pool/l4-pool")
	if fd == nil {
		t.Fatalf("no GPU014: %+v", r.Findings)
	}
	// 88 GPU-hours of spare nodes would rank high as waste; as advice it stops at medium.
	if fd.Severity != Medium || fd.WasteGPUHours != 0 || fd.Slug != "pool-spare-nodes" {
		t.Errorf("finding = %+v", fd)
	}
	ev := strings.Join(fd.Evidence, "\n")
	for _, want := range []string{
		"3 nodes of 4 GPUs each",
		"its pods requested 3 GPUs, which fit on 1 node",
		"2 nodes were spare at every step",
		// Two nodes of four GPUs for the window's eleven hours.
		"22.0 node-hours, 88.0 GPU-hours",
		"the pool's nodes are spot capacity",
		"already counted, node by node, under GPU004",
	} {
		if !strings.Contains(ev, want) {
			t.Errorf("evidence lacks %q:\n%s", want, ev)
		}
	}
	if !strings.Contains(fd.Recommendation, "by 2 nodes") {
		t.Errorf("recommendation = %q", fd.Recommendation)
	}
	// Each node's own finding names the pool it is in.
	for _, node := range []string{"node/n1", "node/n2", "node/n3"} {
		g := find(r, "GPU004", node)
		if g == nil || !strings.Contains(strings.Join(g.Evidence, "\n"), "the node is in node pool l4-pool (spot capacity)") {
			t.Errorf("%s does not name its pool: %+v", node, g)
		}
	}
	// The waste is GPU004's alone: three unrequested GPUs on each of three nodes.
	if !near(r.Summary.WasteGPUHours, 99) {
		t.Errorf("waste = %v", r.Summary.WasteGPUHours)
	}
}

// With GPU004 turned off, the evidence said that it had counted these GPU-hours, in a report with no waste at all.
func TestPoolSpareWithStrandedTurnedOff(t *testing.T) {
	r := poolWorld(t).runOpts(Options{SkipRules: map[string]bool{"GPU004": true}})
	fd := find(r, "GPU014", "pool/l4-pool")
	if fd == nil || r.Summary.WasteGPUHours != 0 {
		t.Fatalf("waste %v, findings %+v", r.Summary.WasteGPUHours, r.Findings)
	}
	ev := strings.Join(fd.Evidence, "\n")
	if strings.Contains(ev, "already counted") || !strings.Contains(ev, "GPU004, which counts these GPU-hours node by node, is turned off") {
		t.Errorf("evidence:\n%s", ev)
	}
}

func TestPoolThatNeedsItsNodes(t *testing.T) {
	// Pods of three GPUs on nodes of four: a GPU is free on every node, and no node is spare.
	w := newWorld(t)
	for _, n := range []string{"n1", "n2", "n3"} {
		w.node(n, "NVIDIA-L4", 4)
		w.pool(n, "label_eks_amazonaws_com_nodegroup", "l4-ng")
		w.pod("ml", "big-"+n, n, "big", 3, always)
	}
	r := w.run()
	if fd := find(r, "GPU014", "pool/l4-ng"); fd != nil {
		t.Errorf("a pool that needs every node: %+v", fd)
	}
	g := find(r, "GPU004", "node/n1")
	if g == nil {
		t.Fatal("the free GPU on each node is still GPU004's")
	}
	// A pool whose labels do not say how it is bought is named without it.
	if ev := strings.Join(g.Evidence, "\n"); !strings.Contains(ev, "the node is in node pool l4-ng") || strings.Contains(ev, "capacity)") {
		t.Errorf("evidence = %s", ev)
	}

	// A pool that was full for one step had no node spare all window, whatever the rest of it looked like.
	w = poolWorld(t)
	w.pod("ml", "burst-0", "n1", "burst", 3, func(i int) bool { return i == 5 })
	w.pod("ml", "burst-1", "n2", "burst", 3, func(i int) bool { return i == 5 })
	w.pod("ml", "burst-2", "n3", "burst", 3, func(i int) bool { return i == 5 })
	if fd := find(w.run(), "GPU014", "pool/l4-pool"); fd != nil {
		t.Errorf("a pool full at its peak: %+v", fd)
	}
}

func TestPoolRuleLeavesAloneWhatItCannotJudge(t *testing.T) {
	// One node is not a pool to shrink.
	w := newWorld(t)
	w.node("n1", "NVIDIA-L4", 4)
	w.pool("n1", "label_cloud_google_com_gke_nodepool", "solo")
	if fd := find(w.run(), "GPU014", "pool/solo"); fd != nil {
		t.Errorf("a pool of one node: %+v", fd)
	}
	// Nodes with no pool label are not one pool.
	w = newWorld(t)
	w.node("n1", "NVIDIA-L4", 4)
	w.node("n2", "NVIDIA-L4", 4)
	for _, fd := range w.run().Findings {
		if fd.Rule == "GPU014" {
			t.Errorf("unlabelled nodes judged as a pool: %+v", fd)
		}
	}
	// Nodes of two sizes in one pool.
	w = poolWorld(t)
	w.node("n4", "NVIDIA-L4", 8)
	w.pool("n4", "label_cloud_google_com_gke_nodepool", "l4-pool")
	if fd := find(w.run(), "GPU014", "pool/l4-pool"); fd != nil {
		t.Errorf("a pool of mixed node sizes: %+v", fd)
	}
	// The rule can be skipped and accepted like any other.
	if fd := find(poolWorld(t).runOpts(Options{SkipRules: map[string]bool{"GPU014": true}}), "GPU014", "pool/l4-pool"); fd != nil {
		t.Errorf("skipped rule reported: %+v", fd)
	}
}

// find returns the report's finding of the rule on the target, or nil.
func find(r *Report, rule, target string) *Finding {
	for i, f := range r.Findings {
		if f.Rule == rule && f.Target == target {
			return &r.Findings[i]
		}
	}
	return nil
}
