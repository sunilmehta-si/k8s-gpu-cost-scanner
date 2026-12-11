package analyze

import "sort"

// NodeUse is one node's GPUs over the window: what it offered, what pods requested of it, and how busy that was.
// It is the view for packing pods onto fewer nodes.
type NodeUse struct {
	Node string `json:"node"`
	// GPU is the node's GPU product, as prices are keyed; InstanceType the cloud instance type, when known.
	GPU          string `json:"gpu"`
	InstanceType string `json:"instance_type,omitempty"`
	// GPUs is the most whole-GPU equivalents the node offered at once.
	GPUs float64 `json:"gpus"`
	// Pods is how many pods held GPUs on the node at some time, whatever namespaces the scan is limited to.
	Pods int `json:"pods"`
	// OfferedGPUHours and RequestedGPUHours count MIG slices and shared slots as their share of a GPU.
	OfferedGPUHours   float64 `json:"offered_gpu_hours"`
	RequestedGPUHours float64 `json:"requested_gpu_hours"`
	// Activity is the average activity of the requested GPUs the exporter measured, over MeasuredGPUHours.
	Activity         float64 `json:"activity"`
	Measured         bool    `json:"measured"`
	MeasuredGPUHours float64 `json:"measured_gpu_hours"`
	// Cost is the price of every GPU-hour the node offered, requested or not.
	Cost   float64 `json:"cost"`
	Priced bool    `json:"priced"`
	// WasteGPUHours are the node's GPU-hours the findings counted as waste: its pods' and its unrequested GPUs'.
	WasteGPUHours float64 `json:"waste_gpu_hours"`
}

// nodes lays the fleet out node by node, the node with the most unrequested GPU-hours first.
func (a *analysis) nodes() []NodeUse {
	by := map[string]*NodeUse{}
	for _, n := range a.f.SortedNodes() {
		u := &NodeUse{Node: n.Name, GPU: string(n.Product), InstanceType: n.InstanceType, GPUs: a.f.OfferedGPUs(n), OfferedGPUHours: a.f.OfferedGPUHours(n)}
		u.Cost, u.Priced = a.cost(n.Name, u.OfferedGPUHours)
		by[n.Name] = u
	}
	measured, active := map[string]float64{}, map[string]float64{}
	// Every pod counts on its node: a node's GPUs are shared by all namespaces.
	for _, p := range a.f.SortedPods() {
		u := by[p.Node]
		if u == nil {
			continue
		}
		eq, _ := a.f.GPUEquivalents(p)
		u.Pods++
		u.RequestedGPUHours += eq
		if p.Usage.Activity.Measured() {
			m := eq * p.Usage.Coverage
			measured[p.Node] += m
			active[p.Node] += m * p.Usage.Activity.Avg
		}
		u.WasteGPUHours += a.claimed[p.Key]
	}
	for _, fd := range a.findings {
		if fd.Rule == "GPU004" {
			if u := by[fd.Node]; u != nil {
				u.WasteGPUHours += fd.WasteGPUHours
			}
		}
	}
	out := make([]NodeUse, 0, len(by))
	for name, u := range by {
		if measured[name] > 0 {
			u.Activity, u.Measured, u.MeasuredGPUHours = active[name]/measured[name], true, measured[name]
		}
		out = append(out, *u)
	}
	sort.Slice(out, func(i, j int) bool {
		fi, fj := out[i].OfferedGPUHours-out[i].RequestedGPUHours, out[j].OfferedGPUHours-out[j].RequestedGPUHours
		if fi != fj {
			return fi > fj
		}
		return out[i].Node < out[j].Node
	})
	return out
}

// GPUModelUse is the fleet's GPUs of one product: the view for deciding which kind of GPU to buy fewer of.
type GPUModelUse struct {
	// GPU is the product, as prices are keyed; "unknown" for nodes no source named a product for.
	GPU   string  `json:"gpu"`
	Nodes int     `json:"nodes"`
	GPUs  float64 `json:"gpus"`
	// OfferedGPUHours, RequestedGPUHours and WasteGPUHours are the sums over the product's nodes.
	OfferedGPUHours   float64 `json:"offered_gpu_hours"`
	RequestedGPUHours float64 `json:"requested_gpu_hours"`
	Activity          float64 `json:"activity"`
	Measured          bool    `json:"measured"`
	Cost              float64 `json:"cost"`
	Priced            bool    `json:"priced"`
	WasteGPUHours     float64 `json:"waste_gpu_hours"`
}

// gpuModels adds the nodes up by GPU product, the product with the most GPU-hours offered first.
func gpuModels(nodes []NodeUse) []GPUModelUse {
	by := map[string]*GPUModelUse{}
	measured, active := map[string]float64{}, map[string]float64{}
	for _, n := range nodes {
		m := by[n.GPU]
		if m == nil {
			m = &GPUModelUse{GPU: n.GPU, Priced: true}
			by[n.GPU] = m
		}
		m.Nodes++
		m.GPUs += n.GPUs
		m.OfferedGPUHours += n.OfferedGPUHours
		m.RequestedGPUHours += n.RequestedGPUHours
		m.WasteGPUHours += n.WasteGPUHours
		m.Cost += n.Cost
		m.Priced = m.Priced && n.Priced
		measured[n.GPU] += n.MeasuredGPUHours
		active[n.GPU] += n.MeasuredGPUHours * n.Activity
	}
	out := make([]GPUModelUse, 0, len(by))
	for name, m := range by {
		if measured[name] > 0 {
			m.Activity, m.Measured = active[name]/measured[name], true
		}
		out = append(out, *m)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].OfferedGPUHours != out[j].OfferedGPUHours {
			return out[i].OfferedGPUHours > out[j].OfferedGPUHours
		}
		return out[i].GPU < out[j].GPU
	})
	return out
}
