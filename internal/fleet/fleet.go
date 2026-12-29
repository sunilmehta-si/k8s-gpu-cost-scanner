// Package fleet turns a snapshot's raw series into the GPU fleet it describes: which pods held which GPUs for how
// long, on which nodes, for which workloads, and how busy the GPUs and serving engines were.
package fleet

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"time"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/gpu"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
)

// PodKey names a pod.
type PodKey struct {
	Namespace string `json:"namespace"`
	Name      string `json:"pod"`
}

func (k PodKey) String() string { return k.Namespace + "/" + k.Name }

// Workload is the controller a pod belongs to, such as Deployment/vllm-llama.
type Workload struct {
	Namespace string `json:"namespace"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
}

func (w Workload) String() string { return w.Namespace + "/" + w.Kind + "/" + w.Name }

// Allocation is one GPU resource a pod requested: whole GPUs, or slices of one MIG profile.
type Allocation struct {
	Resource string   `json:"resource"`
	MIG      *gpu.MIG `json:"mig,omitempty"`
	// Count is the most GPUs or slices the pod requested at once.
	Count float64 `json:"count"`
	// Hours is the GPU-hours or slice-hours: the count summed over every step the pod was running.
	Hours float64 `json:"hours"`
}

// Pod is a running pod that requested GPUs at some time in the window. Node is the last it was on: a pod replaced
// on another node under the same name was on others before, which NodeAt and NodeShares know.
type Pod struct {
	Key         PodKey       `json:"key"`
	Node        string       `json:"node"`
	Workload    Workload     `json:"workload"`
	Allocations []Allocation `json:"allocations"`
	// RunningHours is how long the pod ran with its GPUs during the window.
	RunningHours float64   `json:"running_hours"`
	FirstSeen    time.Time `json:"first_seen"`
	LastSeen     time.Time `json:"last_seen"`
	// Restarts is how many times the pod's containers restarted in the window. LastTerminated is why a container
	// last terminated (OOMKilled, Error), when kube-state-metrics said; several reasons are joined by commas.
	Restarts       float64 `json:"restarts,omitempty"`
	LastTerminated string  `json:"last_terminated,omitempty"`
	// Usage is how busy the pod's GPUs were, from the DCGM exporter.
	Usage Usage `json:"usage"`
	// Claims names the ResourceClaims the pod held GPUs through, for a pod that got them by Dynamic Resource
	// Allocation; empty for a pod that requested nvidia.com/gpu from the device plugin.
	Claims []string `json:"resource_claims,omitempty"`
	// Readiness is the pod's Ready condition over the time it held GPUs; nil when kube-state-metrics did not
	// report it.
	Readiness *Readiness `json:"readiness,omitempty"`
	// Engine is what the pod's model server reported; nil for pods that run none of Engines.
	Engine *Engine `json:"engine,omitempty"`
	// held marks the steps (by Unix milliseconds) the pod held GPUs, to line other series up against.
	held map[int64]float64
	// whole is the whole GPUs (nvidia.com/gpu) the pod requested at each step.
	whole map[int64]float64
	// before is the node the pod was on at the steps it was not yet on Node; nil for a pod that never moved.
	before map[int64]string
	// ready is the pod's Ready condition at each step it held GPUs and kube-state-metrics reported it.
	ready map[int64]bool
}

// GPUs is the most whole GPUs the pod requested; MIG slices are not counted here.
func (p *Pod) GPUs() float64 {
	n := 0.0
	for _, a := range p.Allocations {
		if a.MIG == nil {
			n += a.Count
		}
	}
	return n
}

// Held reports whether the pod held GPUs at time t (Unix milliseconds), and how many allocations' worth.
func (p *Pod) Held(t int64) bool { return p.held[t] > 0 }

// NodeAt returns the node the pod was on at a step it held GPUs (Unix milliseconds).
func (p *Pod) NodeAt(t int64) string {
	if n, ok := p.before[t]; ok {
		return n
	}
	return p.Node
}

// NodeShares splits the pod's GPU-hours between the nodes it held GPUs on, as shares that add up to 1: all on its
// one node, for a pod that never moved.
func (p *Pod) NodeShares() map[string]float64 {
	if len(p.before) == 0 {
		return map[string]float64{p.Node: 1}
	}
	total, on := 0.0, map[string]float64{}
	for _, t := range sortedKeys(p.held) {
		total += p.held[t]
		on[p.NodeAt(t)] += p.held[t]
	}
	for n := range on {
		on[n] /= total
	}
	return on
}

// HeldSteps returns the steps the pod held GPUs at (Unix milliseconds), in time order.
func (p *Pod) HeldSteps() []int64 { return sortedKeys(p.held) }

// Node is a node that offered GPUs to pods at some time in the window.
type Node struct {
	Name string `json:"name"`
	// Offered is, per resource, the most GPUs or slices the node made allocatable.
	Offered map[string]float64 `json:"offered"`
	// OfferedHours is, per resource, the GPU-hours or slice-hours the node made allocatable.
	OfferedHours map[string]float64 `json:"offered_hours"`
	// Product is the node's GPU model; gpu.Unknown when no source named it.
	Product gpu.Product `json:"product"`
	// InstanceType is the cloud instance type, when a node label or OpenCost named it.
	InstanceType string `json:"instance_type,omitempty"`
	// Pool is the node pool the node belongs to, when a node label of GKE, EKS, AKS or Karpenter named it, and
	// Capacity how it is bought: "spot", "on-demand", "reserved" or "preemptible"; "" when no label said.
	Pool     string `json:"pool,omitempty"`
	Capacity string `json:"capacity,omitempty"`
	// SlotShare is the share of a physical GPU one nvidia.com/gpu slot is: 1, or less on a node that time-slices
	// or MPS-shares its GPUs, or hands out MIG slices as nvidia.com/gpu, and says so through GPU Feature Discovery's
	// labels.
	SlotShare float64 `json:"slot_share"`
	// DRA is true for a node that offered GPUs through ResourceSlices, by Dynamic Resource Allocation.
	DRA bool `json:"dra,omitempty"`
	// SlicesUnchecked is true for such a node when the DCGM exporter reported none of its GPUs, so the devices
	// its ResourceSlices list could not be checked against the GPUs it has.
	SlicesUnchecked bool `json:"slices_unchecked,omitempty"`
	// whole is the whole GPUs (nvidia.com/gpu) the node offered at each step.
	whole map[int64]float64
	// draMIG marks a node whose claims hold MIG devices: its free whole GPUs are not known.
	draMIG bool
	// slots is everything the node offered at each step, whole GPUs and MIG slices alike.
	slots map[int64]float64
}

// Unscheduled is a pod that asked for whole GPUs and that the scheduler could place on no node for some of the
// window.
type Unscheduled struct {
	Key      PodKey   `json:"key"`
	Workload Workload `json:"workload"`
	// GPUs is the most whole GPUs the pod asked for; Hours how long it was unschedulable.
	GPUs  float64 `json:"gpus"`
	Hours float64 `json:"hours"`
	// Steps is the GPUs it asked for at each step it was unschedulable, keyed by Unix milliseconds.
	Steps map[int64]float64 `json:"-"`
}

// Fleet is everything the snapshot says about the cluster's GPUs.
type Fleet struct {
	Window snapshot.Window
	Pods   map[PodKey]*Pod
	Nodes  map[string]*Node
	// Unscheduled are the pods that asked for whole GPUs and were unschedulable, in name order.
	Unscheduled []*Unscheduled
	// GPUs are the GPUs and MIG instances the DCGM exporter reported.
	GPUs []*GPU
	// Notes say what the fleet could not be built from, for the report's blind spots.
	Notes []string
}

// Build reads the fleet out of a snapshot.
func Build(s *snapshot.Snapshot) *Fleet {
	f := &Fleet{Window: s.Window, Pods: map[PodKey]*Pod{}, Nodes: map[string]*Node{}}
	stepHours := s.Window.StepHours()

	// GPUs held through ResourceClaims count as the requests they stand for.
	requests := s.Range["pod_gpu_requests"]
	claimed, claimNames := draRequests(s)
	requests = append(requests[:len(requests):len(requests)], withoutRequested(claimed, requests)...)
	// What each pod held of each resource at each step. A pod has two series of one resource when it moved: a
	// StatefulSet's pod keeps its name when it is replaced, and its replacement may run on another node.
	steps := map[PodKey]map[string]map[int64]float64{}
	for _, series := range requests {
		key := PodKey{series.Labels["namespace"], series.Labels["pod"]}
		if key.Namespace == "" || key.Name == "" {
			continue
		}
		p := f.Pods[key]
		if p == nil {
			p = &Pod{Key: key, held: map[int64]float64{}}
			f.Pods[key] = p
			steps[key] = map[string]map[int64]float64{}
		}
		res := series.Labels["resource"]
		at := steps[key][res]
		if at == nil {
			at = map[int64]float64{}
			steps[key][res] = at
			p.Allocations = append(p.Allocations, Allocation{Resource: res})
			if m, ok := gpu.ParseMIG(res); ok {
				p.Allocations[len(p.Allocations)-1].MIG = &m
			}
		}
		i := slices.IndexFunc(p.Allocations, func(a Allocation) bool { return a.Resource == res })
		a := &p.Allocations[i]
		for _, pt := range series.Points {
			if pt.V <= 0 || isNaN(pt.V) {
				continue
			}
			a.Hours += pt.V * stepHours
			at[pt.T] += pt.V
			if at[pt.T] > a.Count {
				a.Count = at[pt.T]
			}
			if _, seen := p.held[pt.T]; !seen {
				p.RunningHours += stepHours
			}
			p.held[pt.T] += pt.V
			ts := time.UnixMilli(pt.T).UTC()
			if p.FirstSeen.IsZero() || ts.Before(p.FirstSeen) {
				p.FirstSeen = ts
			}
			// The pod is on the node it was last seen on.
			if n := series.Labels["node"]; n != "" && (p.Node == "" || ts.After(p.LastSeen)) {
				p.Node = n
			}
			if ts.After(p.LastSeen) {
				p.LastSeen = ts
			}
		}
	}
	for _, series := range requests {
		p := f.Pods[PodKey{series.Labels["namespace"], series.Labels["pod"]}]
		n := series.Labels["node"]
		if p == nil || n == "" || n == p.Node {
			continue
		}
		for _, pt := range series.Points {
			if pt.V > 0 && !isNaN(pt.V) {
				if p.before == nil {
					p.before = map[int64]string{}
				}
				p.before[pt.T] = n
			}
		}
	}
	for key, p := range f.Pods {
		p.whole = steps[key][wholeGPU]
		p.Allocations = slices.DeleteFunc(p.Allocations, func(a Allocation) bool { return a.Hours <= 0 })
		if len(p.Allocations) == 0 {
			delete(f.Pods, key)
			continue
		}
		sort.Slice(p.Allocations, func(i, j int) bool { return p.Allocations[i].Resource < p.Allocations[j].Resource })
		p.Claims = claimNames[key]
	}
	if len(requests) == 0 {
		f.note("no GPU requests from kube-state-metrics: without them gpucost cannot tell which pods held GPUs")
	}

	for _, series := range s.Range["node_gpu_allocatable"] {
		name := series.Labels["node"]
		if name == "" {
			continue
		}
		n := f.Nodes[name]
		if n == nil {
			n = &Node{Name: name, Offered: map[string]float64{}, OfferedHours: map[string]float64{}, whole: map[int64]float64{}, slots: map[int64]float64{}}
			f.Nodes[name] = n
		}
		res := series.Labels["resource"]
		for _, pt := range series.Points {
			if pt.V <= 0 || isNaN(pt.V) {
				continue
			}
			if res == wholeGPU {
				n.whole[pt.T] = pt.V
			}
			n.slots[pt.T] += pt.V
			n.OfferedHours[res] += pt.V * stepHours
			if pt.V > n.Offered[res] {
				n.Offered[res] = pt.V
			}
		}
	}

	waiting := map[PodKey]*Unscheduled{}
	for _, series := range s.Range["pod_gpu_unschedulable"] {
		key := PodKey{series.Labels["namespace"], series.Labels["pod"]}
		if key.Namespace == "" || key.Name == "" || series.Labels["resource"] != wholeGPU {
			continue
		}
		u := waiting[key]
		if u == nil {
			u = &Unscheduled{Key: key, Steps: map[int64]float64{}}
			waiting[key] = u
		}
		for _, pt := range series.Points {
			if pt.V <= 0 || isNaN(pt.V) {
				continue
			}
			if _, seen := u.Steps[pt.T]; !seen {
				u.Hours += stepHours
			}
			u.Steps[pt.T] += pt.V
			if u.Steps[pt.T] > u.GPUs {
				u.GPUs = u.Steps[pt.T]
			}
		}
	}
	for _, u := range waiting {
		if u.Hours > 0 {
			f.Unscheduled = append(f.Unscheduled, u)
		}
	}
	sort.Slice(f.Unscheduled, func(i, j int) bool { return f.Unscheduled[i].Key.String() < f.Unscheduled[j].Key.String() })

	f.resolveWorkloads(s)
	f.attachRestarts(s)
	f.attachReady(s)
	f.attachDCGM(s)
	f.offerDRADevices(s)
	f.attachEngines(s)
	f.describeNodes(s)
	return f
}

// resolveWorkloads names each pod's controller, following a ReplicaSet up to its Deployment.
func (f *Fleet) resolveWorkloads(s *snapshot.Snapshot) {
	rsOwner := map[PodKey]prom.Labels{}
	for _, smp := range s.Instant["replicaset_owner"] {
		rsOwner[PodKey{smp.Labels["namespace"], smp.Labels["replicaset"]}] = smp.Labels
	}
	podOwner := map[PodKey]prom.Labels{}
	for _, smp := range s.Instant["pod_owner"] {
		podOwner[PodKey{smp.Labels["namespace"], smp.Labels["pod"]}] = smp.Labels
	}
	resolve := func(key PodKey) Workload {
		w := Workload{Namespace: key.Namespace, Kind: "Pod", Name: key.Name}
		o, ok := podOwner[key]
		if !ok || o["owner_kind"] == "" || o["owner_kind"] == "<none>" {
			return w
		}
		w.Kind, w.Name = o["owner_kind"], o["owner_name"]
		if o["owner_kind"] == "ReplicaSet" {
			if up, ok := rsOwner[PodKey{key.Namespace, o["owner_name"]}]; ok && up["owner_kind"] != "" && up["owner_kind"] != "<none>" {
				w.Kind, w.Name = up["owner_kind"], up["owner_name"]
			}
		}
		return w
	}
	for key, p := range f.Pods {
		p.Workload = resolve(key)
	}
	for _, u := range f.Unscheduled {
		u.Workload = resolve(u.Key)
	}
}

// wholeGPU is the resource name of a whole GPU, as kube-state-metrics spells it.
const wholeGPU = "nvidia_com_gpu"

// FreeGPUs returns, for each node that offered whole GPUs at time t (Unix milliseconds), how many of them no
// running pod had requested. MIG slices are not counted, and a node that hands out MIG devices through Dynamic
// Resource Allocation is left out: its ResourceSlices do not say how many whole GPUs are left.
func (f *Fleet) FreeGPUs(t int64) map[string]float64 {
	free := map[string]float64{}
	for name, n := range f.Nodes {
		if v, ok := n.whole[t]; ok && !n.draMIG {
			free[name] = v
		}
	}
	for _, p := range f.Pods {
		if v := p.whole[t]; v > 0 {
			if _, ok := free[p.NodeAt(t)]; ok {
				free[p.NodeAt(t)] -= v
			}
		}
	}
	for name, v := range free {
		if v < 0 {
			free[name] = 0
		}
	}
	return free
}

// SortedPods returns the pods in a stable order.
func (f *Fleet) SortedPods() []*Pod {
	out := make([]*Pod, 0, len(f.Pods))
	for _, p := range f.Pods {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key.String() < out[j].Key.String() })
	return out
}

// SortedNodes returns the nodes in name order.
func (f *Fleet) SortedNodes() []*Node {
	out := make([]*Node, 0, len(f.Nodes))
	for _, n := range f.Nodes {
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (f *Fleet) note(format string, args ...any) {
	f.Notes = append(f.Notes, fmt.Sprintf(format, args...))
}

func isNaN(v float64) bool { return v != v }

// finite reports whether v is a number: not NaN and not an infinity.
func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }
