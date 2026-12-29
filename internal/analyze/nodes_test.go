package analyze

import (
	"strings"
	"testing"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
)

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
	for _, name := range []string{"demo", "servers", "faults", "dra", "pools"} {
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

// pool labels a node of the world as kube-state-metrics would: with its pool and how it is bought.
func (w *world) pool(node string, labels ...string) {
	l := prom.Labels{"node": node}
	for i := 0; i+1 < len(labels); i += 2 {
		l[labels[i]] = labels[i+1]
	}
	for i, smp := range w.s.Instant["node_labels"] {
		if smp.Labels["node"] == node {
			for k, v := range l {
				w.s.Instant["node_labels"][i].Labels[k] = v
			}
			return
		}
	}
	w.s.Instant["node_labels"] = append(w.s.Instant["node_labels"], prom.Sample{Labels: l, Value: 1})
}

func TestPools(t *testing.T) {
	w := newWorld(t)
	// A spot pool of two H100 nodes, one full and busy and one half requested and idle; an on-demand pool of one
	// node; and a node no label names a pool for.
	w.node("h1", "NVIDIA-H100-80GB-HBM3", 2)
	w.node("h2", "NVIDIA-H100-80GB-HBM3", 2)
	w.node("l1", "NVIDIA-L4", 4)
	w.node("x1", "", 1)
	w.pool("h1", "label_karpenter_sh_nodepool", "train-spot", "label_karpenter_sh_capacity_type", "spot")
	w.pool("h2", "label_karpenter_sh_nodepool", "train-spot", "label_karpenter_sh_capacity_type", "spot")
	w.pool("l1", "label_eks_amazonaws_com_nodegroup", "serve", "label_eks_amazonaws_com_capacity_type", "ON_DEMAND")
	w.pod("ml", "trainer-0", "h1", "", 2, always)
	w.gpu("ml", "trainer-0", "0", constant(0.8))
	w.gpu("ml", "trainer-0", "1", constant(0.8))
	w.pod("research", "notebook-0", "h2", "", 1, always)
	w.gpu("research", "notebook-0", "0", constant(0))
	w.pod("ml", "server-0", "l1", "server", 4, always)
	w.pod("ml", "solo-0", "x1", "", 1, always)

	r := w.run()
	if len(r.Pools) != 3 {
		t.Fatalf("pools = %+v", r.Pools)
	}
	// The pool with the most unrequested GPU-hours first: train-spot has 11, the others none, and tie by name.
	spot, none, serve := r.Pools[0], r.Pools[1], r.Pools[2]
	if spot.Pool != "train-spot" || spot.Capacity != "spot" || spot.GPU != "h100-80gb" || spot.Nodes != 2 || spot.GPUs != 4 ||
		!near(spot.OfferedGPUHours, 44) || !near(spot.RequestedGPUHours, 33) || !spot.Measured || !near(spot.Activity, 1.6/3) || !near(spot.WasteGPUHours, 22) {
		t.Errorf("train-spot = %+v", spot)
	}
	if serve.Pool != "serve" || serve.Capacity != "on-demand" || serve.GPU != "l4" || serve.Nodes != 1 || !near(serve.RequestedGPUHours, 44) || serve.Measured {
		t.Errorf("serve = %+v", serve)
	}
	if none.Pool != "" || none.Capacity != "" || none.Nodes != 1 || none.GPU != "unknown" {
		t.Errorf("the nodes of no pool = %+v", none)
	}
	for _, n := range r.Nodes {
		if want := map[string]string{"h1": "train-spot", "h2": "train-spot", "l1": "serve", "x1": ""}[n.Node]; n.Pool != want {
			t.Errorf("node %s in pool %q", n.Node, n.Pool)
		}
	}
	// The pools' figures are the nodes' added up.
	var offered, waste, poolOffered, poolWaste float64
	for _, n := range r.Nodes {
		offered, waste = offered+n.OfferedGPUHours, waste+n.WasteGPUHours
	}
	for _, p := range r.Pools {
		poolOffered, poolWaste = poolOffered+p.OfferedGPUHours, poolWaste+p.WasteGPUHours
	}
	if !near(poolOffered, offered) || !near(poolWaste, waste) {
		t.Errorf("pools offer %v and waste %v; nodes %v and %v", poolOffered, poolWaste, offered, waste)
	}

	// A pool whose nodes are bought two ways, or hold two products, says mixed.
	w.pool("l1", "label_karpenter_sh_nodepool", "train-spot", "label_karpenter_sh_capacity_type", "on-demand")
	r = w.run()
	if p := r.Pools[0]; p.Pool != "train-spot" || p.Capacity != "mixed" || p.GPU != "mixed" || p.Nodes != 3 {
		t.Errorf("mixed pool = %+v", p)
	}
}

// A fleet whose node labels name no pool has no pools table, in the report or in its JSON.
func TestNoPoolsWithoutLabels(t *testing.T) {
	w := newWorld(t)
	w.node("h1", "NVIDIA-H100-80GB-HBM3", 2)
	w.pod("ml", "trainer-0", "h1", "", 2, always)
	if r := w.run(); r.Pools != nil {
		t.Errorf("pools = %+v", r.Pools)
	}
	// The recorded fleets without pool labels.
	for _, name := range []string{"demo", "servers", "faults", "dra"} {
		if r := scenarioReport(t, name); len(r.Pools) != 0 {
			t.Errorf("%s: pools = %+v", name, r.Pools)
		}
	}
}

// A StatefulSet's pod that ran on n1 for six hours and, replaced, on n2 for five: each node had one GPU in use then
// and free for the rest. All eleven hours on n2 made n1 a node nobody used for six hours it was in use, and n2 one
// with nothing free.
func TestPodThatMovedCountsOnEachNode(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 1)
	w.node("n2", "", 1)
	w.pod("ml", "llama-0", "n1", "", 1, func(i int) bool { return i < 6 })
	w.pod("ml", "llama-0", "n2", "", 1, func(i int) bool { return i >= 6 })
	w.activity("ml", "llama-0", "GPU-1", constant(0.8))
	// Waiting all along for a GPU: n2 has one free until the pod moves there, and n1 one from then on.
	w.unschedulable("ml", "train-0", "", 1, always)
	r := w.run()
	want := map[string]float64{"node/n1": 5, "node/n2": 6}
	got := findings(r, "GPU004")
	if len(got) != 2 {
		t.Fatalf("stranded = %+v", got)
	}
	for _, f := range got {
		if !near(f.WasteGPUHours, want[f.Target]) {
			t.Errorf("%s: %v GPU-hours no pod requested, want %v", f.Target, f.WasteGPUHours, want[f.Target])
		}
	}
	for _, n := range r.Nodes {
		if !near(n.RequestedGPUHours+want["node/"+n.Node], 11) || n.Pods != 1 || !near(n.MeasuredGPUHours, n.RequestedGPUHours) {
			t.Errorf("%s = %+v", n.Node, n)
		}
	}
	un := findings(r, "GPU009")
	if len(un) != 1 || !strings.Contains(strings.Join(un[0].Evidence, "\n"), "(n2, up to 1)") {
		t.Errorf("unschedulable = %+v", un)
	}
}
