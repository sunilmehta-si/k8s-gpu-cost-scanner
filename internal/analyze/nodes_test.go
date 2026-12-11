package analyze

import "testing"

func TestNodes(t *testing.T) {
	w := newWorld(t)
	// n1: 4 GPUs, 3 requested: a busy pair and an idle notebook. n2: 8 GPUs, 2 requested.
	w.node("n1", "NVIDIA-H100-80GB-HBM3", 4)
	w.node("n2", "", 8)
	w.pod("ml", "trainer-0", "n1", "", 2, always)
	w.gpu("ml", "trainer-0", "0", constant(0.8))
	w.gpu("ml", "trainer-0", "1", constant(0.8))
	w.pod("research", "notebook-0", "n1", "", 1, always)
	w.gpu("research", "notebook-0", "2", constant(0))
	w.pod("ml", "server-0", "n2", "server", 2, always)

	r := w.run()
	if len(r.Nodes) != 2 {
		t.Fatalf("nodes = %+v", r.Nodes)
	}
	// The node with the most unrequested GPU-hours comes first.
	n2, n1 := r.Nodes[0], r.Nodes[1]
	if n2.Node != "n2" || n2.GPUs != 8 || n2.Pods != 1 || !near(n2.OfferedGPUHours, 88) || !near(n2.RequestedGPUHours, 22) ||
		n2.Measured || !near(n2.Cost, 176) || !n2.Priced || !near(n2.WasteGPUHours, 66) {
		t.Errorf("n2 = %+v", n2)
	}
	// Two GPUs at 80% and one at 0: 53.3% across the three. Waste: the notebook's 11 and the unrequested GPU's 11.
	if n1.Node != "n1" || n1.GPU != "h100-80gb" || n1.GPUs != 4 || n1.Pods != 2 || !near(n1.RequestedGPUHours, 33) ||
		!n1.Measured || !near(n1.Activity, 1.6/3) || !near(n1.WasteGPUHours, 22) {
		t.Errorf("n1 = %+v", n1)
	}
	// A scan of one namespace still shows each node with every pod on it.
	only := w.runIn("research")
	for _, n := range only.Nodes {
		if n.Node == "n1" && (n.Pods != 2 || !near(n.RequestedGPUHours, 33)) {
			t.Errorf("n1 in a scan of research = %+v", n)
		}
	}
}
