package fleet

import (
	"math"
	"sort"
	"strings"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
)

// attachRestarts records how often each pod's containers restarted in the window and why they last terminated.
func (f *Fleet) attachRestarts(s *snapshot.Snapshot) {
	for _, smp := range s.Instant["pod_restarts"] {
		p := f.Pods[PodKey{smp.Labels["namespace"], smp.Labels["pod"]}]
		if p == nil || isNaN(smp.Value) || smp.Value <= 0 {
			continue
		}
		// increase() extrapolates to the window's edges, so a counter that rose by 3 reads 3.02.
		if n := math.Round(smp.Value); n > p.Restarts {
			p.Restarts = n
		}
	}
	reasons := map[PodKey]map[string]bool{}
	for _, smp := range s.Instant["pod_last_terminated"] {
		key := PodKey{smp.Labels["namespace"], smp.Labels["pod"]}
		r := smp.Labels["reason"]
		if f.Pods[key] == nil || r == "" {
			continue
		}
		if reasons[key] == nil {
			reasons[key] = map[string]bool{}
		}
		reasons[key][r] = true
	}
	for key, set := range reasons {
		// A sidecar that completed says nothing about why the pod restarts, unless that is all there is.
		if len(set) > 1 {
			delete(set, "Completed")
		}
		var rs []string
		for r := range set {
			rs = append(rs, r)
		}
		sort.Slice(rs, func(i, j int) bool {
			if (rs[i] == "OOMKilled") != (rs[j] == "OOMKilled") {
				return rs[i] == "OOMKilled"
			}
			return rs[i] < rs[j]
		})
		f.Pods[key].LastTerminated = strings.Join(rs, ", ")
	}
}
