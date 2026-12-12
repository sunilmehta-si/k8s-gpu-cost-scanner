package fleet

import (
	"sort"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/gpu"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
)

// Dynamic Resource Allocation hands a pod its GPUs through a ResourceClaim instead of an nvidia.com/gpu request:
// such a pod requests no GPU resource, and kube-state-metrics' request metrics do not show it. Its GPUs are read
// from the claims: which devices each claim holds, and which running pods each claim is reserved for.

type claimKey struct{ namespace, name string }

type deviceKey struct{ pool, device string }

// draRequests turns the claims into series shaped like pod_gpu_requests: for each pod, node and resource, the
// GPUs or MIG devices the pod held at each step. A device counts once however many hold it: a claim reserved for
// two pods gives each half of its devices, and so does a device shared between two claims. The second result
// names each pod's claims.
func draRequests(s *snapshot.Snapshot) ([]prom.Series, map[PodKey][]string) {
	type holder struct {
		pod  PodKey
		node string
	}
	// The running pods of each claim, step by step.
	pods := map[claimKey]map[int64][]holder{}
	for _, series := range s.Range["dra_claim_pods"] {
		l := series.Labels
		ck := claimKey{l["namespace"], l["resourceclaim"]}
		if ck.namespace == "" || ck.name == "" || l["pod"] == "" {
			continue
		}
		h := holder{PodKey{l["namespace"], l["pod"]}, l["node"]}
		if pods[ck] == nil {
			pods[ck] = map[int64][]holder{}
		}
		for _, pt := range series.Points {
			if pt.V > 0 && !isNaN(pt.V) {
				pods[ck][pt.T] = append(pods[ck][pt.T], h)
			}
		}
	}
	if len(pods) == 0 {
		return nil, nil
	}
	// The claims holding each device, step by step. The same device in two series of one claim (two share IDs,
	// or two kube-state-metrics replicas) is one hold.
	type hold struct {
		claim claimKey
		dev   deviceKey
	}
	claimsOf := map[deviceKey]map[int64][]claimKey{}
	seen := map[hold]map[int64]bool{}
	resource := map[deviceKey]string{}
	for _, series := range s.Range["dra_claim_devices"] {
		l := series.Labels
		ck := claimKey{l["namespace"], l["resourceclaim"]}
		d, ok := gpu.ParseDRADevice(l["device"])
		if !ok || pods[ck] == nil {
			continue
		}
		dk := deviceKey{l["pool"], l["device"]}
		resource[dk] = d.Resource()
		h := hold{ck, dk}
		if seen[h] == nil {
			seen[h] = map[int64]bool{}
		}
		if claimsOf[dk] == nil {
			claimsOf[dk] = map[int64][]claimKey{}
		}
		for _, pt := range series.Points {
			if pt.V <= 0 || isNaN(pt.V) || seen[h][pt.T] {
				continue
			}
			seen[h][pt.T] = true
			claimsOf[dk][pt.T] = append(claimsOf[dk][pt.T], ck)
		}
	}

	type seriesKey struct {
		pod            PodKey
		node, resource string
	}
	held := map[seriesKey]map[int64]float64{}
	names := map[PodKey]map[string]bool{}
	for dk, steps := range claimsOf {
		for t, claims := range steps {
			var holders []holder
			for _, ck := range claims {
				for _, h := range pods[ck][t] {
					holders = append(holders, h)
					if names[h.pod] == nil {
						names[h.pod] = map[string]bool{}
					}
					names[h.pod][ck.name] = true
				}
			}
			for _, h := range holders {
				node := h.node
				if node == "" {
					// NVIDIA's driver publishes one pool for each node, named after it.
					node = dk.pool
				}
				sk := seriesKey{h.pod, node, resource[dk]}
				if held[sk] == nil {
					held[sk] = map[int64]float64{}
				}
				held[sk][t] += 1 / float64(len(holders))
			}
		}
	}
	keys := make([]seriesKey, 0, len(held))
	for sk := range held {
		keys = append(keys, sk)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.pod != b.pod {
			return a.pod.String() < b.pod.String()
		}
		if a.node != b.node {
			return a.node < b.node
		}
		return a.resource < b.resource
	})
	out := make([]prom.Series, 0, len(keys))
	for _, sk := range keys {
		series := prom.Series{Labels: prom.Labels{"namespace": sk.pod.Namespace, "pod": sk.pod.Name, "node": sk.node, "resource": sk.resource}}
		for _, t := range sortedKeys(held[sk]) {
			// A third and a third and a third are one GPU, not 0.9999999999999999 of one.
			series.Points = append(series.Points, prom.Point{T: t, V: roundShare(held[sk][t])})
		}
		out = append(out, series)
	}
	claims := map[PodKey][]string{}
	for pod, set := range names {
		claims[pod] = sortedKeys(set)
	}
	return out, claims
}

// roundShare removes the float error from a sum of shares of a device.
func roundShare(v float64) float64 {
	const scale = 1e9
	return float64(int64(v*scale+0.5)) / scale
}

// withoutRequested returns the claims' series less what the same pod already requests as the same resource. On a
// cluster that meets nvidia.com/gpu requests through DRA, a pod shows both ways, as a request and as a claim the
// scheduler made for it, and they are the same GPUs: only what the claims hold beyond the request is added.
func withoutRequested(claims, requests []prom.Series) []prom.Series {
	type key struct {
		pod      PodKey
		resource string
	}
	requested := map[key]map[int64]float64{}
	for _, series := range requests {
		k := key{PodKey{series.Labels["namespace"], series.Labels["pod"]}, series.Labels["resource"]}
		for _, pt := range series.Points {
			if pt.V > 0 && !isNaN(pt.V) {
				if requested[k] == nil {
					requested[k] = map[int64]float64{}
				}
				requested[k][pt.T] += pt.V
			}
		}
	}
	if len(requested) == 0 {
		return claims
	}
	var out []prom.Series
	for _, series := range claims {
		k := key{PodKey{series.Labels["namespace"], series.Labels["pod"]}, series.Labels["resource"]}
		left := prom.Series{Labels: series.Labels}
		for _, pt := range series.Points {
			have := requested[k][pt.T]
			if pt.V > have {
				left.Points = append(left.Points, prom.Point{T: pt.T, V: pt.V - have})
			}
			// What this series covered of the request is not covered again by the pod's next one.
			if have > 0 {
				requested[k][pt.T] = max(0, have-pt.V)
			}
		}
		if len(left.Points) > 0 {
			out = append(out, left)
		}
	}
	return out
}

// offerDRADevices adds the GPUs nodes offer through ResourceSlices to what they offer through the device plugin.
// A node that hands out its GPUs by Dynamic Resource Allocation advertises no nvidia.com/gpu, so without this it
// would offer nothing and its unrequested GPUs could not be found.
//
// kube-state-metrics gives the number of devices in a node's slices and not what they are, and NVIDIA's driver
// publishes more devices than the node has GPUs in three cases: MIG devices, several to a GPU; dynamic MIG, where
// every GPU is published with every way to partition it; and passthrough, where every GPU is published twice. So
// the count is capped at the physical GPUs the DCGM exporter reports on the node, which is the node's capacity in
// whole GPUs in each of those cases. It runs after the DCGM exporter's series are attached for that reason.
func (f *Fleet) offerDRADevices(s *snapshot.Snapshot) {
	devices := map[string]map[int64]float64{}
	for _, series := range s.Range["node_dra_devices"] {
		name := series.Labels["node"]
		if name == "" {
			// NVIDIA's driver publishes one pool for each node, named after it.
			name = series.Labels["pool"]
		}
		if name == "" {
			continue
		}
		if devices[name] == nil {
			devices[name] = map[int64]float64{}
		}
		for _, pt := range series.Points {
			if pt.V > 0 && !isNaN(pt.V) {
				devices[name][pt.T] += pt.V
			}
		}
	}
	physical := map[string]map[string]bool{}
	for _, g := range f.GPUs {
		if g.Node == "" || g.UUID == "" {
			continue
		}
		if physical[g.Node] == nil {
			physical[g.Node] = map[string]bool{}
		}
		physical[g.Node][g.UUID] = true
	}
	stepHours := f.Window.StepHours()
	for _, name := range sortedKeys(devices) {
		n := f.Nodes[name]
		if n == nil {
			n = &Node{Name: name, Offered: map[string]float64{}, OfferedHours: map[string]float64{}, whole: map[int64]float64{}, slots: map[int64]float64{}}
			f.Nodes[name] = n
		}
		if n.slots == nil {
			n.slots = map[int64]float64{}
		}
		limit := float64(len(physical[name]))
		added := false
		for _, t := range sortedKeys(devices[name]) {
			v := devices[name][t]
			if limit > 0 && v > limit {
				v = limit
			}
			// A node that also advertises nvidia.com/gpu offers the same GPUs both ways: the larger count.
			have := n.whole[t]
			if v <= have {
				continue
			}
			added = true
			n.whole[t] = v
			n.slots[t] += v - have
			n.OfferedHours[wholeGPU] += (v - have) * stepHours
			if v > n.Offered[wholeGPU] {
				n.Offered[wholeGPU] = v
			}
		}
		if !added {
			continue
		}
		n.DRA = true
		if limit == 0 {
			n.SlicesUnchecked = true
			f.note("node %s offers GPUs through Dynamic Resource Allocation and the DCGM exporter reported none of its GPUs: "+
				"every device in its ResourceSlices is counted as a whole GPU, which is too many if it publishes MIG "+
				"devices or has dynamic MIG or passthrough on, so the GPUs no pod claimed on it are not reported", name)
		}
	}
	// On a node whose GPUs are handed out as MIG devices, the whole GPUs left free cannot be told from the count.
	for _, p := range f.Pods {
		if len(p.Claims) == 0 {
			continue
		}
		for _, a := range p.Allocations {
			if n := f.Nodes[p.Node]; a.MIG != nil && n != nil && n.DRA {
				n.draMIG = true
			}
		}
	}
}
