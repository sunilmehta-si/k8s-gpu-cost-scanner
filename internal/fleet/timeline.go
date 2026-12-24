package fleet

import "sort"

// Moment is the fleet's GPUs at one step of the window, in whole-GPU equivalents.
type Moment struct {
	// T is the step, in Unix milliseconds.
	T int64
	// Offered is what the nodes made allocatable, Requested what the given pods held.
	Offered, Requested float64
	// Measured is the part of Requested the DCGM exporter measured at this step, and Active that part weighted
	// by its activity: 4 GPUs at 50% are 2 active.
	Measured, Active float64
}

// Timeline is the fleet at every step at which a node offered GPUs or one of the pods held some, in time order.
// Nodes are always all of the fleet's; the pods are the caller's choice, so a scan limited to some namespaces
// sees their share of the fleet.
//
// A pod's MIG slices and time-sliced slots count as their share of a GPU, at the pod's average over the window,
// which is exact for a pod that requests one kind of resource.
func (f *Fleet) Timeline(pods []*Pod) []Moment {
	at := map[int64]*Moment{}
	get := func(t int64) *Moment {
		l := at[t]
		if l == nil {
			l = &Moment{T: t}
			at[t] = l
		}
		return l
	}
	stepHours := f.Window.StepHours()
	for _, n := range f.SortedNodes() {
		slotHours := 0.0
		for _, t := range sortedKeys(n.slots) {
			slotHours += n.slots[t] * stepHours
		}
		if slotHours <= 0 {
			continue
		}
		share := f.OfferedGPUHours(n) / slotHours
		for t, v := range n.slots {
			get(t).Offered += v * share
		}
	}
	for _, p := range pods {
		heldHours := 0.0
		for _, a := range p.Allocations {
			heldHours += a.Hours
		}
		if heldHours <= 0 {
			continue
		}
		eq, _ := f.GPUEquivalents(p)
		share := eq / heldHours
		for t, v := range p.held {
			l := get(t)
			l.Requested += v * share
			if act, ok := p.Usage.Steps[t]; ok {
				l.Measured += v * share
				l.Active += v * share * act
			}
		}
	}
	out := make([]Moment, 0, len(at))
	for _, l := range at {
		out = append(out, *l)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].T < out[j].T })
	return out
}
