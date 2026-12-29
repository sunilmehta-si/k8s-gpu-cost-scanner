package analyze

import (
	"fmt"
	"time"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/fleet"
)

// notReady flags pods that held GPUs while they were Running and not Ready: a model server still loading its
// weights, or one whose readiness probe never passes. A Service sends such a pod no request, so the GPUs it holds
// serve nobody. The hours it was not ready are waste when its GPUs did nothing in them; a pod whose GPUs worked
// while it was not ready gets the finding with no waste, since readiness is not what its work waits for.
//
// Pods in a restart loop are left to that rule, which names the cause: a container that keeps crashing is not
// ready either.
func (a *analysis) notReady() {
	for _, p := range a.pods() {
		r := p.Readiness
		if r == nil || under(r.NotReadyHours, a.t.MinHours) || r.NotReadyHours <= 0 || a.looping[p.Key] {
			continue
		}
		ev := []string{fmt.Sprintf("Running and not Ready for %.1f of the %.1f hours it held %s: a Service sends a pod that is not ready no request",
			r.NotReadyHours, r.KnownHours, gpusText(p))}
		runs := runsOf(r.NotReady, time.Duration(a.f.Window.Step).Milliseconds())
		switch {
		case !r.EverReady:
			ev = append(ev, "it was ready at no time in the window")
		case len(runs) == 1:
			ev = append(ev, "not ready "+spanText(runs[0], a.f.Window.Start))
		default:
			longest := runs[0]
			for _, s := range runs[1:] {
				if s.hours() > longest.hours() {
					longest = s
				}
			}
			ev = append(ev, fmt.Sprintf("not ready in %d stretches, the longest %s", len(runs), spanText(longest, a.f.Window.Start)))
		}
		if p.Restarts > 0 {
			ev = append(ev, fmt.Sprintf("its containers restarted %s in the window", plural(int(p.Restarts), "time", "times")))
		}
		// What did the GPUs do while the pod was not ready? Unknown counts as work: no waste on a guess.
		var act []float64
		for _, t := range r.NotReady {
			if v, ok := p.Usage.Steps[t]; ok {
				act = append(act, v)
			}
		}
		st := fleet.Summarize(act)
		idle := false
		switch {
		case float64(st.N) < a.t.MinCoverage*float64(len(r.NotReady)) || st.N == 0:
			ev = append(ev, "GPU activity was not measured while it was not ready, so those GPU-hours are not counted as waste")
		case st.P95 < a.t.IdleActivity:
			idle = true
			ev = append(ev, fmt.Sprintf("GPU activity while not ready: average %s, 95th percentile %s", pct(st.Avg), pct(st.P95)))
		default:
			ev = append(ev, fmt.Sprintf("its GPUs worked while it was not ready (activity averaged %s), so those GPU-hours are not counted as waste", pct(st.Avg)))
		}
		hours := 0.0
		if idle {
			eq, _ := a.f.GPUEquivalents(p)
			hours = eq * r.Share
		}
		fix := "Find out why the readiness check fails (kubectl describe pod shows the probe's last result; the " +
			"container's logs show how far the server got) and fix it, or delete the pod."
		if r.EverReady {
			fix = "Shorten the time the pod takes to become ready: keep the model's weights on a volume or in the " +
				"node's cache instead of downloading them at every start, and give a slow loader a startup probe so " +
				"that a failed start is restarted instead of waiting. If the pod stops being ready under load, " +
				"read what its readiness probe checks."
		}
		taken := a.claimPod(p, Finding{
			Rule: "GPU013", Slug: "not-ready", Title: "Pod held GPUs while not ready",
			Evidence: ev, Recommendation: fix,
		}, hours)
		steps := map[int64]float64{}
		for _, t := range r.NotReady {
			steps[t] = 1
		}
		a.countSteps(p, steps, taken)
	}
}

// runsOf groups steps (Unix milliseconds, in time order) into runs of consecutive steps.
func runsOf(steps []int64, step int64) []stretch {
	var out []stretch
	for _, t := range steps {
		if n := len(out); n > 0 && t-out[n-1].to == step {
			out[n-1].to = t
			out[n-1].steps = append(out[n-1].steps, t)
			continue
		}
		out = append(out, stretch{from: t - step, to: t, steps: []int64{t}})
	}
	return out
}
