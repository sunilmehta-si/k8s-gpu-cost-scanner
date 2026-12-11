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

func TestGPUModels(t *testing.T) {
	w := newWorld(t)
	// Two H100 nodes, one full and busy, one half requested and idle; one node of a product nothing names.
	w.node("h1", "NVIDIA-H100-80GB-HBM3", 2)
	w.node("h2", "NVIDIA-H100-80GB-HBM3", 2)
	w.node("x1", "", 4)
	w.pod("ml", "trainer-0", "h1", "", 2, always)
	w.gpu("ml", "trainer-0", "0", constant(0.8))
	w.gpu("ml", "trainer-0", "1", constant(0.8))
	w.pod("research", "notebook-0", "h2", "", 1, always)
	w.gpu("research", "notebook-0", "0", constant(0))
	w.pod("ml", "server-0", "x1", "server", 1, always)

	r := w.run()
	if len(r.GPUModels) != 2 {
		t.Fatalf("gpu models = %+v", r.GPUModels)
	}
	// Both products offered 44 GPU-hours: the tie goes by name.
	h, x := r.GPUModels[0], r.GPUModels[1]
	// Three GPUs measured: two at 80% and one at 0. Waste: the notebook's 11 and h2's unrequested 11.
	if h.GPU != "h100-80gb" || h.Nodes != 2 || h.GPUs != 4 || !near(h.OfferedGPUHours, 44) || !near(h.RequestedGPUHours, 33) ||
		!h.Measured || !near(h.Activity, 1.6/3) || !near(h.WasteGPUHours, 22) || !h.Priced {
		t.Errorf("h100 = %+v", h)
	}
	if x.GPU != "unknown" || x.Nodes != 1 || x.GPUs != 4 || !near(x.RequestedGPUHours, 11) || x.Measured || !near(x.WasteGPUHours, 33) {
		t.Errorf("unknown = %+v", x)
	}
	// The products' figures are the nodes' added up.
	var offered, waste float64
	for _, n := range r.Nodes {
		offered, waste = offered+n.OfferedGPUHours, waste+n.WasteGPUHours
	}
	if !near(h.OfferedGPUHours+x.OfferedGPUHours, offered) || !near(h.WasteGPUHours+x.WasteGPUHours, waste) {
		t.Errorf("products do not add up to the nodes")
	}
}

// The methodology's account of the tables: the nodes' waste adds up to the total, and the namespaces' to the total
// less the GPUs no pod requested, which belong to no namespace.
func TestTablesAgreeWithTheTotal(t *testing.T) {
	for _, name := range []string{"demo", "servers", "faults"} {
		r := scenarioReport(t, name)
		var nodes, namespaces, workloads, models, stranded, byRule float64
		for _, n := range r.Nodes {
			nodes += n.WasteGPUHours
		}
		for _, n := range r.Namespaces {
			namespaces += n.WasteGPUHours
		}
		for _, w := range r.Workloads {
			workloads += w.WasteGPUHours
		}
		for _, m := range r.GPUModels {
			models += m.WasteGPUHours
		}
		for _, rw := range r.WasteByRule {
			byRule += rw.WasteGPUHours
		}
		for _, f := range r.Findings {
			if f.Rule == "GPU004" {
				stranded += f.WasteGPUHours
			}
		}
		total := r.Summary.WasteGPUHours
		if !near(nodes, total) || !near(models, total) || !near(byRule, total) || !near(namespaces, total-stranded) || !near(workloads, total-stranded) {
			t.Errorf("%s: total %.2f (%.2f of it GPU004), nodes %.2f, GPU models %.2f, rules %.2f, namespaces %.2f, workloads %.2f",
				name, total, stranded, nodes, models, byRule, namespaces, workloads)
		}
	}
}
