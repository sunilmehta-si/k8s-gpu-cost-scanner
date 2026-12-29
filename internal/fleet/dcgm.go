package fleet

import (
	"sort"
	"strings"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/gpu"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
)

// GPU is one physical GPU, or one MIG instance, the DCGM exporter reported.
type GPU struct {
	Node    string      `json:"node"`
	UUID    string      `json:"uuid"`
	Index   string      `json:"index"`
	Product gpu.Product `json:"product"`
	// MIGInstance is the MIG GPU instance ID when this is a slice.
	MIGInstance string `json:"mig_instance,omitempty"`
	// Pod is the pod the exporter mapped the GPU to, when it did and the pod requested GPUs.
	Pod      *PodKey `json:"pod,omitempty"`
	Activity Stats   `json:"activity"`
	// MemoryPeak is the most memory in use, as a share of capacity, when both were reported.
	MemoryPeak float64 `json:"memory_peak,omitempty"`
	PowerWatts float64 `json:"power_watts,omitempty"`
	// Loose is the GPU's activity at each step (Unix milliseconds) no pod that requested GPUs held it: the steps
	// the scheduler believed it free. LoosePods are the pods the exporter named on those steps, pods that
	// requested no GPU and had one all the same.
	Loose     map[int64]float64 `json:"-"`
	LoosePods []PodKey          `json:"-"`
}

// Usage is how a pod used its GPUs, from the DCGM exporter.
type Usage struct {
	// Activity is the GPUs' activity averaged across the pod's GPUs at each step it held them.
	Activity Stats `json:"activity"`
	// Coverage is the share of the steps the pod held GPUs that had an activity value.
	Coverage float64 `json:"coverage"`
	// MemoryPeak is the highest memory use of any of the pod's GPUs while the pod held it, as a share of capacity.
	MemoryPeak float64 `json:"memory_peak,omitempty"`
	// PowerWatts is the summed power draw of the pod's GPUs, each averaged over the time the pod held it, and for
	// a pod that had one GPU after another weighted by that time. Zero when the exporter reported none, and for MIG
	// slices, whose share of the GPU's power is not known.
	PowerWatts float64 `json:"power_watts,omitempty"`
	// GPUs is how many GPUs the exporter mapped to the pod.
	GPUs int `json:"gpus"`
	// Steps is the pod's activity at each step it held GPUs, keyed by Unix milliseconds.
	Steps map[int64]float64 `json:"-"`
	// PerGPU is each of the pod's GPUs on its own, in the order of their index on the node: the average above
	// hides a pod that drives two of its four GPUs.
	PerGPU []GPUUse `json:"-"`
}

// GPUUse is how a pod used one of its GPUs.
type GPUUse struct {
	// Index is the GPU's index on its node, as nvidia-smi numbers it; UUID is its serial.
	Index, UUID string
	// MIG is true for a MIG instance.
	MIG bool
	// Activity is the GPU's activity over the steps the pod held it and the exporter measured it; Coverage is the
	// share of the pod's steps those were.
	Activity Stats
	Coverage float64
	// MemoryPeak is the most memory in use on the GPU while the pod held it, as a share of capacity; over the
	// whole window when the exporter's memory series do not name the pod. MemoryKnown is false when the exporter
	// reported no memory for the GPU, and MemoryPeak is then zero.
	MemoryPeak  float64
	MemoryKnown bool
}

// podOf returns the pod a DCGM sample is attributed to. When Prometheus scrapes the exporter without
// honor_labels, the exporter's own pod labels are renamed exported_pod and exported_namespace and plain pod and
// namespace name the exporter itself; 4.x before the rename used pod_name and pod_namespace. The caller still
// checks the pod requested GPUs, so the exporter's own pod is never mistaken for a workload.
func podOf(l prom.Labels) (PodKey, bool) {
	for _, pair := range [][2]string{{"exported_namespace", "exported_pod"}, {"namespace", "pod"}, {"pod_namespace", "pod_name"}} {
		if ns, pod := l[pair[0]], l[pair[1]]; ns != "" && pod != "" {
			return PodKey{ns, pod}, true
		}
	}
	return PodKey{}, false
}

// nodeOf returns the node a DCGM sample came from.
func nodeOf(l prom.Labels) string {
	for _, k := range []string{"Hostname", "hostname", "node", "kubernetes_node"} {
		if v := l[k]; v != "" {
			return v
		}
	}
	return ""
}

func uuidOf(l prom.Labels) string {
	for _, k := range []string{"UUID", "uuid", "gpu_uuid"} {
		if v := l[k]; v != "" {
			return v
		}
	}
	return ""
}

func gpuID(l prom.Labels) string {
	id := uuidOf(l)
	if id == "" {
		id = nodeOf(l) + "/" + l["gpu"]
	}
	if mig := l["GPU_I_ID"]; mig != "" {
		id += "/mig-" + mig
	}
	return id
}

// attachDCGM joins the DCGM exporter's per-GPU series to the pods holding the GPUs.
func (f *Fleet) attachDCGM(s *snapshot.Snapshot) {
	activity := s.Range["gpu_activity"]
	if len(activity) == 0 {
		if len(f.Pods) > 0 {
			f.note("no GPU activity from the DCGM exporter: idle GPUs cannot be found without it")
		}
		return
	}

	memTotal := map[string]float64{}
	for _, smp := range s.Instant["gpu_memory_total_bytes"] {
		memTotal[gpuID(smp.Labels)] = smp.Value
	}
	power := map[string]float64{}
	for _, smp := range s.Instant["gpu_power_watts"] {
		// The power is an average over the window, and one +Inf sample in the window makes it +Inf: no power.
		if finite(smp.Value) {
			power[gpuID(smp.Labels)] = smp.Value
		}
	}
	// A pod's power is that of the GPUs it held, each averaged over the time it was the pod's: one sample for each
	// pair of GPU and pod, so a GPU that changed hands is shared out rightly. A second scrape of the same pair is
	// not added. MIG instances are left out: the exporter reports the whole GPU's power on each.
	pairPower := map[PodKey]map[string]float64{}
	for _, smp := range s.Instant["gpu_power_watts"] {
		key, ok := podOf(smp.Labels)
		if !ok || f.Pods[key] == nil || !finite(smp.Value) || smp.Labels["GPU_I_ID"] != "" {
			continue
		}
		if pairPower[key] == nil {
			pairPower[key] = map[string]float64{}
		}
		if id := gpuID(smp.Labels); smp.Value > pairPower[key][id] {
			pairPower[key][id] = smp.Value
		}
	}
	// Memory in use, as a share of capacity: the peak for each GPU whoever held it, and for each pair of GPU and
	// pod where the series names the pod, so a GPU that changed hands does not lend one pod the other's memory.
	type pair struct {
		pod PodKey
		gpu string
	}
	memPeak, memKnown := map[string]float64{}, map[string]bool{}
	pairPeak, pairKnown := map[pair]float64{}, map[pair]bool{}
	for _, series := range s.Range["gpu_memory_used_bytes"] {
		id := gpuID(series.Labels)
		// A capacity of infinity is none, and would make any use of it 0%.
		total := memTotal[id]
		if total <= 0 || !finite(total) {
			continue
		}
		key, named := podOf(series.Labels)
		named = named && f.Pods[key] != nil
		pr := pair{key, id}
		for _, pt := range series.Points {
			if !finite(pt.V) {
				continue
			}
			memKnown[id] = true
			r := pt.V / total
			if r > memPeak[id] {
				memPeak[id] = r
			}
			if named && f.Pods[key].Held(pt.T) {
				pairKnown[pr] = true
				if r > pairPeak[pr] {
					pairPeak[pr] = r
				}
			}
		}
	}

	// Per pod, the activity of each of its GPUs at each step, and of each GPU on its own.
	perPod := map[PodKey]map[int64][]float64{}
	perGPU := map[PodKey]map[string][]float64{}
	gpus := map[string]*GPU{}
	// read marks the steps a pod has a reading of a GPU for: an exporter scraped twice (two jobs, two Prometheus
	// replicas) has two series for the pair, which are one reading.
	read := map[pair]map[int64]bool{}
	mapped := 0
	// For the steps no requesting pod held a GPU: the series that name no such pod, the points of a pod's series
	// outside its time, and the steps a pod did hold it.
	loose, late, heldAt := map[string][]prom.Series{}, map[string][]prom.Point{}, map[string]map[int64]bool{}
	for _, series := range activity {
		id := gpuID(series.Labels)
		g := gpus[id]
		if g == nil {
			g = &GPU{
				Node:        nodeOf(series.Labels),
				UUID:        uuidOf(series.Labels),
				Index:       series.Labels["gpu"],
				Product:     gpu.Normalize(series.Labels["modelName"]),
				MIGInstance: series.Labels["GPU_I_ID"],
				MemoryPeak:  memPeak[id],
				PowerWatts:  power[id],
			}
			gpus[id] = g
		}
		key, ok := podOf(series.Labels)
		pod := f.Pods[key]
		if !ok || pod == nil {
			loose[id] = append(loose[id], series)
			continue
		}
		mapped++
		k := key
		g.Pod = &k
		if g.Node == "" {
			g.Node = pod.Node
		}
		steps := perPod[key]
		if steps == nil {
			steps = make(map[int64][]float64, len(pod.held))
			perPod[key] = steps
		}
		if perGPU[key] == nil {
			perGPU[key] = map[string][]float64{}
		}
		if heldAt[id] == nil {
			heldAt[id] = map[int64]bool{}
		}
		done := read[pair{key, id}]
		if done == nil {
			done = make(map[int64]bool, len(series.Points))
			read[pair{key, id}] = done
		}
		for _, pt := range series.Points {
			// NaN is a step the exporter gave no reading for, and an infinity is no activity: neither is a step
			// measured.
			if !finite(pt.V) {
				continue
			}
			if done[pt.T] {
				continue
			}
			if pod.Held(pt.T) {
				done[pt.T] = true
				steps[pt.T] = append(steps[pt.T], pt.V)
				perGPU[key][id] = append(perGPU[key][id], pt.V)
				heldAt[id][pt.T] = true
			} else {
				// The exporter still names a pod that no longer holds GPUs: its series outlived it.
				late[id] = append(late[id], pt)
			}
		}
	}
	f.attachLoose(gpus, loose, late, heldAt)

	// A GPU's own stats cover all of its series, whoever held it.
	byGPU := map[string][]float64{}
	for _, series := range activity {
		id := gpuID(series.Labels)
		if byGPU[id] == nil {
			byGPU[id] = make([]float64, 0, len(series.Points))
		}
		for _, pt := range series.Points {
			byGPU[id] = append(byGPU[id], pt.V)
		}
	}
	for id, g := range gpus {
		g.Activity = Summarize(byGPU[id])
		f.GPUs = append(f.GPUs, g)
	}
	sort.Slice(f.GPUs, func(i, j int) bool {
		if f.GPUs[i].Node != f.GPUs[j].Node {
			return f.GPUs[i].Node < f.GPUs[j].Node
		}
		return f.GPUs[i].UUID+f.GPUs[i].Index+f.GPUs[i].MIGInstance < f.GPUs[j].UUID+f.GPUs[j].Index+f.GPUs[j].MIGInstance
	})

	for key, pod := range f.Pods {
		steps := perPod[key]
		var avgs []float64
		perStep := make(map[int64]float64, len(steps))
		for t, vs := range steps {
			sum := 0.0
			for _, v := range vs {
				sum += v
			}
			perStep[t] = sum / float64(len(vs))
			avgs = append(avgs, perStep[t])
		}
		u := Usage{Activity: Summarize(avgs), Steps: perStep}
		if held := len(pod.held); held > 0 {
			u.Coverage = float64(len(steps)) / float64(held)
		}
		for _, id := range sortedKeys(pairPower[key]) {
			watts := pairPower[key][id] / float64(f.sharers(pod, id, pairPower))
			// More GPUs than the pod held at once are GPUs it held one after another: each drew its power for the
			// part of the time the pod had it.
			if n := len(perGPU[key][id]); n > 0 && float64(len(pairPower[key])) > max(1, pod.GPUs()) {
				watts *= float64(n) / float64(len(steps))
			}
			u.PowerWatts += watts
		}
		for id, vs := range perGPU[key] {
			g := gpus[id]
			use := GPUUse{Index: g.Index, UUID: g.UUID, MIG: g.MIGInstance != "", Activity: Summarize(vs), MemoryPeak: g.MemoryPeak, MemoryKnown: memKnown[id]}
			if pr := (pair{key, id}); pairKnown[pr] {
				use.MemoryPeak = pairPeak[pr]
			}
			if held := len(pod.held); held > 0 {
				use.Coverage = float64(len(vs)) / float64(held)
			}
			u.PerGPU = append(u.PerGPU, use)
		}
		sort.Slice(u.PerGPU, func(i, j int) bool {
			a, b := u.PerGPU[i], u.PerGPU[j]
			if len(a.Index) != len(b.Index) {
				return len(a.Index) < len(b.Index)
			}
			if a.Index != b.Index {
				return a.Index < b.Index
			}
			return a.UUID < b.UUID
		})
		u.GPUs = len(u.PerGPU)
		for _, use := range u.PerGPU {
			u.MemoryPeak = max(u.MemoryPeak, use.MemoryPeak)
		}
		pod.Usage = u
	}
	if mapped == 0 && len(f.Pods) > 0 {
		f.note("the DCGM exporter's series carry no pod that requested GPUs: turn on its Kubernetes pod mapping " +
			"(the --kubernetes flag, or kubernetes labels in the 4.9 Helm chart) so each GPU's activity can be tied to a pod")
	}
}

// attachLoose records each whole GPU's activity at the steps no pod that requested GPUs held it, and the pods the
// exporter named there. The exporter's own pod is never one of them: scraped without honor_labels, every series
// carries its namespace and pod.
func (f *Fleet) attachLoose(gpus map[string]*GPU, loose map[string][]prom.Series, late map[string][]prom.Point, heldAt map[string]map[int64]bool) {
	exporters := map[PodKey]bool{}
	for _, list := range loose {
		for _, series := range list {
			l := series.Labels
			if l["exported_pod"] != "" || l["pod_name"] != "" || strings.Contains(l["pod"], "dcgm-exporter") {
				exporters[PodKey{l["namespace"], l["pod"]}] = true
			}
		}
	}
	for id, g := range gpus {
		if g.MIGInstance != "" {
			continue
		}
		put := func(pt prom.Point) {
			if heldAt[id][pt.T] || !finite(pt.V) {
				return
			}
			if g.Loose == nil {
				g.Loose = map[int64]float64{}
			}
			if v, ok := g.Loose[pt.T]; !ok || pt.V > v {
				g.Loose[pt.T] = pt.V
			}
		}
		named := map[PodKey]bool{}
		for _, series := range loose[id] {
			for _, pt := range series.Points {
				put(pt)
			}
			if key, ok := podOf(series.Labels); ok && !exporters[key] && f.Pods[key] == nil {
				named[key] = true
			}
		}
		for _, pt := range late[id] {
			put(pt)
		}
		for key := range named {
			g.LoosePods = append(g.LoosePods, key)
		}
		sort.Slice(g.LoosePods, func(i, j int) bool { return g.LoosePods[i].String() < g.LoosePods[j].String() })
	}
}

// sharers is how many pods share a GPU with the pod through a ResourceClaim, the pod among them: the pods that
// hold one of its claims and that the exporter maps to the same GPU. The exporter reports the whole GPU's power
// on each such pod's series, so each is given its part. A pod that holds no claim shares with nobody.
func (f *Fleet) sharers(pod *Pod, gpuID string, pairPower map[PodKey]map[string]float64) int {
	n := 1
	if len(pod.Claims) == 0 {
		return n
	}
	mine := map[string]bool{}
	for _, c := range pod.Claims {
		mine[c] = true
	}
	for key, gpus := range pairPower {
		other := f.Pods[key]
		if _, on := gpus[gpuID]; !on || other == nil || other == pod || key.Namespace != pod.Key.Namespace {
			continue
		}
		for _, c := range other.Claims {
			if mine[c] {
				n++
				break
			}
		}
	}
	return n
}
