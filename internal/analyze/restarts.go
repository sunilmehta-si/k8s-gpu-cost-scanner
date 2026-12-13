package analyze

import (
	"fmt"
	"strings"
	"time"
)

// restartLoop flags pods whose containers kept restarting while the pod held its GPUs. A pod in CrashLoopBackOff
// is Running to the scheduler: its GPUs stay requested through every crash and every back-off. When the pod did
// no work between restarts, all its GPU-hours are waste, and this rule names the cause before the idle rules would
// report it as a pod nobody uses; when it did, the finding costs nothing and says what each restart interrupts.
func (a *analysis) restartLoop() {
	if a.t.RestartLoop <= 0 {
		return
	}
	for _, p := range a.pods() {
		if p.Restarts < a.t.RestartLoop || p.RunningHours < a.t.MinHours {
			continue
		}
		every := time.Duration(p.RunningHours / p.Restarts * float64(time.Hour)).Round(time.Minute)
		ev := []string{fmt.Sprintf("its containers restarted %.0f times in the %.1f hours it held %s: one restart every %s",
			p.Restarts, p.RunningHours, gpusText(p), every)}
		oom := strings.Contains(p.LastTerminated, "OOMKilled")
		switch {
		case oom:
			ev = append(ev, "last termination: "+p.LastTerminated+" (the kernel enforcing the container's limit on host memory, not GPU memory)")
		case p.LastTerminated != "":
			ev = append(ev, "last termination: "+p.LastTerminated)
		}
		// Did it do anything between restarts? Unknown counts as yes: no waste is claimed on a guess.
		worked := true
		u := p.Usage
		switch e := p.Engine; {
		case e != nil:
			worked = e.Requests > 0 || e.GenerationTokens > 0 || e.PromptTokens > 0 || e.Running.Max > 0
			if worked {
				ev = append(ev, fmt.Sprintf("%s still answered requests between restarts; each restart drops the requests in flight and reloads the model", engineName(e)))
			} else {
				ev = append(ev, fmt.Sprintf("%s answered no request in the window", engineName(e)))
			}
		case u.Activity.Measured() && u.Coverage >= a.t.MinCoverage:
			worked = u.Activity.P95 >= a.t.IdleActivity
			if worked {
				ev = append(ev, fmt.Sprintf("GPU activity averaged %s between restarts, so some work ran; whatever was not checkpointed ran again", pct(u.Activity.Avg)))
			} else {
				ev = append(ev, fmt.Sprintf("GPU activity stayed idle: average %s, 95th percentile %s", pct(u.Activity.Avg), pct(u.Activity.P95)))
			}
		default:
			ev = append(ev, "GPU activity was not measured, so its GPU-hours are not counted as waste")
		}
		hours := 0.0
		if !worked {
			hours = a.unclaimed(p)
		}
		fix := "Read the crashed container's logs (kubectl logs --previous) and its events (kubectl describe pod), and fix the crash."
		if oom {
			fix = "Raise the container's memory limit, or lower what it loads into host memory (data-loader workers, a " +
				"model read into RAM before it moves to the GPU, tokenizer caches)."
		}
		if !worked {
			fix += " Until then scale the workload to zero: a pod in CrashLoopBackOff keeps its GPUs through every back-off."
		}
		a.looping[p.Key] = true
		a.claimPod(p, Finding{
			Rule: "GPU011", Slug: "restart-loop", Title: "Pod kept restarting while holding GPUs",
			Evidence: ev, Recommendation: fix,
		}, hours)
	}
}
