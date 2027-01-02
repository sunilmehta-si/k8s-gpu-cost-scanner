package analyze

import (
	"fmt"
	"maps"
	"slices"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/fleet"
)

// noTraffic flags serving pods that held GPUs and answered nothing: no request finished and no token was generated
// in the window, or, when the engine's counters are missing, no request was ever running.
func (a *analysis) noTraffic() {
	for _, p := range a.pods() {
		e := p.Engine
		if e == nil || under(p.RunningHours, a.t.MinHours) {
			continue
		}
		var silent bool
		var ev []string
		switch {
		case e.HasCounts && e.CountsRequests:
			// A counter whose query failed reads 0 like one that counted nothing: the prompt tokens and the requests
			// finished step by step have to agree.
			silent = e.Requests == 0 && e.GenerationTokens == 0 && e.PromptTokens == 0 && !finishedAny(e)
			ev = append(ev, fmt.Sprintf("%s finished 0 requests and generated 0 tokens in the window", engineName(e)))
			if !e.Generates() {
				ev[len(ev)-1] = fmt.Sprintf("%s answered 0 requests in the window", engineName(e))
			}
		case e.HasCounts:
			// Prompt tokens count as work: a server answering only embeddings generates none.
			silent = e.GenerationTokens == 0 && e.PromptTokens == 0 && e.Running.Max == 0
			ev = append(ev, fmt.Sprintf("%s processed 0 tokens in the window and never had a request running (it counts no requests)", engineName(e)))
		case e.HasGauge():
			// A request that came and went between two samples of the gauge still shows in the requests finished
			// step by step, when those were collected.
			silent = e.Running.Measured() && !answered(e)
			ev = append(ev, fmt.Sprintf("%s never had a request running (its request and token counters were not collected)", engineName(e)))
		default:
			silent = e.Measured() && e.BusyShare == 0
			ev = append(ev, fmt.Sprintf("%s answered no request in any step (its counters over the window were not collected)", engineName(e)))
		}
		// A server scraped for less of the pod's time than a GPU must be measured for says nothing of the rest: the idle
		// rule has the pod if its GPUs did nothing.
		if !silent || float64(len(e.Steps)) < a.t.MinCoverage*float64(len(p.HeldSteps())) {
			continue
		}
		hours := a.unclaimed(p)
		if hours <= 0 {
			continue
		}
		ev = append([]string{fmt.Sprintf("held %s for %.1f hours of the window", gpusText(p), p.RunningHours)}, ev...)
		if u := p.Usage; u.Activity.Measured() {
			ev = append(ev, fmt.Sprintf("GPU activity averaged %s", pct(u.Activity.Avg)))
		}
		a.claimPod(p, Finding{
			Rule: "GPU002", Slug: "no-traffic", Title: "Model served no traffic",
			Evidence: ev,
			Recommendation: "Scale the model to zero while nothing calls it (KServe minReplicas: 0, a KEDA ScaledObject " +
				"with minReplicaCount: 0, or Knative), or remove it if nothing should. Check first that clients are not " +
				"failing to reach it: a broken route also shows as no traffic.",
		}, hours)
	}
}

// asleep flags vLLM engines that spent much of the window in sleep mode while their pod kept the GPUs. Sleep mode
// frees GPU memory, but the GPU stays allocated to the pod, so nothing else can be scheduled on it.
func (a *analysis) asleep() {
	for _, p := range a.pods() {
		e := p.Engine
		if e == nil || e.AwakeShare == nil || under(p.RunningHours, a.t.MinHours) {
			continue
		}
		// Another engine in the same pod may use the GPU while this one sleeps; then the GPU is busy. Judge the
		// GPU only on the steps this engine was asleep.
		sleepingActivity, measured := 0.0, 0
		slept := map[int64]float64{}
		for t, l := range e.Steps {
			if l.Asleep {
				slept[t] = 1
			}
			if v, ok := p.Usage.Steps[t]; ok && l.Asleep {
				sleepingActivity += v
				measured++
			}
		}
		// Of all the pod's time: a step the engine did not report is not known to be one it slept in.
		asleep := float64(len(slept)) / float64(len(p.HeldSteps()))
		if asleep < 0.1 {
			continue
		}
		if measured > 0 && sleepingActivity/float64(measured) >= 2*a.t.IdleActivity {
			continue
		}
		eq, _ := a.f.GPUEquivalents(p)
		// The restart-loop or not-ready rule may have counted these hours, and named what keeps the engine from work.
		counted := 0.0
		for _, t := range slices.Sorted(maps.Keys(slept)) {
			counted += (1 - a.leftAt(p, t)) * eq / p.RunningHours * a.f.Window.StepHours()
		}
		hours := min(eq*asleep-counted, a.unclaimed(p))
		if hours <= rounding {
			continue
		}
		ev := []string{
			fmt.Sprintf("held %s for %.1f hours of the window", gpusText(p), p.RunningHours),
			fmt.Sprintf("vLLM engine for %s was asleep %s of that time (vllm:engine_sleep_state)", modelText(e), pct(asleep)),
		}
		if measured > 0 {
			ev = append(ev, fmt.Sprintf("GPU activity averaged %s while the engine slept", pct(sleepingActivity/float64(measured))))
		}
		taken := a.claimPod(p, Finding{
			Rule: "GPU003", Slug: "engine-asleep", Title: "Engine asleep while holding GPUs",
			Evidence: ev,
			Recommendation: "Sleep mode releases GPU memory, not the GPU. If the model sleeps this much, scale the pod " +
				"to zero and back instead, or run the models that take turns sleeping in one pod so they share the GPU.",
		}, hours)
		a.countSteps(p, slept, taken)
	}
}

// answered reports whether a model server did any work in the window, by whichever of its signals was collected:
// its counters over the window, its gauge of requests running, or the requests it finished step by step. The last
// is all there is for a server with no such gauge when the query for the window's counters failed.
func answered(e *fleet.Engine) bool {
	if e.Requests > 0 || e.GenerationTokens > 0 || e.PromptTokens > 0 || e.Running.Max > 0 {
		return true
	}
	for _, l := range e.Steps {
		if !l.Idle() {
			return true
		}
	}
	return false
}

// finishedAny reports whether the server finished a request in any step.
func finishedAny(e *fleet.Engine) bool {
	for _, l := range e.Steps {
		if l.Finished > 0 {
			return true
		}
	}
	return false
}

func engineName(e *fleet.Engine) string {
	return fleet.EngineName(e.Kind) + " (" + modelText(e) + ")"
}

func modelText(e *fleet.Engine) string {
	if e.Model == "" {
		return "unnamed model"
	}
	return e.Model
}
