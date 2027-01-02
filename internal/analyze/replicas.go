package analyze

import (
	"fmt"
	"maps"
	"math"
	"slices"
)

// overprovisioned flags serving workloads that ran more replicas than their busiest moment needed. At each step,
// the replicas needed are the KV cache in use across all replicas divided by KVTarget, rounded up; the workload's
// peak need is the most needed at any step. Replicas beyond that peak, at any time, were never needed. A workload
// that queued requests at any point, or whose queue nobody read, is left alone: it may have needed every replica it had.
//
// The replicas needed at a step are taken to be those earlier rules counted least of: when the idle-stretch rule has
// a night's hours of all three replicas, or the no-traffic rule all of one's, what is left of the others is not all
// excess, for one of them was still needed.
func (a *analysis) overprovisioned() {
	stepHours := a.f.Window.StepHours()
	// The hours the pods of each workload held GPUs, the ones that reported no engine among them.
	held := map[string]float64{}
	for _, p := range a.pods() {
		held[p.Workload.String()] += p.RunningHours
	}
	for _, g := range a.servingGroups(false) {
		name := g.name
		if len(g.pods) < 2 {
			continue
		}
		queued, kvKnown := false, true
		steps := map[int64]bool{}
		gpusPerPod, heldHours, kvSteps := 0.0, 0.0, 0
		for _, p := range g.pods {
			// A queue whose query failed is not known to have been empty.
			if p.Engine.Waiting.Max > 0 || !p.Engine.Waiting.Measured() {
				queued = true
			}
			if !p.Engine.KV.Measured() || float64(p.Engine.KV.N) < 0.8*float64(len(p.Engine.Steps)) {
				kvKnown = false
			}
			kvSteps += p.Engine.KV.N
			for _, t := range p.Engine.Timeline() {
				steps[t] = true
			}
			eq, _ := a.f.GPUEquivalents(p)
			gpusPerPod += eq
			heldHours += p.RunningHours
		}
		// A replica that reported nothing, or for a part of its time, may be the one that needed the others.
		if under(float64(kvSteps)*stepHours, 0.8*held[name]) {
			kvKnown = false
		}
		if queued || !kvKnown || heldHours == 0 {
			continue
		}
		gpusPerPod /= heldHours

		peakNeed, peakKV, maxReplicas := 1, 0.0, 0
		left := map[int64][]float64{}
		for t := range steps {
			sum, n := 0.0, 0
			for _, p := range g.pods {
				if !p.Held(t) {
					continue
				}
				n++
				left[t] = append(left[t], a.leftAt(p, t))
				if l, ok := p.Engine.Steps[t]; ok && l.HasKV {
					sum += l.KV
				}
			}
			if n > maxReplicas {
				maxReplicas = n
			}
			if sum > peakKV {
				peakKV = sum
			}
			if need := int(math.Ceil(sum/a.t.KVTarget - 1e-9)); need > peakNeed {
				peakNeed = need
			}
		}
		// Step by step in order: the hours are a sum of floats, and a map is walked in a different order each run.
		excess := 0.0
		for _, t := range slices.Sorted(maps.Keys(left)) {
			slices.Sort(left[t])
			spare := 0.0
			for _, share := range left[t][:max(0, len(left[t])-peakNeed)] {
				spare += share
			}
			excess += spare * gpusPerPod * stepHours
		}
		// With --min-hours 0 too: no replica too many is no finding.
		if under(excess, a.t.MinHours) || excess <= 0 {
			continue
		}
		ev := []string{
			fmt.Sprintf("ran up to %d replicas of %s", maxReplicas, modelText(g.pods[0].Engine)),
			fmt.Sprintf("the KV cache in use across all replicas peaked at %s of one replica's cache", pct(peakKV)),
			fmt.Sprintf("at most %d replicas were needed to keep each under %s KV use, at the busiest step", peakNeed, pct(a.t.KVTarget)),
			"no request waited in a queue at any replica",
		}
		a.claimWorkload(name, g.ns, g.pods, Finding{
			Rule: "GPU005", Slug: "excess-replicas", Title: "More replicas than the peak load needed",
			Evidence: ev,
			Recommendation: fmt.Sprintf("Cap the workload at %d replicas, or let an autoscaler follow the load: scale on "+
				"KV cache use or requests in the system, which track an LLM server's capacity, not on CPU. Keep a "+
				"replica of headroom if the peak in this window was not the busiest you expect.", peakNeed),
		}, excess)
	}
}
