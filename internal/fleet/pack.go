package fleet

import (
	"math"
	"sort"
)

// Packing is what fitting a group of nodes' pods onto as few of the nodes as possible gives, step by step.
type Packing struct {
	// Nodes is how many of the nodes offered GPUs at some step, and GPUsPerNode what each offers.
	Nodes       int
	GPUsPerNode float64
	// Needed is the most nodes the pods needed at any step, packed largest pod first, and At the first step it
	// was reached, in Unix milliseconds; PeakGPUs is the GPUs the pods requested at that step.
	Needed   int
	At       int64
	PeakGPUs float64
	// Spare is the fewest nodes left over at any step: the nodes that offered GPUs then, less the nodes needed
	// then. A pool that could have run without Spare of its nodes for the whole window.
	Spare int
	// SpareNodeHours adds up the nodes left over at each step, over the window.
	SpareNodeHours float64
	// Steps is how many steps the nodes offered GPUs in.
	Steps int
}

// Pack fits the pods on the given nodes onto as few of them as it can at every step of the window: each pod as a
// whole, the largest first, each onto the first node with room. It answers "how many of these nodes did the pods
// need", which the sum of their requests cannot: nine GPUs in pods of three fit on three nodes of four GPUs, not
// on two and a quarter.
//
// The second result is false when the answer would be a guess: the nodes differ in size, offer MIG slices or
// shared slots, or a pod on them holds a slice or part of a GPU.
func (f *Fleet) Pack(nodes []*Node) (Packing, bool) {
	var out Packing
	if len(nodes) == 0 {
		return out, false
	}
	in := map[string]bool{}
	for _, n := range nodes {
		in[n.Name] = true
		if f.slotShare(n.Name) != 1 || n.draMIG || n.SlicesUnchecked {
			return out, false
		}
		for res, most := range n.Offered {
			if res != wholeGPU && most > 0 {
				return out, false
			}
		}
		size := n.Offered[wholeGPU]
		if size <= 0 {
			continue
		}
		if out.GPUsPerNode == 0 {
			out.GPUsPerNode = size
		}
		if size != out.GPUsPerNode {
			return out, false
		}
		out.Nodes++
	}
	if out.Nodes == 0 || out.GPUsPerNode != math.Trunc(out.GPUsPerNode) {
		return out, false
	}
	// The pods' sizes at each step.
	sizes := map[int64][]float64{}
	for _, p := range f.SortedPods() {
		for t, held := range p.held {
			if !in[p.NodeAt(t)] {
				continue
			}
			whole := p.whole[t]
			if held != whole || whole != math.Trunc(whole) {
				// A MIG slice, or part of a GPU shared through a claim.
				return out, false
			}
			if whole > out.GPUsPerNode {
				// More than a node offers: the request and the node's count are from different times.
				return out, false
			}
			if whole > 0 {
				sizes[t] = append(sizes[t], whole)
			}
		}
	}
	present := map[int64]int{}
	for _, n := range nodes {
		for t, v := range n.whole {
			if v > 0 {
				present[t]++
			}
		}
	}
	if len(present) == 0 {
		return out, false
	}
	stepHours := f.Window.StepHours()
	out.Spare = math.MaxInt
	for _, t := range sortedKeys(present) {
		needed, gpus := firstFit(sizes[t], out.GPUsPerNode)
		if needed > out.Needed || out.Steps == 0 || (needed == out.Needed && gpus > out.PeakGPUs) {
			out.Needed, out.At, out.PeakGPUs = needed, t, gpus
		}
		spare := present[t] - needed
		if spare < 0 {
			// The pods are spread over more nodes than were offering at this step: nothing is spare.
			spare = 0
		}
		if spare < out.Spare {
			out.Spare = spare
		}
		out.SpareNodeHours += float64(spare) * stepHours
		out.Steps++
	}
	return out, true
}

// firstFit packs the sizes into bins of the given capacity, largest first, each into the first bin with room, and
// returns the bins used and the sizes' sum.
func firstFit(sizes []float64, capacity float64) (int, float64) {
	sorted := append([]float64(nil), sizes...)
	sort.Sort(sort.Reverse(sort.Float64Slice(sorted)))
	var bins []float64
	total := 0.0
	for _, s := range sorted {
		total += s
		placed := false
		for i := range bins {
			if bins[i]+s <= capacity {
				bins[i] += s
				placed = true
				break
			}
		}
		if !placed {
			bins = append(bins, s)
		}
	}
	return len(bins), total
}
