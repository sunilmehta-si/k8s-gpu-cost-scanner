// Package signals is the catalogue of everything gpucost asks Prometheus for, and the PromQL for each.
//
// Each signal has variants for the metric names different versions export. The DCGM exporter renamed its
// fields and changed their units in 4.9.0 (DCGM_FI_PROF_GR_ENGINE_ACTIVE became
// DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO, DCGM_FI_DEV_FB_USED in MiB became DCGM_FI_DEV_FB_USED_BYTES), and vLLM
// renamed vllm:gpu_cache_usage_perc to vllm:kv_cache_usage_perc. The first variant whose metrics the server has
// is used, and every variant returns the same unit, so the analysis never sees the difference.
package signals

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Kind says whether a signal is read as a range series over the window or as one value at its end.
type Kind int

const (
	// Range signals are sampled at every step of the window.
	Range Kind = iota
	// Instant signals are evaluated once, at the window's end, usually over the whole window.
	Instant
)

func (k Kind) String() string {
	if k == Range {
		return "range"
	}
	return "instant"
}

// Variant is one way to compute a signal, usable when the server has every metric in Needs.
type Variant struct {
	Needs []string
	// Query is PromQL with $WINDOW for the window's length and $STEP for the step, both in seconds.
	Query string
}

// Signal is one thing gpucost measures.
type Signal struct {
	Name     string
	Kind     Kind
	Source   string
	Unit     string
	Doc      string
	Variants []Variant
}

// Sources group signals by the exporter that provides them.
const (
	KubeStateMetrics = "kube-state-metrics"
	DCGM             = "dcgm-exporter"
	VLLM             = "vllm"
	SGLang           = "sglang"
	TGI              = "tgi"
	LlamaCpp         = "llamacpp"
	TEI              = "tei"
	Triton           = "triton"
	OpenCost         = "opencost"
)

const gpuResources = `resource=~"nvidia_com_gpu|nvidia_com_mig_.+"`

// claimPods selects the pods that held GPUs through a ResourceClaim at any time in the window, and claimPodsNow
// those that hold some at the step: the pods of Dynamic Resource Allocation, which request no GPU resource and
// so are not among gpuPods.
const (
	claimPods = `(max by (namespace, pod) (label_replace(max_over_time(kube_resourceclaim_status_reserved_for{consumer_resource="pods"}[$WINDOW]), "pod", "$1", "consumer_name", "(.+)") ` +
		`and on (namespace, resourceclaim) max_over_time(kube_resourceclaim_status_allocation_device_info{` + draHeld + `}[$WINDOW])))`
	claimPodsNow = `(max by (namespace, pod) (label_replace(kube_resourceclaim_status_reserved_for{consumer_resource="pods"}, "pod", "$1", "consumer_name", "(.+)") ` +
		`and on (namespace, resourceclaim) kube_resourceclaim_status_allocation_device_info{` + draHeld + `}))`
)

// claimMetrics are the metrics claimPods needs.
var claimMetrics = []string{"kube_resourceclaim_status_reserved_for", "kube_resourceclaim_status_allocation_device_info"}

// poolLabels are the node labels that name a node's pool and its kind of capacity, as kube-state-metrics spells
// them: every character outside letters, digits and underscores becomes an underscore, and camelCase becomes
// snake_case, so eks.amazonaws.com/capacityType is label_eks_amazonaws_com_capacity_type.
const poolLabels = `label_karpenter_sh_nodepool, label_karpenter_sh_capacity_type, ` +
	`label_cloud_google_com_gke_nodepool, label_cloud_google_com_gke_spot, label_cloud_google_com_gke_preemptible, label_cloud_google_com_gke_provisioning, ` +
	`label_eks_amazonaws_com_nodegroup, label_eks_amazonaws_com_capacity_type, ` +
	`label_kubernetes_azure_com_agentpool, label_agentpool, label_kubernetes_azure_com_priority, label_kubernetes_azure_com_scalesetpriority`

// draGPUs selects the devices of NVIDIA's DRA driver for GPUs.
const draGPUs = `driver="gpu.nvidia.com"`

// draHeld selects the GPUs a ResourceClaim holds: not those it has administrative access to. A claim with
// adminAccess, a monitoring agent's, reaches a device another claim already holds and, in the API's words,
// ignores "any resource allocations": it holds nothing, and counting it would split the GPU with its real holder.
const draHeld = draGPUs + `, admin_access!="true"`

// draClaimPods is, at each step, one series for each pair of a ResourceClaim holding GPUs and a running pod it is
// reserved for. kube-state-metrics names the pod in the claim's consumer_name label.
const draClaimPods = `max by (namespace, resourceclaim, pod) (label_replace(kube_resourceclaim_status_reserved_for{consumer_resource="pods"}, "pod", "$1", "consumer_name", "(.+)")) ` +
	`and on (namespace, resourceclaim) kube_resourceclaim_status_allocation_device_info{` + draHeld + `} ` +
	`and on (namespace, pod) (max by (namespace, pod) (kube_pod_status_phase{phase="Running"}) == 1)`

// gpuPods selects the pods that requested GPUs at any time in the window, to keep to them a query over every pod
// of the cluster.
const gpuPods = `(max by (namespace, pod) (max_over_time(kube_pod_container_resource_requests{` + gpuResources + `}[$WINDOW])))`

// Catalog lists every signal. Names are stable: they are the keys of a snapshot.
var Catalog = []Signal{
	{
		Name: "pod_gpu_requests", Kind: Range, Source: KubeStateMetrics, Unit: "GPUs or MIG slices",
		Doc: "GPUs (or MIG slices) each running pod requests, by node and resource. Duplicate kube-state-metrics " +
			"replicas are collapsed before summing the pod's containers.",
		Variants: []Variant{{
			Needs: []string{"kube_pod_container_resource_requests", "kube_pod_status_phase"},
			Query: `sum by (namespace, pod, node, resource) (max by (namespace, pod, container, node, resource) (kube_pod_container_resource_requests{` + gpuResources + `})) * on (namespace, pod) group_left () (max by (namespace, pod) (kube_pod_status_phase{phase="Running"}) == 1)`,
		}},
	},
	{
		Name: "pod_gpu_unschedulable", Kind: Range, Source: KubeStateMetrics, Unit: "GPUs or MIG slices",
		Doc: "GPUs (or MIG slices) requested by pods the scheduler could place on no node. kube-state-metrics " +
			"exports kube_pod_status_unschedulable only while some pod is unschedulable, so the signal is skipped " +
			"on a cluster where none was.",
		Variants: []Variant{{
			Needs: []string{"kube_pod_container_resource_requests", "kube_pod_status_unschedulable"},
			Query: `sum by (namespace, pod, resource) (max by (namespace, pod, container, resource) (kube_pod_container_resource_requests{` + gpuResources + `})) * on (namespace, pod) group_left () (max by (namespace, pod) (kube_pod_status_unschedulable) == 1)`,
		}},
	},
	{
		Name: "pod_ready", Kind: Range, Source: KubeStateMetrics, Unit: "0 or 1",
		Doc: "Whether each pod that requested GPUs is Ready (1) or not (0): whether it passes its readiness checks. " +
			"A pod that is Running and not Ready keeps its GPUs and is sent no request by a Service.",
		Variants: []Variant{
			{
				Needs: append([]string{"kube_pod_status_ready", "kube_pod_container_resource_requests"}, claimMetrics...),
				Query: `max by (namespace, pod) (kube_pod_status_ready{condition="true"}) and on (namespace, pod) (max by (namespace, pod) (kube_pod_container_resource_requests{` + gpuResources + `}) or ` + claimPodsNow + `)`,
			},
			{
				Needs: []string{"kube_pod_status_ready", "kube_pod_container_resource_requests"},
				Query: `max by (namespace, pod) (kube_pod_status_ready{condition="true"}) and on (namespace, pod) (max by (namespace, pod) (kube_pod_container_resource_requests{` + gpuResources + `}))`,
			},
		},
	},
	{
		Name: "pod_restarts", Kind: Instant, Source: KubeStateMetrics, Unit: "restarts",
		Doc: "How many times the containers of each pod that requested GPUs restarted in the window. Only pods " +
			"with a restart are returned.",
		Variants: []Variant{
			{
				// On a cluster with ResourceClaims, the pods that hold GPUs through one count too.
				Needs: append([]string{"kube_pod_container_status_restarts_total", "kube_pod_container_resource_requests"}, claimMetrics...),
				Query: `(sum by (namespace, pod) (max by (namespace, pod, container) (increase(kube_pod_container_status_restarts_total[$WINDOW]))) > 0.5) and on (namespace, pod) (` + gpuPods + ` or ` + claimPods + `)`,
			},
			{
				Needs: []string{"kube_pod_container_status_restarts_total", "kube_pod_container_resource_requests"},
				Query: `(sum by (namespace, pod) (max by (namespace, pod, container) (increase(kube_pod_container_status_restarts_total[$WINDOW]))) > 0.5) and on (namespace, pod) ` + gpuPods,
			},
		},
	},
	{
		Name: "pod_last_terminated", Kind: Instant, Source: KubeStateMetrics,
		Doc: "Why a container of each pod that requested GPUs last terminated, such as OOMKilled or Error. " +
			"kube-state-metrics marks the metric experimental and exports it only for containers that have " +
			"terminated, so the signal is skipped on a cluster where none has.",
		Variants: []Variant{
			{
				Needs: append([]string{"kube_pod_container_status_last_terminated_reason", "kube_pod_container_resource_requests"}, claimMetrics...),
				Query: `max by (namespace, pod, reason) (last_over_time(kube_pod_container_status_last_terminated_reason[$WINDOW]) == 1) and on (namespace, pod) (` + gpuPods + ` or ` + claimPods + `)`,
			},
			{
				Needs: []string{"kube_pod_container_status_last_terminated_reason", "kube_pod_container_resource_requests"},
				Query: `max by (namespace, pod, reason) (last_over_time(kube_pod_container_status_last_terminated_reason[$WINDOW]) == 1) and on (namespace, pod) ` + gpuPods,
			},
		},
	},
	{
		Name: "node_gpu_allocatable", Kind: Range, Source: KubeStateMetrics, Unit: "GPUs or MIG slices",
		Doc: "GPUs (or MIG slices) each node offers to pods.",
		Variants: []Variant{{
			Needs: []string{"kube_node_status_allocatable"},
			Query: `max by (node, resource) (kube_node_status_allocatable{` + gpuResources + `})`,
		}},
	},
	{
		Name: "dra_claim_devices", Kind: Range, Source: KubeStateMetrics, Unit: "1 per device",
		Doc: "The GPUs and MIG devices each ResourceClaim holds, for clusters that hand out GPUs through Dynamic " +
			"Resource Allocation: one series for each device NVIDIA's DRA driver (gpu.nvidia.com) allocated, with " +
			"its pool, which that driver names after the node, and its device name; not the devices a claim has " +
			"administrative access to, which it does not hold. kube-state-metrics exports " +
			"ResourceClaims from 2.21.0, and only when resourceclaims is added to its --resources.",
		Variants: []Variant{{
			Needs: []string{"kube_resourceclaim_status_allocation_device_info"},
			Query: `max by (namespace, resourceclaim, pool, device, share_id) (kube_resourceclaim_status_allocation_device_info{` + draHeld + `})`,
		}},
	},
	{
		Name: "dra_claim_pods", Kind: Range, Source: KubeStateMetrics, Unit: "1 per pod",
		Doc: "The running pods each ResourceClaim that holds GPUs is reserved for, with the pod's node. A claim " +
			"reserved for several pods is shared by them. The claim's status names its pods whether the pod " +
			"refers to the claim or asked for nvidia.com/gpu and had it met through DRA.",
		Variants: []Variant{
			{
				Needs: []string{"kube_resourceclaim_status_reserved_for", "kube_resourceclaim_status_allocation_device_info", "kube_pod_status_phase", "kube_pod_info"},
				Query: `(` + draClaimPods + `) * on (namespace, pod) group_left (node) max by (namespace, pod, node) (kube_pod_info)`,
			},
			{
				Needs: []string{"kube_resourceclaim_status_reserved_for", "kube_resourceclaim_status_allocation_device_info", "kube_pod_status_phase"},
				Query: draClaimPods,
			},
		},
	},
	{
		Name: "pod_resource_claims", Kind: Instant, Source: KubeStateMetrics, Unit: "claims",
		Doc: "The pods that referred to a ResourceClaim in the window, and to how many. kube-state-metrics exports " +
			"this with its pod metrics, so it is there on a cluster whose ResourceClaims themselves are not " +
			"exported: the scan then says that it cannot see what those pods hold.",
		Variants: []Variant{{
			Needs: []string{"kube_pod_resourceclaim_info"},
			Query: `count by (namespace, pod) (last_over_time(kube_pod_resourceclaim_info[$WINDOW]))`,
		}},
	},
	{
		Name: "node_dra_devices", Kind: Range, Source: KubeStateMetrics, Unit: "devices",
		Doc: "The devices NVIDIA's DRA driver publishes for each node in its ResourceSlices. With dynamic MIG or " +
			"passthrough on, the driver publishes more devices than the node has GPUs, so the count is capped at " +
			"the GPUs the DCGM exporter reports on the node. Needs resourceslices in kube-state-metrics' --resources.",
		Variants: []Variant{{
			Needs: []string{"kube_resourceslice_devices"},
			Query: `sum by (node, pool) (max by (resourceslice, node, pool) (kube_resourceslice_devices{` + draGPUs + `}))`,
		}},
	},
	{
		Name: "pod_owner", Kind: Instant, Source: KubeStateMetrics,
		Doc: "The controller that owns each pod, seen at any time in the window.",
		Variants: []Variant{{
			Needs: []string{"kube_pod_owner"},
			Query: `max by (namespace, pod, owner_kind, owner_name) (last_over_time(kube_pod_owner{owner_is_controller="true"}[$WINDOW]))`,
		}},
	},
	{
		Name: "replicaset_owner", Kind: Instant, Source: KubeStateMetrics,
		Doc: "The Deployment (or other controller) that owns each ReplicaSet, to name a pod's workload.",
		Variants: []Variant{{
			Needs: []string{"kube_replicaset_owner"},
			Query: `max by (namespace, replicaset, owner_kind, owner_name) (last_over_time(kube_replicaset_owner[$WINDOW]))`,
		}},
	},
	{
		Name: "node_labels", Kind: Instant, Source: KubeStateMetrics,
		Doc: "Node labels kube-state-metrics is allowed to export: the GPU product and instance type when the " +
			"DCGM exporter does not name them; GPU Feature Discovery's sharing labels, so a time-sliced GPU's " +
			"replicas count as shares of one GPU; and the labels GKE, EKS, AKS and Karpenter put on a node for its " +
			"node pool and for whether it is spot capacity.",
		Variants: []Variant{{
			Needs: []string{"kube_node_labels"},
			Query: `max by (node, label_nvidia_com_gpu_product, label_cloud_google_com_gke_accelerator, label_node_kubernetes_io_instance_type, label_karpenter_k8s_aws_instance_gpu_name, label_nvidia_com_gpu_count, label_nvidia_com_gpu_replicas, label_nvidia_com_gpu_sharing_strategy, ` +
				poolLabels + `) (last_over_time(kube_node_labels[$WINDOW]))`,
		}},
	},
	{
		Name: "gpu_activity", Kind: Range, Source: DCGM, Unit: "ratio 0-1",
		Doc: "How busy each GPU (or MIG instance) is. The graphics-engine activity profiling field when the " +
			"exporter has it; otherwise the coarser utilization field, which counts any kernel running as busy " +
			"and so reads higher.",
		Variants: []Variant{
			{Needs: []string{"DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO"}, Query: `DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO`},
			{Needs: []string{"DCGM_FI_PROF_GR_ENGINE_ACTIVE"}, Query: `DCGM_FI_PROF_GR_ENGINE_ACTIVE`},
			{Needs: []string{"DCGM_FI_DEV_GPU_UTIL_RATIO"}, Query: `DCGM_FI_DEV_GPU_UTIL_RATIO`},
			{Needs: []string{"DCGM_FI_DEV_GPU_UTIL"}, Query: `DCGM_FI_DEV_GPU_UTIL / 100`},
		},
	},
	{
		Name: "gpu_memory_used_bytes", Kind: Range, Source: DCGM, Unit: "bytes",
		Doc: "GPU memory in use. Note that vLLM and SGLang reserve most of the memory at start, so this shows the reservation, not the model's need.",
		Variants: []Variant{
			{Needs: []string{"DCGM_FI_DEV_FB_USED_BYTES"}, Query: `DCGM_FI_DEV_FB_USED_BYTES`},
			{Needs: []string{"DCGM_FI_DEV_FB_USED"}, Query: `DCGM_FI_DEV_FB_USED * 1048576`},
		},
	},
	{
		Name: "gpu_memory_total_bytes", Kind: Instant, Source: DCGM, Unit: "bytes",
		Doc: "Each GPU's memory capacity.",
		Variants: []Variant{
			{Needs: []string{"DCGM_FI_DEV_FB_CAPACITY_BYTES"}, Query: `max_over_time(DCGM_FI_DEV_FB_CAPACITY_BYTES[$WINDOW])`},
			{Needs: []string{"DCGM_FI_DEV_FB_USED", "DCGM_FI_DEV_FB_FREE"}, Query: `max_over_time((DCGM_FI_DEV_FB_USED + DCGM_FI_DEV_FB_FREE)[$WINDOW:$STEP]) * 1048576`},
		},
	},
	{
		Name: "gpu_power_watts", Kind: Instant, Source: DCGM, Unit: "watts",
		Doc: "Each GPU's average power draw over the window.",
		Variants: []Variant{
			{Needs: []string{"DCGM_FI_DEV_BOARD_POWER_WATTS"}, Query: `avg_over_time(DCGM_FI_DEV_BOARD_POWER_WATTS[$WINDOW])`},
			{Needs: []string{"DCGM_FI_DEV_POWER_USAGE"}, Query: `avg_over_time(DCGM_FI_DEV_POWER_USAGE[$WINDOW])`},
		},
	},
	{
		Name: "vllm_running", Kind: Range, Source: VLLM, Unit: "requests",
		Doc:      "Requests in vLLM's running batch.",
		Variants: []Variant{{Needs: []string{"vllm:num_requests_running"}, Query: `vllm:num_requests_running`}},
	},
	{
		Name: "vllm_waiting", Kind: Range, Source: VLLM, Unit: "requests",
		Doc:      "Requests waiting in vLLM's queue.",
		Variants: []Variant{{Needs: []string{"vllm:num_requests_waiting"}, Query: `vllm:num_requests_waiting`}},
	},
	{
		Name: "vllm_kv_usage", Kind: Range, Source: VLLM, Unit: "ratio 0-1",
		Doc: "Share of vLLM's KV cache in use.",
		Variants: []Variant{
			{Needs: []string{"vllm:kv_cache_usage_perc"}, Query: `vllm:kv_cache_usage_perc`},
			{Needs: []string{"vllm:gpu_cache_usage_perc"}, Query: `vllm:gpu_cache_usage_perc`},
		},
	},
	{
		Name: "vllm_awake", Kind: Range, Source: VLLM, Unit: "0 or 1",
		Doc:      "Whether the vLLM engine is awake (1) or in sleep mode (0).",
		Variants: []Variant{{Needs: []string{"vllm:engine_sleep_state"}, Query: `vllm:engine_sleep_state{sleep_state="awake"}`}},
	},
	{
		Name: "vllm_generation_tokens", Kind: Instant, Source: VLLM, Unit: "tokens",
		Doc:      "Output tokens vLLM generated in the window.",
		Variants: []Variant{{Needs: []string{"vllm:generation_tokens_total"}, Query: `increase(vllm:generation_tokens_total[$WINDOW])`}},
	},
	{
		Name: "vllm_prompt_tokens", Kind: Instant, Source: VLLM, Unit: "tokens",
		Doc:      "Prompt tokens vLLM processed in the window.",
		Variants: []Variant{{Needs: []string{"vllm:prompt_tokens_total"}, Query: `increase(vllm:prompt_tokens_total[$WINDOW])`}},
	},
	{
		Name: "vllm_requests", Kind: Instant, Source: VLLM, Unit: "requests",
		Doc:      "Requests vLLM finished in the window, for any reason.",
		Variants: []Variant{{Needs: []string{"vllm:request_success_total"}, Query: `sum without (finished_reason) (increase(vllm:request_success_total[$WINDOW]))`}},
	},
	{
		Name: "vllm_finished", Kind: Range, Source: VLLM, Unit: "requests",
		Doc: "Requests vLLM finished in each step. A gauge sampled once a step can miss a request that came and " +
			"went between two samples; this counter cannot, so a step counts as idle only when both say so.",
		Variants: []Variant{{Needs: []string{"vllm:request_success_total"}, Query: `sum without (finished_reason) (increase(vllm:request_success_total[$STEP]))`}},
	},
	{
		Name: "sglang_running", Kind: Range, Source: SGLang, Unit: "requests",
		Doc:      "Requests SGLang is running.",
		Variants: []Variant{{Needs: []string{"sglang:num_running_reqs"}, Query: `sglang:num_running_reqs`}},
	},
	{
		Name: "sglang_waiting", Kind: Range, Source: SGLang, Unit: "requests",
		Doc:      "Requests waiting in SGLang's queue.",
		Variants: []Variant{{Needs: []string{"sglang:num_queue_reqs"}, Query: `sglang:num_queue_reqs`}},
	},
	{
		Name: "sglang_kv_usage", Kind: Range, Source: SGLang, Unit: "ratio 0-1",
		Doc:      "Share of SGLang's token (KV) pool in use.",
		Variants: []Variant{{Needs: []string{"sglang:token_usage"}, Query: `sglang:token_usage`}},
	},
	{
		Name: "sglang_generation_tokens", Kind: Instant, Source: SGLang, Unit: "tokens",
		Doc:      "Output tokens SGLang generated in the window.",
		Variants: []Variant{{Needs: []string{"sglang:generation_tokens_total"}, Query: `sum without (is_streaming) (increase(sglang:generation_tokens_total[$WINDOW]))`}},
	},
	{
		Name: "sglang_prompt_tokens", Kind: Instant, Source: SGLang, Unit: "tokens",
		Doc:      "Prompt tokens SGLang processed in the window.",
		Variants: []Variant{{Needs: []string{"sglang:prompt_tokens_total"}, Query: `sum without (is_streaming) (increase(sglang:prompt_tokens_total[$WINDOW]))`}},
	},
	{
		Name: "sglang_requests", Kind: Instant, Source: SGLang, Unit: "requests",
		Doc:      "Requests SGLang finished in the window.",
		Variants: []Variant{{Needs: []string{"sglang:num_requests_total"}, Query: `sum without (is_streaming) (increase(sglang:num_requests_total[$WINDOW]))`}},
	},
	{
		Name: "sglang_finished", Kind: Range, Source: SGLang, Unit: "requests",
		Doc:      "Requests SGLang finished in each step.",
		Variants: []Variant{{Needs: []string{"sglang:num_requests_total"}, Query: `sum without (is_streaming) (increase(sglang:num_requests_total[$STEP]))`}},
	},
	{
		Name: "tgi_running", Kind: Range, Source: TGI, Unit: "requests",
		Doc:      "Requests in the batch Text Generation Inference is generating for.",
		Variants: []Variant{{Needs: []string{"tgi_batch_current_size"}, Query: `tgi_batch_current_size`}},
	},
	{
		Name: "tgi_waiting", Kind: Range, Source: TGI, Unit: "requests",
		Doc:      "Requests waiting in TGI's queue.",
		Variants: []Variant{{Needs: []string{"tgi_queue_size"}, Query: `tgi_queue_size`}},
	},
	{
		Name: "tgi_finished", Kind: Range, Source: TGI, Unit: "requests",
		Doc:      "Requests TGI answered in each step.",
		Variants: []Variant{{Needs: []string{"tgi_request_success"}, Query: `increase(tgi_request_success[$STEP])`}},
	},
	{
		Name: "tgi_generation_tokens", Kind: Instant, Source: TGI, Unit: "tokens",
		Doc:      "Output tokens TGI generated in the window: the sum of its generated-tokens-per-request histogram.",
		Variants: []Variant{{Needs: []string{"tgi_request_generated_tokens_sum"}, Query: `increase(tgi_request_generated_tokens_sum[$WINDOW])`}},
	},
	{
		Name: "tgi_prompt_tokens", Kind: Instant, Source: TGI, Unit: "tokens",
		Doc:      "Prompt tokens TGI processed in the window: the sum of its input-length-per-request histogram.",
		Variants: []Variant{{Needs: []string{"tgi_request_input_length_sum"}, Query: `increase(tgi_request_input_length_sum[$WINDOW])`}},
	},
	{
		Name: "tgi_requests", Kind: Instant, Source: TGI, Unit: "requests",
		Doc:      "Requests TGI answered in the window.",
		Variants: []Variant{{Needs: []string{"tgi_request_success"}, Query: `increase(tgi_request_success[$WINDOW])`}},
	},
	{
		Name: "llamacpp_running", Kind: Range, Source: LlamaCpp, Unit: "requests",
		Doc:      "Requests llama.cpp's server is processing: its busy slots.",
		Variants: []Variant{{Needs: []string{"llamacpp:requests_processing"}, Query: `llamacpp:requests_processing`}},
	},
	{
		Name: "llamacpp_waiting", Kind: Range, Source: LlamaCpp, Unit: "requests",
		Doc:      "Requests llama.cpp's server deferred because every slot was busy.",
		Variants: []Variant{{Needs: []string{"llamacpp:requests_deferred"}, Query: `llamacpp:requests_deferred`}},
	},
	{
		Name: "llamacpp_finished", Kind: Range, Source: LlamaCpp, Unit: "tokens",
		Doc: "Tokens llama.cpp's server processed in each step, prompt and generated. The server counts no " +
			"requests, so a step in which it processed a token is a step it worked in; prompt tokens count so " +
			"that a server answering only embeddings is not taken for idle.",
		Variants: []Variant{{
			Needs: []string{"llamacpp:tokens_predicted_total", "llamacpp:prompt_tokens_total"},
			Query: `increase(llamacpp:tokens_predicted_total[$STEP]) + increase(llamacpp:prompt_tokens_total[$STEP])`,
		}},
	},
	{
		Name: "llamacpp_generation_tokens", Kind: Instant, Source: LlamaCpp, Unit: "tokens",
		Doc:      "Output tokens llama.cpp's server generated in the window.",
		Variants: []Variant{{Needs: []string{"llamacpp:tokens_predicted_total"}, Query: `increase(llamacpp:tokens_predicted_total[$WINDOW])`}},
	},
	{
		Name: "llamacpp_prompt_tokens", Kind: Instant, Source: LlamaCpp, Unit: "tokens",
		Doc:      "Prompt tokens llama.cpp's server processed in the window, without those it reused from its cache.",
		Variants: []Variant{{Needs: []string{"llamacpp:prompt_tokens_total"}, Query: `increase(llamacpp:prompt_tokens_total[$WINDOW])`}},
	},
	{
		Name: "tei_waiting", Kind: Range, Source: TEI, Unit: "inputs",
		Doc:      "Inputs waiting in Text Embeddings Inference's queue.",
		Variants: []Variant{{Needs: []string{"te_queue_size"}, Query: `te_queue_size`}},
	},
	{
		Name: "tei_finished", Kind: Range, Source: TEI, Unit: "requests",
		Doc: "Requests TEI answered in each step. TEI has no gauge of requests running, so this is also how " +
			"gpucost tells the steps it worked in.",
		Variants: []Variant{{Needs: []string{"te_request_success"}, Query: `sum without (method) (increase(te_request_success[$STEP]))`}},
	},
	{
		Name: "tei_prompt_tokens", Kind: Instant, Source: TEI, Unit: "tokens",
		Doc:      "Input tokens TEI processed in the window: the sum of its input-length histogram.",
		Variants: []Variant{{Needs: []string{"te_request_input_length_sum"}, Query: `increase(te_request_input_length_sum[$WINDOW])`}},
	},
	{
		Name: "tei_requests", Kind: Instant, Source: TEI, Unit: "requests",
		Doc:      "Requests TEI answered in the window, single and batch.",
		Variants: []Variant{{Needs: []string{"te_request_success"}, Query: `sum without (method) (increase(te_request_success[$WINDOW]))`}},
	},
	{
		Name: "triton_waiting", Kind: Range, Source: Triton, Unit: "requests",
		Doc:      "Requests waiting for a model instance in Triton Inference Server, over all its models.",
		Variants: []Variant{{Needs: []string{"nv_inference_pending_request_count"}, Query: `sum without (model, version) (nv_inference_pending_request_count)`}},
	},
	{
		Name: "triton_finished", Kind: Range, Source: Triton, Unit: "requests",
		Doc: "Requests Triton answered in each step, over all its models. Triton has no gauge of requests " +
			"running, so this is also how gpucost tells the steps it worked in.",
		Variants: []Variant{{Needs: []string{"nv_inference_request_success"}, Query: `sum without (model, version) (increase(nv_inference_request_success[$STEP]))`}},
	},
	{
		Name: "triton_requests", Kind: Instant, Source: Triton, Unit: "requests",
		Doc:      "Requests Triton answered in the window, for each model it serves.",
		Variants: []Variant{{Needs: []string{"nv_inference_request_success"}, Query: `sum without (version) (increase(nv_inference_request_success[$WINDOW]))`}},
	},
	{
		Name: "opencost_gpu_hourly", Kind: Instant, Source: OpenCost, Unit: "currency per GPU-hour",
		Doc:      "OpenCost's hourly price of one GPU on each node, averaged over the window.",
		Variants: []Variant{{Needs: []string{"node_gpu_hourly_cost"}, Query: `avg by (node, instance_type) (avg_over_time(node_gpu_hourly_cost[$WINDOW]))`}},
	},
}

// ByName returns the signal with the given name.
func ByName(name string) (Signal, bool) {
	for _, s := range Catalog {
		if s.Name == name {
			return s, true
		}
	}
	return Signal{}, false
}

// Metrics lists every metric name any variant needs, sorted: the names to ask the server about.
func Metrics() []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range Catalog {
		for _, v := range s.Variants {
			for _, m := range v.Needs {
				if !seen[m] {
					seen[m] = true
					out = append(out, m)
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// Choose returns the first variant whose metrics are all present, or false when none is.
func (s Signal) Choose(present map[string]bool) (Variant, bool) {
	for _, v := range s.Variants {
		ok := true
		for _, m := range v.Needs {
			if !present[m] {
				ok = false
				break
			}
		}
		if ok {
			return v, true
		}
	}
	return Variant{}, false
}

// Render fills a variant's query with the window and step.
func (v Variant) Render(window, step time.Duration) string {
	q := strings.ReplaceAll(v.Query, "$WINDOW", seconds(window))
	return strings.ReplaceAll(q, "$STEP", seconds(step))
}

func seconds(d time.Duration) string { return fmt.Sprintf("%ds", int64(d/time.Second)) }
