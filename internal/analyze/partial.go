package analyze

import (
	"fmt"
	"strings"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/fleet"
)

// partlyIdle flags pods that used some of their GPUs and left the rest untouched: a job that asks for four and
// trains on two, a server started with a tensor-parallel size below its GPU count. The pod's average activity
// looks fine, so the idle rule passes it; each GPU on its own shows it.
func (a *analysis) partlyIdle() {
	for _, p := range a.pods() {
		u := p.Usage
		if len(u.PerGPU) < 2 || u.Coverage < a.t.MinCoverage || under(p.RunningHours, a.t.MinHours) {
			continue
		}
		var idle, busy []fleet.GPUUse
		whole := 0
		for _, g := range u.PerGPU {
			if !g.MIG {
				whole++
			}
			switch {
			case g.MIG || !g.Activity.Measured() || g.Coverage < a.t.MinCoverage:
				// A slice, or a GPU the exporter hardly measured: neither idle nor busy.
			case g.Activity.P95 < a.t.IdleActivity:
				idle = append(idle, g)
			default:
				busy = append(busy, g)
			}
		}
		// With nothing busy the whole pod is idle, which the rules before this one judge.
		if len(idle) == 0 || len(busy) == 0 {
			continue
		}
		// The pod's part of each of its GPUs: all of it, or a slot's share on a node that time-slices or MPS-shares
		// its GPUs, or an equal part of GPUs that several pods hold through one ResourceClaim.
		part := 1.0
		if n := a.f.Nodes[p.Node]; n != nil && n.SlotShare > 0 {
			part = n.SlotShare
		}
		if held := p.GPUs(); held < float64(whole) {
			part *= held / float64(whole)
		}
		// Hours an earlier rule counted, a night's idle stretch, took the idle GPUs' with the others'.
		counted := 0.0
		for _, t := range p.HeldSteps() {
			counted += (1 - a.leftAt(p, t)) * a.f.Window.StepHours()
		}
		hours := float64(len(idle)) * (p.RunningHours - counted) * part
		if left := a.unclaimed(p); hours > left {
			hours = left
		}
		if hours <= rounding {
			continue
		}
		peak, loaded, empty := 0.0, 0, 0
		var names []string
		for _, g := range idle {
			if g.Activity.Max > peak {
				peak = g.Activity.Max
			}
			switch {
			case !g.MemoryKnown:
			case g.MemoryPeak >= 0.1:
				loaded++
			default:
				empty++
			}
			names = append(names, gpuName(g))
		}
		busiest := 0.0
		for _, g := range busy {
			if g.Activity.Avg > busiest {
				busiest = g.Activity.Avg
			}
		}
		ev := []string{
			fmt.Sprintf("held %s for %.1f hours and used %d of them: %s stayed under %s activity at the 95th percentile (peak %s)",
				gpusText(p), p.RunningHours, len(busy), list(names, 6), pct(a.t.IdleActivity), pct(peak)),
		}
		if len(busy) == 1 {
			ev = append(ev, fmt.Sprintf("the GPU it used averaged %s", pct(busiest)))
		} else {
			ev = append(ev, fmt.Sprintf("the %d GPUs it used averaged up to %s", len(busy), pct(busiest)))
		}
		the, it := "the idle GPUs", "them"
		if len(idle) == 1 {
			the, it = "the idle GPU", "it"
		}
		switch {
		case loaded == len(idle):
			ev = append(ev, the+" had memory in use while the pod held "+it+": something was loaded there and never ran")
		case empty == len(idle):
			ev = append(ev, the+" had next to no memory in use: the workload never touched "+it)
		}
		taken := a.claimPod(p, Finding{
			Rule: "GPU010", Slug: "partly-idle", Title: "Pod used only some of its GPUs",
			Evidence: ev,
			Recommendation: "Request the GPUs the workload uses, or make it use the ones it has: check the tensor-parallel " +
				"size or device list a model server was started with, the number of processes a training job launches " +
				"(one per GPU for DDP), and CUDA_VISIBLE_DEVICES in the container.",
		}, hours)
		steps := map[int64]float64{}
		for _, t := range p.HeldSteps() {
			steps[t] = a.leftAt(p, t) * float64(len(idle)) / float64(whole)
		}
		a.countSteps(p, steps, taken)
	}
}

// gpuName names one of a pod's GPUs as the node numbers it.
func gpuName(g fleet.GPUUse) string {
	if g.Index != "" {
		return "GPU " + g.Index
	}
	return strings.TrimPrefix(g.UUID, "GPU-")
}
