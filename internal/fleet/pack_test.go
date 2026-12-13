package fleet

import (
	"testing"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
)

func TestFirstFit(t *testing.T) {
	for _, c := range []struct {
		sizes    []float64
		capacity float64
		bins     int
		total    float64
	}{
		{nil, 4, 0, 0},
		{[]float64{1}, 4, 1, 1},
		// Nine GPUs in pods of three need three nodes of four, not two and a quarter.
		{[]float64{3, 3, 3}, 4, 3, 9},
		// Largest first: 4, then 3+1, then 2+2.
		{[]float64{2, 1, 4, 2, 3}, 4, 3, 12},
		{[]float64{1, 1, 1, 1, 1, 1, 1, 1}, 8, 1, 8},
		{[]float64{8, 8, 1}, 8, 3, 17},
	} {
		if bins, total := firstFit(c.sizes, c.capacity); bins != c.bins || total != c.total {
			t.Errorf("firstFit(%v, %v) = %d bins, %v GPUs; want %d, %v", c.sizes, c.capacity, bins, total, c.bins, c.total)
		}
	}
}

// packWorld is three nodes of four GPUs over five steps, with the pods given: each a node, and its GPUs at each
// step (0 for a step it does not run in).
func packWorld(t *testing.T, pods map[string][]float64, onNode map[string]string) *Fleet {
	t.Helper()
	s, ts := newSnap(t)
	for _, n := range []string{"n1", "n2", "n3"} {
		s.Range["node_gpu_allocatable"] = append(s.Range["node_gpu_allocatable"], prom.Series{
			Labels: prom.Labels{"node": n, "resource": "nvidia_com_gpu"}, Points: points(ts, 4, 4, 4, 4, 4),
		})
	}
	for name, gpus := range pods {
		vs := make([]float64, len(gpus))
		for i, g := range gpus {
			vs[i] = g
			if g == 0 {
				vs[i] = nan
			}
		}
		s.Range["pod_gpu_requests"] = append(s.Range["pod_gpu_requests"], prom.Series{
			Labels: prom.Labels{"namespace": "ml", "pod": name, "node": onNode[name], "resource": "nvidia_com_gpu"}, Points: points(ts, vs...),
		})
	}
	return Build(s)
}

func TestPack(t *testing.T) {
	// One GPU on each of the three nodes all along, and a two-GPU pod on n2 for the third and fourth steps: four
	// GPUs at the most, which one node of four holds.
	f := packWorld(t, map[string][]float64{
		"a": {1, 1, 1, 1, 1}, "b": {1, 1, 1, 1, 1}, "c": {1, 1, 1, 1, 1}, "d": {0, 0, 2, 2, 0},
	}, map[string]string{"a": "n1", "b": "n2", "c": "n3", "d": "n2"})
	nodes := f.SortedNodes()
	p, ok := f.Pack(nodes)
	if !ok {
		t.Fatal("three nodes of whole GPUs are not packable")
	}
	if p.Nodes != 3 || p.GPUsPerNode != 4 || p.Needed != 2 || p.PeakGPUs != 5 || p.Spare != 1 || p.Steps != 5 {
		t.Errorf("packing = %+v", p)
	}
	// Two spare nodes for three steps and one for two, at a quarter of an hour a step.
	if want := (3*2 + 2*1) * 0.25; p.SpareNodeHours != want {
		t.Errorf("spare node-hours = %v, want %v", p.SpareNodeHours, want)
	}
	if p.At != f.Window.Start.Add(30*60e9).UnixMilli() {
		t.Errorf("the fullest step is at %d", p.At)
	}

	// Pods of three GPUs do not pack: each needs a node of its own, and none is spare.
	f = packWorld(t, map[string][]float64{"a": {3, 3, 3, 3, 3}, "b": {3, 3, 3, 3, 3}, "c": {3, 3, 3, 3, 3}},
		map[string]string{"a": "n1", "b": "n2", "c": "n3"})
	if p, ok := f.Pack(f.SortedNodes()); !ok || p.Needed != 3 || p.Spare != 0 || p.SpareNodeHours != 0 || p.PeakGPUs != 9 {
		t.Errorf("pods of three: %+v, %v", p, ok)
	}

	// No pod at all: every node is spare.
	f = packWorld(t, nil, nil)
	if p, ok := f.Pack(f.SortedNodes()); !ok || p.Needed != 0 || p.Spare != 3 || p.SpareNodeHours != 3*5*0.25 {
		t.Errorf("empty pool: %+v, %v", p, ok)
	}
	// A subset of the nodes counts only the pods on it.
	f = packWorld(t, map[string][]float64{"a": {4, 4, 4, 4, 4}, "b": {1, 1, 1, 1, 1}}, map[string]string{"a": "n1", "b": "n2"})
	if p, ok := f.Pack([]*Node{f.Nodes["n2"], f.Nodes["n3"]}); !ok || p.Nodes != 2 || p.Needed != 1 || p.Spare != 1 || p.PeakGPUs != 1 {
		t.Errorf("two of three nodes: %+v, %v", p, ok)
	}
	if _, ok := f.Pack(nil); ok {
		t.Error("no nodes packed")
	}
}

func TestPackRefusesWhatItCannotJudge(t *testing.T) {
	base := func() *Fleet {
		return packWorld(t, map[string][]float64{"a": {1, 1, 1, 1, 1}}, map[string]string{"a": "n1"})
	}
	if _, ok := base().Pack(base().SortedNodes()); !ok {
		t.Fatal("the base case is not packable")
	}
	// Nodes of different sizes.
	f := base()
	f.Nodes["n3"].Offered["nvidia_com_gpu"] = 8
	if _, ok := f.Pack(f.SortedNodes()); ok {
		t.Error("nodes of four and eight GPUs packed as one size")
	}
	// A node that offers MIG slices.
	f = base()
	f.Nodes["n2"].Offered["nvidia_com_mig_1g_10gb"] = 7
	if _, ok := f.Pack(f.SortedNodes()); ok {
		t.Error("a node of MIG slices packed")
	}
	// Time-sliced GPUs.
	f = base()
	f.Nodes["n1"].SlotShare = 0.25
	if _, ok := f.Pack(f.SortedNodes()); ok {
		t.Error("a node of shared slots packed")
	}
	// A pod that holds half a GPU through a shared claim.
	f = base()
	p := f.Pods[PodKey{"ml", "a"}]
	for ts := range p.held {
		p.held[ts], p.whole[ts] = 0.5, 0.5
	}
	if _, ok := f.Pack(f.SortedNodes()); ok {
		t.Error("half a GPU packed")
	}
	// A node whose slices could not be checked against its GPUs.
	f = base()
	f.Nodes["n2"].SlicesUnchecked = true
	if _, ok := f.Pack(f.SortedNodes()); ok {
		t.Error("a node of unchecked slices packed")
	}
}
