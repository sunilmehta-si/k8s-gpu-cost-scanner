package analyze

import (
	"fmt"
	"maps"
	"sort"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/fleet"
)

// waiting adds up, for one workload, the time its pods were unschedulable and what the fleet had free meanwhile.
type waiting struct {
	workload fleet.Workload
	pods     []string
	askLo    float64
	askHi    float64
	// Pod-hours unschedulable while: a node had enough GPUs free; no node had, but the fleet had in all; some
	// GPUs were free, fewer than asked; none were.
	fit, pieces, short, none float64
	// atStake is the GPU-hours asked for while the fleet had that many free, on one node or in pieces.
	atStake float64
	// roomiest is the node that had enough free for the longest, with the most it had free then.
	room map[string]float64
	most map[string]float64
	// piecesTotal and piecesBlock are the most free in all, and on one node, while the free GPUs were in pieces.
	piecesTotal, piecesBlock float64
	shortLo, shortHi         float64
}

// unschedulable notes workloads whose pods asked for GPUs and could be placed on no node while GPUs sat free. The
// free GPU-hours are already counted, by GPU004; this says what they cost in waiting work, and which of three
// causes kept the pod off them: something other than the GPU count, free GPUs split across nodes in pieces too
// small, or fewer free than the pod asks for.
func (a *analysis) unschedulable() {
	stepHours := a.f.Window.StepHours()
	free := map[int64]map[string]float64{}
	groups := map[string]*waiting{}
	for _, u := range a.f.Unscheduled {
		if !a.inScope(u.Key.Namespace) {
			continue
		}
		key := u.Workload.String()
		g := groups[key]
		if g == nil {
			g = &waiting{workload: u.Workload, askLo: u.GPUs, room: map[string]float64{}, most: map[string]float64{}}
			groups[key] = g
		}
		g.pods = append(g.pods, u.Key.Name)
		if u.GPUs < g.askLo {
			g.askLo = u.GPUs
		}
		if u.GPUs > g.askHi {
			g.askHi = u.GPUs
		}
		for t, ask := range u.Steps {
			f, ok := free[t]
			if !ok {
				f = a.f.FreeGPUs(t)
				// What is left of a count of devices that could not be checked against the node's GPUs is not
				// known to be GPUs, as for GPU004.
				maps.DeleteFunc(f, func(node string, _ float64) bool { return a.f.Nodes[node].SlicesUnchecked })
				free[t] = f
			}
			total, block := 0.0, 0.0
			for _, n := range f {
				total += n
				if n > block {
					block = n
				}
			}
			switch {
			case block >= ask:
				g.fit += stepHours
				g.atStake += ask * stepHours
				for node, n := range f {
					if n >= ask {
						g.room[node] += stepHours
						if n > g.most[node] {
							g.most[node] = n
						}
					}
				}
			case total >= ask:
				g.pieces += stepHours
				g.atStake += ask * stepHours
				if total > g.piecesTotal {
					g.piecesTotal = total
				}
				if block > g.piecesBlock {
					g.piecesBlock = block
				}
			case total > 0:
				g.short += stepHours
				if g.shortLo == 0 || total < g.shortLo {
					g.shortLo = total
				}
				if total > g.shortHi {
					g.shortHi = total
				}
			default:
				g.none += stepHours
			}
		}
	}
	names := make([]string, 0, len(groups))
	for n := range groups {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		g := groups[name]
		// The rule is about waiting while GPUs sat free: with --min-hours 0 too, none free at any step is no finding.
		if free := g.fit + g.pieces + g.short; under(free, a.t.MinHours) || free <= 0 {
			continue
		}
		sort.Strings(g.pods)
		ev := []string{fmt.Sprintf("%s asking for %s could be scheduled on no node for %.1f pod-hours",
			plural(len(g.pods), "pod", "pods"), askText(g), g.fit+g.pieces+g.short+g.none)}
		if g.fit > 0 {
			node := roomiest(g.room)
			ev = append(ev, fmt.Sprintf("for %.1f of those hours a node had enough GPUs free (%s, up to %g): the GPU count did not keep the pod off it",
				g.fit, node, g.most[node]))
		}
		if g.pieces > 0 {
			ev = append(ev, fmt.Sprintf("for %.1f of those hours the fleet had enough GPUs free in all (up to %g) and no node had enough (at most %g on one): the free GPUs were in pieces",
				g.pieces, g.piecesTotal, g.piecesBlock))
		}
		if g.short > 0 {
			ev = append(ev, fmt.Sprintf("for %.1f of those hours %s free in the fleet, fewer than the pod asks for", g.short, rangeText(g.shortLo, g.shortHi)))
		}
		sev := Info
		if s := a.severity(g.atStake); g.atStake > 0 {
			sev = s
			if sev == High {
				sev = Medium
			}
		}
		a.findings = append(a.findings, Finding{
			Rule: "GPU009", Slug: "unschedulable-while-free", Title: "GPU pods unschedulable while GPUs sat free",
			Severity: sev, Target: name, Namespace: g.workload.Namespace, Pods: g.pods,
			Evidence: ev, Recommendation: g.advice(),
		})
	}
}

// advice names the fix for the cause that kept the workload waiting longest.
func (g *waiting) advice() string {
	switch {
	case g.fit >= g.pieces && g.fit >= g.short:
		return "A node had the GPUs, so something else kept the pod off it: a taint it does not tolerate, a node " +
			"selector or affinity for another GPU model or zone, CPU or memory the node had none left of, or a " +
			"quota (Kueue, ResourceQuota). The pod's events give the scheduler's reason (kubectl describe pod)."
	case g.pieces >= g.short:
		return "Pack GPU pods onto fewer nodes, so whole nodes stay free for large requests: KAI Scheduler " +
			"bin-packs GPUs by default; Volcano needs its binpack plugin weighted for nvidia.com/gpu; the default " +
			"scheduler needs MostAllocated scoring for it. Moving the small pods off one node frees it now."
	}
	return "The fleet was short of GPUs for this workload while some sat unrequested. Free the GPUs the other " +
		"findings name (idle pods, a model nobody calls, replicas beyond the peak) before adding nodes, or let " +
		"the workload run on fewer GPUs."
}

func askText(g *waiting) string {
	each := ""
	if len(g.pods) > 1 {
		each = " each"
	}
	if g.askLo == g.askHi {
		if g.askHi == 1 {
			return "1 GPU" + each
		}
		return fmt.Sprintf("%g GPUs%s", g.askHi, each)
	}
	return fmt.Sprintf("%g to %g GPUs%s", g.askLo, g.askHi, each)
}

// rangeText writes how many GPUs were free: "1 GPU was", "3 GPUs were" or "1 to 3 GPUs were".
func rangeText(lo, hi float64) string {
	switch {
	case lo == hi && hi == 1:
		return "1 GPU was"
	case lo == hi:
		return fmt.Sprintf("%g GPUs were", hi)
	}
	return fmt.Sprintf("%g to %g GPUs were", lo, hi)
}

// roomiest returns the node that had room for the longest; the first by name among equals.
func roomiest(room map[string]float64) string {
	best := ""
	for node, h := range room {
		if best == "" || h > room[best] || (h == room[best] && node < best) {
			best = node
		}
	}
	return best
}
