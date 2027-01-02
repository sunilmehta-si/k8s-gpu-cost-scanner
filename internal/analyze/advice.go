package analyze

import (
	"fmt"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/fleet"
)

// lowDuty notes serving pods that had traffic but were busy for little of their time. Their idle hours are not
// counted as waste: getting them back means scaling to zero between bursts or sharing the GPU, which trades cold
// starts or isolation for cost, a choice the report should not make for you.
func (a *analysis) lowDuty() {
	for _, p := range a.pods() {
		e := p.Engine
		if e == nil || under(p.RunningHours, a.t.MinHours) || e.BusyShare >= a.t.LowDuty || !e.Measured() {
			continue
		}
		left := a.unclaimed(p)
		if left <= 0 {
			continue
		}
		// Hours another rule counted as waste are not reported as idle again, and the hours a request was running are
		// not idle because a rule had some of the others: see idleLeft.
		idle := min(a.idleLeft(p), left)
		if idle <= rounding {
			continue
		}
		ev := []string{fmt.Sprintf("held %s for %.1f hours of the window", gpusText(p), p.RunningHours)}
		if e.HasGauge() {
			ev = append(ev, fmt.Sprintf("%s had a request running in %s of the steps, at most %g at once", engineName(e), pct(e.BusyShare), e.Running.Max))
		} else {
			ev = append(ev, fmt.Sprintf("%s answered a request in %s of the steps", engineName(e), pct(e.BusyShare)))
		}
		switch {
		case e.HasCounts && e.CountsRequests:
			ev = append(ev, fmt.Sprintf("finished %.0f requests and generated %.0f tokens", e.Requests, e.GenerationTokens))
		case e.HasCounts:
			ev = append(ev, fmt.Sprintf("generated %.0f tokens", e.GenerationTokens))
		}
		sev := Info
		if !under(idle, a.t.MediumHours) {
			sev = Low
		}
		fd := Finding{
			Rule: "GPU006", Slug: "low-duty", Title: "Serving pod busy for a small share of its time",
			Severity: sev, Target: p.Workload.String(), Namespace: p.Key.Namespace, Pods: []string{p.Key.Name}, Node: p.Node,
			Evidence: ev, IdleGPUHours: idle,
			Recommendation: "If the traffic comes in bursts, scale to zero between them (KServe, KEDA or Knative), " +
				"weighing the model's cold start against the idle hours. Otherwise share the GPU: run several small " +
				"models on one GPU, use MIG slices, or route this model's traffic to a pool that serves others.",
		}
		fd.throughClaims(p)
		a.findings = append(a.findings, fd)
	}
}

// idleLeft is a serving pod's GPU-hours with nothing running that no rule counted as waste, step by step: an engine's
// hours asleep, a pod's not ready and an idle stretch's are hours with nothing running too. A step the engine did not
// report counts for the idle share of those it did.
func (a *analysis) idleLeft(p *fleet.Pod) float64 {
	e := p.Engine
	eq, _ := a.f.GPUEquivalents(p)
	held := p.HeldSteps()
	// What the rules took from the hours with nothing running, in steps.
	counted := 0.0
	for _, t := range held {
		share := 1 - e.BusyShare
		if l, ok := e.Steps[t]; ok {
			share = 1
			if l.Running > 0 || (!e.HasGauge() && l.Finished > 0) {
				share = 0
			}
		}
		counted += share * a.counted[p.Key][t]
	}
	return eq * (1 - e.BusyShare - counted/float64(len(held)))
}

// oversized notes pods doing real work on a GPU much bigger than the work: activity at the 95th percentile and, for serving
// pods, KV use at its peak were both below the Oversized threshold. Advice only: the right size depends on the model's memory, which the
// metrics do not show, since vLLM and SGLang reserve most of the GPU's memory whatever the model needs.
func (a *analysis) oversized() {
	for _, p := range a.pods() {
		u := p.Usage
		if p.GPUs() == 0 || under(p.RunningHours, a.t.MinHours) || !u.Activity.Measured() || u.Coverage < a.t.MinCoverage {
			continue
		}
		if a.claimed[p.Key] > 0 || u.Activity.P95 < a.t.IdleActivity || u.Activity.P95 >= a.t.Oversized {
			continue
		}
		// A server with no KV cache gauge is judged on its GPU activity alone, like a pod that serves nothing.
		if e := p.Engine; e != nil && (e.BusyShare < a.t.LowDuty || (e.ReportsKV() && (!e.KV.Measured() || e.KV.Max >= a.t.Oversized))) {
			continue
		}
		ev := []string{
			fmt.Sprintf("GPU activity: average %s, 95th percentile %s over %.1f hours", pct(u.Activity.Avg), pct(u.Activity.P95), p.RunningHours),
		}
		if e := p.Engine; e != nil && e.ReportsKV() {
			ev = append(ev, fmt.Sprintf("%s KV cache use peaked at %s", engineName(e), pct(e.KV.Max)))
		}
		fd := Finding{
			Rule: "GPU007", Slug: "oversized-gpu", Title: "Work much smaller than the GPU",
			Severity: Info, Target: p.Workload.String(), Namespace: p.Key.Namespace, Pods: []string{p.Key.Name}, Node: p.Node,
			Evidence: ev,
			Recommendation: "Try a MIG slice or a smaller GPU type for this workload, or share the GPU with another " +
				"workload. Check the model's weights fit first: GPU memory use does not show it, because inference " +
				"servers reserve most of the memory up front.",
		}
		fd.throughClaims(p)
		a.findings = append(a.findings, fd)
	}
}
