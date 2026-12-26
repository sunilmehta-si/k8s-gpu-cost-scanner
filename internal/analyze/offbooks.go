package analyze

import (
	"fmt"
	"maps"
	"slices"
	"sort"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/fleet"
)

// offBooks flags nodes whose GPUs ran work while no pod requested them: a container that reaches the GPUs without
// asking the scheduler, a process on the host, or a pod whose GPUs come some way kube-state-metrics' requests do
// not show. To the scheduler those GPUs are free, and so they were to GPU004, which counted them as waste. They
// are not waste, they are work nobody is charged for: this rule reports them and GPU004 leaves them out.
//
// At each step a node is credited no more busy GPUs than it had unrequested, so GPUs whose pod the exporter
// failed to name are not mistaken for this.
func (a *analysis) offBooks() {
	stepHours := a.f.Window.StepHours()
	type nodeUse struct {
		at   map[int64][]*fleet.GPU
		gpus map[*fleet.GPU]int
	}
	nodes := map[string]*nodeUse{}
	for _, g := range a.f.GPUs {
		n := a.f.Nodes[g.Node]
		// A slot of a time-sliced GPU is not a GPU: leave shared nodes to the rules that know the share.
		if n == nil || n.SlotShare != 1 {
			continue
		}
		for t, v := range g.Loose {
			if v < a.t.IdleActivity {
				continue
			}
			u := nodes[g.Node]
			if u == nil {
				u = &nodeUse{at: map[int64][]*fleet.GPU{}, gpus: map[*fleet.GPU]int{}}
				nodes[g.Node] = u
			}
			u.at[t] = append(u.at[t], g)
			u.gpus[g]++
		}
	}
	names := make([]string, 0, len(nodes))
	for name := range nodes {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		u := nodes[name]
		hours := 0.0
		// Step by step in order: the hours are a sum of floats, and a map is walked in a different order each run.
		for _, t := range slices.Sorted(maps.Keys(u.at)) {
			busy := float64(len(u.at[t]))
			if free := a.f.FreeGPUs(t)[name]; busy > free {
				busy = free
			}
			hours += busy * stepHours
		}
		if under(hours, a.t.MinHours) || hours <= 0 {
			continue
		}
		gs := make([]*fleet.GPU, 0, len(u.gpus))
		for g := range u.gpus {
			gs = append(gs, g)
		}
		sort.Slice(gs, func(i, j int) bool {
			if u.gpus[gs[i]] != u.gpus[gs[j]] {
				return u.gpus[gs[i]] > u.gpus[gs[j]]
			}
			return gs[i].UUID+gs[i].Index < gs[j].UUID+gs[j].Index
		})
		var each []string
		pods := map[string]bool{}
		for _, g := range gs {
			sum := 0.0
			for _, t := range slices.Sorted(maps.Keys(g.Loose)) {
				if v := g.Loose[t]; v >= a.t.IdleActivity {
					sum += v
				}
			}
			each = append(each, fmt.Sprintf("%s (%.1f hours, %s busy)", gpuName(fleet.GPUUse{Index: g.Index, UUID: g.UUID}),
				float64(u.gpus[g])*stepHours, pct(sum/float64(u.gpus[g]))))
			for _, p := range g.LoosePods {
				pods[p.String()] = true
			}
		}
		ev := []string{fmt.Sprintf("%s ran work for %s while no pod had requested them: %s",
			plural(len(gs), "GPU", "GPUs"), hrs(hours), list(each, 4))}
		if len(pods) > 0 {
			ev = append(ev, fmt.Sprintf("the DCGM exporter names the pods on them, which request no nvidia.com/gpu: %s", list(keys(pods), 4)))
		} else {
			ev = append(ev, "the DCGM exporter names no pod on them: a process on the host, or a container that reaches the GPUs without requesting them")
		}
		ev = append(ev, "the scheduler counts these GPUs as free and may place another pod on them; their cost lands on no workload")
		a.offBooksHours[name] = hours
		fd := Finding{
			Rule: "GPU012", Slug: "unrequested-use", Title: "GPUs busy that no pod requested",
			Target: "node/" + name, Node: name, Evidence: ev, BusyGPUHours: hours, Severity: a.severity(hours),
			Recommendation: "Find what runs there (nvidia-smi on the node lists the processes) and have it request its GPUs, " +
				"so the scheduler knows they are taken and the cost reaches its owner. A pod that requests no GPU can still " +
				"be handed every GPU on the node when the NVIDIA runtime is the default one: the device plugin's README " +
				"warns of it, and its volume-mounts device-list strategy is the usual guard.",
		}
		fd.BusyCost, fd.Priced = a.cost(name, hours)
		a.findings = append(a.findings, fd)
	}
}
