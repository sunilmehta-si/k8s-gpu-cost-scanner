package analyze

import (
	"maps"
	"slices"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/fleet"
)

// countSteps records at which steps the hours a rule took from a pod were: shares says how much of the pod's GPUs
// the rule means at each step, 1 for all of them, and hours is what it was given in the end. A rule that takes
// some of a pod's hours leaves the rest to later rules, and only the steps say whether what a later rule finds is
// among the rest or is the same hours again.
func (a *analysis) countSteps(p *fleet.Pod, shares map[int64]float64, hours float64) {
	eq, _ := a.f.GPUEquivalents(p)
	if hours <= 0 || eq <= 0 || p.RunningHours <= 0 {
		return
	}
	sum := 0.0
	for _, t := range slices.Sorted(maps.Keys(shares)) {
		sum += shares[t]
	}
	if sum <= 0 {
		return
	}
	scale := min(1, hours/(sum*eq/p.RunningHours*a.f.Window.StepHours()))
	at := a.counted[p.Key]
	if at == nil {
		at = map[int64]float64{}
		a.counted[p.Key] = at
	}
	for t, share := range shares {
		at[t] = min(1, at[t]+share*scale)
	}
}

// leftAt is the share of the pod's GPUs at the step no rule has counted as waste: 1 for a pod no rule took hours
// from, 0 at every step for one a rule took whole.
func (a *analysis) leftAt(p *fleet.Pod, t int64) float64 {
	if a.unclaimed(p) <= 0 {
		return 0
	}
	return 1 - a.counted[p.Key][t]
}
