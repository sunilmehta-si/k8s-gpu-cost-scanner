package analyze

import (
	"fmt"
	"sort"
	"time"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/fleet"
)

// poolSpare flags node pools whose pods would have fitted on fewer of the pool's nodes at every step of the
// window. GPU004 already counts each node's unrequested GPU-hours as waste; this says how many whole nodes of the
// pool those hours add up to, which is what an owner can act on: a node goes away, half a node does not. It is
// advice and adds no waste.
func (a *analysis) poolSpare() {
	byPool := map[string][]*fleet.Node{}
	for _, n := range a.f.SortedNodes() {
		if n.Pool != "" {
			byPool[n.Pool] = append(byPool[n.Pool], n)
		}
	}
	names := make([]string, 0, len(byPool))
	for name := range byPool {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		nodes := byPool[name]
		p, ok := a.f.Pack(nodes)
		if !ok || p.Nodes < 2 || p.Spare < 1 {
			continue
		}
		spareGPUHours := p.SpareNodeHours * p.GPUsPerNode
		if under(spareGPUHours, a.t.MinStrandedHours) {
			continue
		}
		var ev []string
		at := time.UnixMilli(p.At).UTC().Format("Jan 2 15:04 UTC")
		if p.Needed == 0 {
			ev = append(ev, fmt.Sprintf("%d nodes of %g GPUs each, and no pod requested a GPU on any of them at any step", p.Nodes, p.GPUsPerNode))
		} else {
			ev = append(ev, fmt.Sprintf("%d nodes of %g GPUs each; at the fullest step (%s) its pods requested %g GPUs, which fit on %s when each pod is placed whole, the largest first",
				p.Nodes, p.GPUsPerNode, at, p.PeakGPUs, plural(p.Needed, "node", "nodes")))
		}
		line := fmt.Sprintf("%s spare at every step of the window; over the window the nodes its pods did not need add up to %.1f node-hours, %s",
			plural(p.Spare, "node was", "nodes were"), p.SpareNodeHours, hrs(spareGPUHours))
		ev = append(ev, line)
		if capacity := poolCapacity(nodes); capacity != "" {
			ev = append(ev, "the pool's nodes are "+capacity+" capacity")
		}
		if a.opts.SkipRules["GPU004"] {
			ev = append(ev, "this finding adds no waste: GPU004, which counts these GPU-hours node by node, is turned off")
		} else {
			ev = append(ev, "these GPU-hours are already counted, node by node, under GPU004: this finding adds no waste")
		}
		// Ranked by the GPU-hours of the spare nodes, and never high: the waste is GPU004's.
		sev := a.severity(spareGPUHours)
		if sev == High {
			sev = Medium
		}
		a.findings = append(a.findings, Finding{
			Rule: "GPU014", Slug: "pool-spare-nodes", Title: "Node pool could run on fewer nodes",
			Severity: sev, Target: "pool/" + name, Evidence: ev,
			Recommendation: fmt.Sprintf("Lower the pool's size, or its autoscaler's minimum, by %s, and make room first: cordon the "+
				"emptiest node and let its pods move. For the pods to stay packed afterwards the scheduler has to fill nodes "+
				"before it spreads: KAI Scheduler bin-packs GPUs by default; the default scheduler needs MostAllocated scoring "+
				"for nvidia.com/gpu. Keep the spare if it is headroom you want for a node failure or a burst, and accept this finding.",
				plural(p.Spare, "node", "nodes")),
		})
	}
}

// poolCapacity is how the pool's nodes are bought, when they all are the same way and a label said.
func poolCapacity(nodes []*fleet.Node) string {
	capacity := nodes[0].Capacity
	for _, n := range nodes {
		if n.Capacity != capacity {
			return ""
		}
	}
	return capacity
}
