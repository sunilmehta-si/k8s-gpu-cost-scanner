package fleet

import (
	"strconv"
	"strings"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/gpu"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
)

// describeNodes names each node's GPU product and instance type. The DCGM exporter's modelName is preferred, as
// it comes from the GPU itself; then the node labels GPU Feature Discovery, GKE and Karpenter set, when
// kube-state-metrics is allowed to export them; then OpenCost's instance type.
func (f *Fleet) describeNodes(s *snapshot.Snapshot) {
	node := func(name string) *Node {
		n := f.Nodes[name]
		if n == nil {
			n = &Node{Name: name, Offered: map[string]float64{}, OfferedHours: map[string]float64{}, whole: map[int64]float64{}}
			f.Nodes[name] = n
		}
		return n
	}
	for _, p := range f.Pods {
		for name := range p.NodeShares() {
			if name != "" {
				node(name)
			}
		}
	}
	for _, g := range f.GPUs {
		if g.Node != "" && g.Product != gpu.Unknown && g.Product != "" {
			n := node(g.Node)
			if n.Product == "" {
				n.Product = g.Product
			}
		}
	}
	for _, smp := range s.Instant["node_labels"] {
		name := smp.Labels["node"]
		if name == "" {
			continue
		}
		n, ok := f.Nodes[name]
		if !ok {
			continue
		}
		if n.Product == "" {
			for _, l := range []string{"label_nvidia_com_gpu_product", "label_cloud_google_com_gke_accelerator", "label_karpenter_k8s_aws_instance_gpu_name"} {
				if v := smp.Labels[l]; v != "" {
					n.Product = gpu.Normalize(v)
					break
				}
			}
		}
		if n.InstanceType == "" {
			n.InstanceType = smp.Labels["label_node_kubernetes_io_instance_type"]
		}
		// A node whose labels changed in the window has a sample for each set of them: a node that joined in it was
		// first without the sharing labels GPU Feature Discovery adds. The set that says the GPUs are shared counts.
		if share := slotShare(smp.Labels, n.Offered["nvidia_com_gpu"]); n.SlotShare <= 0 || share < n.SlotShare {
			n.SlotShare = share
		}
		if n.Pool == "" {
			n.Pool = poolOf(smp.Labels)
		}
		if n.Capacity == "" {
			n.Capacity = capacityOf(smp.Labels)
		}
	}
	for _, smp := range s.Instant["opencost_gpu_hourly"] {
		if n, ok := f.Nodes[smp.Labels["node"]]; ok && n.InstanceType == "" {
			n.InstanceType = smp.Labels["instance_type"]
		}
	}
	for _, n := range f.Nodes {
		if n.Product == "" {
			n.Product = gpu.Unknown
		}
		if n.SlotShare <= 0 {
			n.SlotShare = 1
		}
	}
}

// slotShare reads GPU Feature Discovery's labels: with time-slicing or MPS, each physical GPU is advertised as
// several nvidia.com/gpu replicas. The physical count over the allocatable slots is the share of a GPU one slot
// is; without the count, one over the replicas. Without a sharing strategy, a slot is a whole GPU.
//
// Under the device plugin's single MIG strategy a node's slices of one profile are advertised as nvidia.com/gpu too,
// and only the product label ("NVIDIA-A100-SXM4-40GB-MIG-1g.5gb") says so: a slot is then the slice's share.
func slotShare(l map[string]string, slots float64) float64 {
	share := replicaShare(l, slots)
	product := l["label_nvidia_com_gpu_product"]
	// With time-slicing on, GPU Feature Discovery adds -SHARED to the product.
	if m, ok := gpu.ParseMIG(strings.TrimSuffix(product, "-SHARED")); ok {
		slice, _ := m.Share(gpu.Normalize(product))
		share *= slice
	}
	return share
}

func replicaShare(l map[string]string, slots float64) float64 {
	switch l["label_nvidia_com_gpu_sharing_strategy"] {
	case "time-slicing", "mps":
	default:
		return 1
	}
	if count, err := strconv.ParseFloat(l["label_nvidia_com_gpu_count"], 64); err == nil && count > 0 && slots > count {
		return count / slots
	}
	if r, err := strconv.ParseFloat(l["label_nvidia_com_gpu_replicas"], 64); err == nil && r > 1 {
		return 1 / r
	}
	return 1
}

// Product is the GPU product of the node the pod ran on.
func (f *Fleet) Product(p *Pod) gpu.Product {
	if n, ok := f.Nodes[p.Node]; ok {
		return n.Product
	}
	return gpu.Unknown
}

// GPUEquivalents is the pod's GPU-hours with each MIG slice-hour counted as its share of a whole GPU, the unit
// prices and waste are counted in. The second result is false when a slice's share had to be assumed.
func (f *Fleet) GPUEquivalents(p *Pod) (float64, bool) {
	total, exact := 0.0, true
	for _, a := range p.Allocations {
		if a.MIG == nil {
			total += a.Hours * f.slotShare(p.Node)
			continue
		}
		share, ok := a.MIG.Share(f.Product(p))
		exact = exact && ok
		total += a.Hours * share
	}
	return total, exact
}

// OfferedGPUHours is the GPU-hours a node made allocatable, MIG slices counted as their share of a GPU.
func (f *Fleet) OfferedGPUHours(n *Node) float64 {
	total := 0.0
	for _, res := range sortedKeys(n.OfferedHours) {
		h := n.OfferedHours[res]
		if m, ok := gpu.ParseMIG(res); ok {
			share, _ := m.Share(n.Product)
			total += h * share
			continue
		}
		total += h * f.slotShare(n.Name)
	}
	return total
}

// OfferedGPUs is the most GPUs a node made allocatable at once, MIG slices and shared slots counted as their share
// of a GPU.
func (f *Fleet) OfferedGPUs(n *Node) float64 {
	total := 0.0
	for _, res := range sortedKeys(n.Offered) {
		most := n.Offered[res]
		if m, ok := gpu.ParseMIG(res); ok {
			share, _ := m.Share(n.Product)
			total += most * share
			continue
		}
		total += most * f.slotShare(n.Name)
	}
	return total
}

func (f *Fleet) slotShare(node string) float64 {
	if n, ok := f.Nodes[node]; ok && n.SlotShare > 0 {
		return n.SlotShare
	}
	return 1
}

// poolOf reads a node's pool from its labels. Karpenter's NodePool comes first: a node it launched is in no
// managed node group. Then GKE's node pool, EKS's managed node group, and AKS's agent pool under its current and
// its older label.
func poolOf(l map[string]string) string {
	for _, k := range []string{
		"label_karpenter_sh_nodepool", "label_cloud_google_com_gke_nodepool", "label_eks_amazonaws_com_nodegroup",
		"label_kubernetes_azure_com_agentpool", "label_agentpool",
	} {
		if v := l[k]; v != "" {
			return v
		}
	}
	return ""
}

// capacityOf reads how a node is bought from its labels, in one spelling whatever the cloud's: Karpenter's
// capacity type (spot, on-demand, reserved), EKS's (SPOT, ON_DEMAND, CAPACITY_BLOCK), GKE's marks for Spot and
// preemptible VMs, and AKS's priority (spot, regular). A node with none of them is "": GKE and older AKS label
// only what is not on demand, so their on-demand nodes cannot be told from nodes whose labels are not exported.
func capacityOf(l map[string]string) string {
	for _, k := range []string{"label_karpenter_sh_capacity_type", "label_eks_amazonaws_com_capacity_type"} {
		if v := l[k]; v != "" {
			return strings.ReplaceAll(strings.ToLower(v), "_", "-")
		}
	}
	switch {
	case l["label_cloud_google_com_gke_spot"] == "true":
		return "spot"
	case l["label_cloud_google_com_gke_preemptible"] == "true":
		return "preemptible"
	}
	// GKE labels a node it provisions on demand gke-provisioning=standard, beside spot and the queued and
	// flex-start modes: standard is what EKS, AKS and Karpenter call on-demand, and one pool must read as one.
	switch v := strings.ToLower(l["label_cloud_google_com_gke_provisioning"]); v {
	case "":
	case "standard":
		return "on-demand"
	default:
		return v
	}
	for _, k := range []string{"label_kubernetes_azure_com_priority", "label_kubernetes_azure_com_scalesetpriority"} {
		switch v := strings.ToLower(l[k]); v {
		case "":
		case "regular":
			return "on-demand"
		default:
			return v
		}
	}
	return ""
}
