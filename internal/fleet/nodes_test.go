package fleet

import (
	"testing"
	"time"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/gpu"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
)

func TestDescribeNodes(t *testing.T) {
	s, ts := newSnap(t)
	s.Range["pod_gpu_requests"] = []prom.Series{
		{Labels: prom.Labels{"namespace": "ml", "pod": "a", "node": "dcgm-node", "resource": "nvidia_com_gpu"}, Points: points(ts, 1)},
		{Labels: prom.Labels{"namespace": "ml", "pod": "b", "node": "gke-node", "resource": "nvidia_com_gpu"}, Points: points(ts, 1)},
		{Labels: prom.Labels{"namespace": "ml", "pod": "c", "node": "bare-node", "resource": "nvidia_com_mig_3g_40gb"}, Points: points(ts, 2, 2, 2, 2)},
	}
	s.Range["gpu_activity"] = []prom.Series{
		{Labels: prom.Labels{"UUID": "GPU-1", "Hostname": "dcgm-node", "modelName": "NVIDIA L4"}, Points: points(ts, 0.1)},
	}
	s.Instant["node_labels"] = []prom.Sample{
		{Labels: prom.Labels{"node": "dcgm-node", "label_nvidia_com_gpu_product": "Tesla-T4", "label_node_kubernetes_io_instance_type": "g2-standard-8"}},
		{Labels: prom.Labels{"node": "gke-node", "label_cloud_google_com_gke_accelerator": "nvidia-a100-80gb"}},
	}
	s.Instant["opencost_gpu_hourly"] = []prom.Sample{{Labels: prom.Labels{"node": "gke-node", "instance_type": "a2-ultragpu-1g"}, Value: 5}}
	f := Build(s)
	if n := f.Nodes["dcgm-node"]; n.Product != "l4" || n.InstanceType != "g2-standard-8" {
		t.Errorf("dcgm-node = %+v (the GPU's own name wins over the label)", n)
	}
	if n := f.Nodes["gke-node"]; n.Product != "a100-80gb" || n.InstanceType != "a2-ultragpu-1g" {
		t.Errorf("gke-node = %+v", n)
	}
	if n := f.Nodes["bare-node"]; n.Product != gpu.Unknown {
		t.Errorf("bare-node = %+v", n)
	}
	c := f.Pods[PodKey{"ml", "c"}]
	// Two 3g slices for an hour (four 15-minute steps) on an unknown product: 2 × 1 h × 3/7, share assumed.
	if eq, exact := f.GPUEquivalents(c); !close(eq, 2*1.0*3/7) || exact {
		t.Errorf("GPU equivalents = %v, exact %v", eq, exact)
	}
	f.Nodes["bare-node"].Product = "a30-24gb"
	if eq, exact := f.GPUEquivalents(c); !close(eq, 2*1.0*3/4) || !exact {
		t.Errorf("on an A30: %v, %v", eq, exact)
	}
}

func TestTimeSlicedSlotsCountAsShares(t *testing.T) {
	s, ts := newSnap(t)
	// Two physical GPUs time-sliced into 4 replicas each: 8 allocatable slots.
	s.Range["node_gpu_allocatable"] = []prom.Series{{Labels: prom.Labels{"node": "shared", "resource": "nvidia_com_gpu"}, Points: points(ts, 8, 8, 8, 8, 8)}}
	s.Range["pod_gpu_requests"] = []prom.Series{{Labels: prom.Labels{"namespace": "ml", "pod": "a", "node": "shared", "resource": "nvidia_com_gpu"}, Points: points(ts, 1, 1, 1, 1, 1)}}
	s.Instant["node_labels"] = []prom.Sample{{Labels: prom.Labels{"node": "shared", "label_nvidia_com_gpu_sharing_strategy": "time-slicing", "label_nvidia_com_gpu_count": "2", "label_nvidia_com_gpu_replicas": "4"}}}
	f := Build(s)
	if n := f.Nodes["shared"]; n.SlotShare != 0.25 || !close(f.OfferedGPUHours(n), 2*1.25) {
		t.Errorf("node = %+v, offered %v", n, f.OfferedGPUHours(n))
	}
	// One slot for 1.25 hours is a quarter of a GPU for 1.25 hours.
	if eq, _ := f.GPUEquivalents(f.Pods[PodKey{"ml", "a"}]); !close(eq, 0.3125) {
		t.Errorf("GPU equivalents = %v", eq)
	}
	// Without the count, the replicas label alone gives the share; without a strategy, nothing is shared.
	if got := slotShare(map[string]string{"label_nvidia_com_gpu_sharing_strategy": "mps", "label_nvidia_com_gpu_replicas": "10"}, 0); got != 0.1 {
		t.Errorf("mps with 10 replicas = %v", got)
	}
	if got := slotShare(map[string]string{"label_nvidia_com_gpu_replicas": "4"}, 8); got != 1 {
		t.Errorf("no strategy = %v", got)
	}
}

func TestOfferedGPUHours(t *testing.T) {
	f := &Fleet{}
	n := &Node{Product: "a100-80gb", OfferedHours: map[string]float64{"nvidia_com_gpu": 10, "nvidia_com_mig_1g_10gb": 7}}
	if got := f.OfferedGPUHours(n); !close(got, 11) {
		t.Errorf("offered = %v, want 11", got)
	}
}

// A MIG profile with media extensions is a slice like the profile without them: 1g.10gb+me is the device
// plugin's nvidia.com/mig-1g.10gb.me, and seven of its slice-hours on an A100 are one GPU-hour, not seven.
func TestMediaExtensionSlicesAreSlices(t *testing.T) {
	f := &Fleet{}
	n := &Node{Product: "a100-80gb", OfferedHours: map[string]float64{"nvidia_com_mig_1g_10gb_me": 7}}
	if got := f.OfferedGPUHours(n); !close(got, 1) {
		t.Errorf("offered = %v GPU-hours, want 1", got)
	}
}

// A node with the mixed MIG strategy offers each profile as its own resource, and a whole GPU beside them. Its
// GPU-hours are a sum over those resources, each a share of a GPU that no float holds exactly, and its slots a
// sum over the steps: added up over a map they differed in their last digits from one call to the next.
func TestMixedMIGNodeAddsUpTheSameEveryRun(t *testing.T) {
	w, err := snapshot.PlanWindow(4*time.Hour, 5*time.Minute, time.Date(2026, 11, 12, 4, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	s := snapshot.New("test", "synthetic", w)
	for k, res := range []string{"nvidia_com_mig_1g_10gb", "nvidia_com_mig_2g_20gb", "nvidia_com_mig_3g_40gb", "nvidia_com_gpu"} {
		var pts []prom.Point
		for i, at := 0, w.Start; !at.After(w.End); i, at = i+1, at.Add(5*time.Minute) {
			// The device plugin re-advertises as GPUs are repartitioned: one to three of each, changing.
			pts = append(pts, prom.Point{T: at.UnixMilli(), V: float64(1 + (i+k)%3)})
		}
		s.Range["node_gpu_allocatable"] = append(s.Range["node_gpu_allocatable"], prom.Series{Labels: prom.Labels{"node": "mig", "resource": res}, Points: pts})
	}
	s.Instant["node_labels"] = []prom.Sample{{Labels: prom.Labels{"node": "mig", "label_nvidia_com_gpu_product": "NVIDIA-A100-SXM4-80GB"}, Value: 1}}
	f := Build(s)
	n := f.Nodes["mig"]
	hours, most, first := f.OfferedGPUHours(n), f.OfferedGPUs(n), f.Timeline(nil)[0].Offered
	for i := 0; i < 200; i++ {
		if got := f.OfferedGPUHours(n); got != hours {
			t.Fatalf("call %d: offered GPU-hours %v, the first call gave %v", i+2, got, hours)
		}
		if got := f.OfferedGPUs(n); got != most {
			t.Fatalf("call %d: offered GPUs %v, the first call gave %v", i+2, got, most)
		}
		if got := f.Timeline(nil)[0].Offered; got != first {
			t.Fatalf("call %d: GPUs offered at the first step %v, the first call gave %v", i+2, got, first)
		}
	}
}

// The labels each cloud and Karpenter put on a node, as kube-state-metrics spells them, read into one pool name
// and one spelling of how the node is bought.
func TestPoolAndCapacityFromNodeLabels(t *testing.T) {
	for _, c := range []struct {
		name           string
		labels         map[string]string
		pool, capacity string
	}{
		{"Karpenter spot", map[string]string{"label_karpenter_sh_nodepool": "gpu-spot", "label_karpenter_sh_capacity_type": "spot"}, "gpu-spot", "spot"},
		{"Karpenter on demand", map[string]string{"label_karpenter_sh_nodepool": "gpu", "label_karpenter_sh_capacity_type": "on-demand"}, "gpu", "on-demand"},
		{"Karpenter reserved", map[string]string{"label_karpenter_sh_nodepool": "gpu", "label_karpenter_sh_capacity_type": "reserved"}, "gpu", "reserved"},
		// eks.amazonaws.com/capacityType, snake-cased by kube-state-metrics, with EKS's upper-case values.
		{"EKS managed node group", map[string]string{"label_eks_amazonaws_com_nodegroup": "a100-ng", "label_eks_amazonaws_com_capacity_type": "ON_DEMAND"}, "a100-ng", "on-demand"},
		{"EKS spot", map[string]string{"label_eks_amazonaws_com_nodegroup": "l4-ng", "label_eks_amazonaws_com_capacity_type": "SPOT"}, "l4-ng", "spot"},
		{"EKS capacity block", map[string]string{"label_eks_amazonaws_com_nodegroup": "h100-ng", "label_eks_amazonaws_com_capacity_type": "CAPACITY_BLOCK"}, "h100-ng", "capacity-block"},
		{"GKE Spot", map[string]string{"label_cloud_google_com_gke_nodepool": "l4-pool", "label_cloud_google_com_gke_spot": "true", "label_cloud_google_com_gke_provisioning": "spot"}, "l4-pool", "spot"},
		{"GKE preemptible", map[string]string{"label_cloud_google_com_gke_nodepool": "t4-pool", "label_cloud_google_com_gke_preemptible": "true"}, "t4-pool", "preemptible"},
		{"GKE provisioning alone", map[string]string{"label_cloud_google_com_gke_nodepool": "p", "label_cloud_google_com_gke_provisioning": "spot"}, "p", "spot"},
		// GKE's provisioning label says standard for on demand; a node without it says nothing.
		{"GKE on demand", map[string]string{"label_cloud_google_com_gke_nodepool": "a100-pool", "label_cloud_google_com_gke_provisioning": "standard"}, "a100-pool", "on-demand"},
		{"GKE without the provisioning label", map[string]string{"label_cloud_google_com_gke_nodepool": "a100-pool"}, "a100-pool", ""},
		{"AKS spot", map[string]string{"label_kubernetes_azure_com_agentpool": "gpuspot", "label_kubernetes_azure_com_priority": "spot"}, "gpuspot", "spot"},
		{"AKS regular", map[string]string{"label_kubernetes_azure_com_agentpool": "gpunp", "label_kubernetes_azure_com_priority": "regular"}, "gpunp", "on-demand"},
		{"AKS older labels", map[string]string{"label_agentpool": "gpuold", "label_kubernetes_azure_com_scalesetpriority": "spot"}, "gpuold", "spot"},
		// A node Karpenter launched on EKS: its NodePool, and Karpenter's word for the capacity.
		{"Karpenter on EKS", map[string]string{"label_karpenter_sh_nodepool": "inference", "label_karpenter_sh_capacity_type": "spot", "label_eks_amazonaws_com_capacity_type": "ON_DEMAND"}, "inference", "spot"},
		{"no labels", map[string]string{"label_nvidia_com_gpu_product": "NVIDIA-L4"}, "", ""},
	} {
		if got := poolOf(c.labels); got != c.pool {
			t.Errorf("%s: pool %q, want %q", c.name, got, c.pool)
		}
		if got := capacityOf(c.labels); got != c.capacity {
			t.Errorf("%s: capacity %q, want %q", c.name, got, c.capacity)
		}
	}

	s, ts := newSnap(t)
	s.Range["pod_gpu_requests"] = []prom.Series{
		{Labels: prom.Labels{"namespace": "ml", "pod": "a", "node": "n1", "resource": "nvidia_com_gpu"}, Points: points(ts, 1)},
		{Labels: prom.Labels{"namespace": "ml", "pod": "b", "node": "n2", "resource": "nvidia_com_gpu"}, Points: points(ts, 1)},
	}
	s.Instant["node_labels"] = []prom.Sample{
		{Labels: prom.Labels{"node": "n1", "label_eks_amazonaws_com_nodegroup": "l4-ng", "label_eks_amazonaws_com_capacity_type": "SPOT"}},
	}
	f := Build(s)
	if n := f.Nodes["n1"]; n.Pool != "l4-ng" || n.Capacity != "spot" {
		t.Errorf("n1 = %+v", n)
	}
	if n := f.Nodes["n2"]; n.Pool != "" || n.Capacity != "" {
		t.Errorf("n2 = %+v", n)
	}
}

// A node that joined in the window has two sets of labels in it: those it registered with, and those GPU Feature
// Discovery added a minute later. Its GPUs are time-sliced whichever of the two the server returns last.
func TestSlotShareOfANodeLabelledWithinTheWindow(t *testing.T) {
	first := prom.Sample{Labels: prom.Labels{"node": "n1", "label_node_kubernetes_io_instance_type": "g5.xlarge"}, Value: 1}
	then := prom.Sample{Labels: prom.Labels{"node": "n1", "label_node_kubernetes_io_instance_type": "g5.xlarge",
		"label_nvidia_com_gpu_sharing_strategy": "time-slicing", "label_nvidia_com_gpu_count": "1", "label_nvidia_com_gpu_replicas": "4"}, Value: 1}
	for name, labels := range map[string][]prom.Sample{"labelled last": {first, then}, "labelled first": {then, first}} {
		s, ts := newSnap(t)
		s.Range["node_gpu_allocatable"] = []prom.Series{
			{Labels: prom.Labels{"node": "n1", "resource": "nvidia_com_gpu"}, Points: points(ts, 4, 4, 4, 4, 4)},
		}
		s.Instant["node_labels"] = labels
		f := Build(s)
		if n := f.Nodes["n1"]; n.SlotShare != 0.25 || !close(f.OfferedGPUHours(n), 1.25) {
			t.Errorf("%s: a slot is %v of a GPU and the node offered %v GPU-hours, want 0.25 and 1.25", name, n.SlotShare, f.OfferedGPUHours(n))
		}
	}
}

// With the device plugin's single MIG strategy every GPU of a node is cut into slices of one profile, handed out as
// nvidia.com/gpu; only the node's product label says what they are. Seven 1g.5gb slices are one A100, not seven.
func TestSingleStrategyMIGSlicesCountAsShares(t *testing.T) {
	for product, want := range map[string]float64{
		"NVIDIA-A100-SXM4-40GB-MIG-1g.5gb": 1.25,
		"NVIDIA-A30-MIG-2g.12gb":           7 * 1.25 / 2,
		"NVIDIA-A100-SXM4-40GB":            7 * 1.25,
	} {
		s, ts := newSnap(t)
		s.Range["node_gpu_allocatable"] = []prom.Series{
			{Labels: prom.Labels{"node": "n1", "resource": "nvidia_com_gpu"}, Points: points(ts, 7, 7, 7, 7, 7)},
		}
		s.Range["pod_gpu_requests"] = []prom.Series{
			{Labels: prom.Labels{"namespace": "ml", "pod": "a", "node": "n1", "resource": "nvidia_com_gpu"}, Points: points(ts, 1, 1, 1, 1, 1)},
		}
		s.Instant["node_labels"] = []prom.Sample{{Labels: prom.Labels{"node": "n1", "label_nvidia_com_gpu_product": product}, Value: 1}}
		f := Build(s)
		if got := f.OfferedGPUHours(f.Nodes["n1"]); !close(got, want) {
			t.Errorf("%s: offered %v GPU-hours, want %v", product, got, want)
		}
		if got, _ := f.GPUEquivalents(f.Pods[PodKey{"ml", "a"}]); !close(got, want/7) {
			t.Errorf("%s: the pod's slice is %v GPU-hours, want %v", product, got, want/7)
		}
	}
}
