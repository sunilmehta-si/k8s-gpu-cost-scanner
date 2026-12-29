package analyze

import (
	"fmt"
	"math"
	"strconv"
)

// stranded flags nodes whose GPUs were allocatable but requested by no pod. These GPU-hours belong to no pod, so
// they never overlap the pod rules. Every pod on the node counts, whatever namespaces the scan is limited to.
func (a *analysis) stranded() {
	requested := map[string]float64{}
	// In a fixed order: a sum of floats depends on it in its last digits, and a report must not vary by run.
	for _, p := range a.f.SortedPods() {
		eq, _ := a.f.GPUEquivalents(p)
		for node, share := range p.NodeShares() {
			requested[node] += eq * share
		}
	}
	// What the exporter saw on each node's GPUs while no pod held them: the steps measured, and their activity.
	type seen struct{ steps, activity float64 }
	loose := map[string]*seen{}
	for _, g := range a.f.GPUs {
		for _, v := range g.Loose {
			if loose[g.Node] == nil {
				loose[g.Node] = &seen{}
			}
			loose[g.Node].steps++
			loose[g.Node].activity += v
		}
	}
	stepHours := a.f.Window.StepHours()
	window := a.f.Window.Hours()
	for _, n := range a.f.SortedNodes() {
		offered := a.f.OfferedGPUHours(n)
		// GPUs that ran work without a request were not idle: GPU012 reports them, and they are no waste here.
		used := a.offBooksHours[n.Name]
		left := offered - requested[n.Name] - used
		if offered <= 0 || under(left, a.t.MinStrandedHours) {
			continue
		}
		// A node whose ResourceSlices could not be checked against its GPUs may list several devices for one
		// GPU: what is left of that count is not known to be GPUs, and is no finding.
		if n.SlicesUnchecked {
			continue
		}
		ev := []string{
			fmt.Sprintf("offered %s (%s at most); pods requested %s, %s on average",
				hrs(offered), offeredText(a.f.OfferedGPUs(n)), hrs(requested[n.Name]), gpusAvg(requested[n.Name], window)),
			fmt.Sprintf("%s of the node's GPU time (%s) no pod requested", pct((left+used)/offered), hrs(left+used)),
		}
		if used > 0 {
			ev = append(ev, fmt.Sprintf("%s of it ran work all the same (see GPU012) and is not counted here: %s sat idle", hrs(used), hrs(left)))
		} else if l := loose[n.Name]; l != nil {
			ev = append(ev, fmt.Sprintf("the DCGM exporter measured the node's GPUs for %s of that: they averaged %s activity",
				hrs(math.Min(l.steps*stepHours, left)), pct(l.activity/l.steps)))
		}
		if n.Pool != "" {
			// The pool is what an owner resizes: name it, and how its nodes are bought.
			line := "the node is in node pool " + n.Pool
			if n.Capacity != "" {
				line += " (" + n.Capacity + " capacity)"
			}
			ev = append(ev, line)
		}
		fd := Finding{
			Rule: "GPU004", Slug: "stranded-gpus", Title: "GPUs no pod requested",
			Target: "node/" + n.Name, Node: n.Name, Evidence: ev, WasteGPUHours: left,
			Recommendation: "Let the cluster autoscaler remove the node or shrink its node pool when GPUs sit unrequested, " +
				"or pack GPU pods onto fewer nodes: KAI Scheduler bin-packs GPUs by default; Volcano needs its binpack " +
				"plugin weighted for nvidia.com/gpu; the default scheduler needs MostAllocated scoring for it. If pods " +
				"are pending at the same time, the free GPUs are split across nodes in pieces too small for them.",
		}
		fd.WasteCost, fd.Priced = a.cost(n.Name, left)
		fd.Severity = a.severity(left)
		a.findings = append(a.findings, fd)
	}
}

// offeredText writes the most GPUs a node offered at once, in the unit of the GPU-hours beside it: MIG slices and
// the slots of a time-sliced GPU as their share of a GPU, to one decimal when they come to no whole number.
func offeredText(gpus float64) string {
	switch text := strconv.FormatFloat(math.Round(gpus*10)/10, 'f', -1, 64); text {
	case "1":
		return "1 GPU"
	default:
		return text + " GPUs"
	}
}

func gpusAvg(hours, window float64) string {
	if window <= 0 {
		return "0 GPUs"
	}
	return fmt.Sprintf("%.1f GPUs", hours/window)
}
