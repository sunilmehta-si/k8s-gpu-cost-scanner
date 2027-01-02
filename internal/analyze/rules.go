package analyze

import (
	"fmt"
	"io"
	"sort"
	"strings"
)

// RuleDoc explains one rule: what it finds, how, and how to fix it. docs/findings.md is generated from these.
type RuleDoc struct {
	Rule  string
	Slug  string
	Title string
	// Counted says whether the rule's GPU-hours are part of the recoverable waste total.
	Counted bool
	What    string
	How     string
	Fix     string
}

// Rules documents every rule, in the order they run.
var Rules = []RuleDoc{
	{"GPU011", "restart-loop", "Pod kept restarting while holding GPUs", true,
		"A pod's containers restarted --restart-loop (5) times or more in the window while the pod held GPUs for at least --min-hours.",
		"Reads increase() of kube-state-metrics' kube_pod_container_status_restarts_total over the window, for pods that requested GPUs, and the last termination reason when kube-state-metrics exports it. A pod in CrashLoopBackOff stays Running, so its GPUs stay requested. Waste is all the pod's GPU-hours when it did no work between restarts: a model server that answered nothing, or any other pod whose GPU activity stayed under --idle-activity. A pod that worked between restarts, or whose activity was not measured, gets the finding with no waste.",
		"Read the crashed container's logs (kubectl logs --previous) and fix the crash; for OOMKilled raise the container's memory limit or load less into host memory. Until it is fixed, scale the workload to zero."},
	{"GPU013", "not-ready", "Pod held GPUs while not ready", true,
		"A pod was Running and not Ready for at least --min-hours while it held GPUs: a model server still loading, or one whose readiness check never passes.",
		"Reads kube-state-metrics' kube_pod_status_ready{condition=\"true\"} at each step the pod held GPUs. A Service sends a pod that is not ready no request. Waste is the pod's GPU-hours at the steps it was not ready, when the DCGM exporter measured at least half of them and the GPUs' activity stayed under --idle-activity at the 95th percentile. A pod whose GPUs worked while it was not ready, or were not measured, gets the finding with no waste. Pods in a restart loop are left to GPU011.",
		"For a pod that was never ready, read why the readiness check fails (kubectl describe pod, then the container's logs) and fix it or delete the pod. For a pod that took long to become ready, keep the weights on a volume or in the node's cache instead of downloading them at each start, and give a slow loader a startup probe."},
	{"GPU003", "engine-asleep", "Engine asleep while holding GPUs", true,
		"A vLLM engine spent a tenth of its time or more in sleep mode while its pod kept its GPUs.",
		"Reads vllm:engine_sleep_state{sleep_state=\"awake\"} at each step the pod held GPUs. Waste is the pod's GPU-hours times the share of time asleep. Skipped when the GPU stayed busy anyway (average activity at least twice the idle threshold), since another engine in the pod may be using it.",
		"Sleep mode frees GPU memory, not the GPU. Scale the pod to zero and back instead, or run the models that take turns in one pod so they share the GPU."},
	{"GPU002", "no-traffic", "Model served no traffic", true,
		"A serving pod (vLLM, SGLang, TGI, TEI, llama.cpp or Triton) held GPUs for at least --min-hours and finished no request and generated no token in the window.",
		"Reads increase() of the engine's request and generation-token counters over the window. llama.cpp counts no requests: for it, no token processed, prompt or generated, and no request ever running. When the counters are missing, a pod whose running-requests gauge never left zero counts instead. A server that reported its load for less than half the pod's time is not judged.",
		"Scale it to zero while nothing calls it (KServe minReplicas: 0, KEDA minReplicaCount: 0, Knative) or remove it. First check clients are not failing to reach it: a broken route also shows as no traffic."},
	{"GPU008", "idle-stretch", "Model idle for hours at a stretch", true,
		"A serving workload had traffic in the window, and then no request running on any replica for --idle-stretch (2) hours or more in a row while its pods kept their GPUs.",
		"A step is idle when every replica reported nothing running and finished no request since the step before (the request counter's increase per step, so a request between two samples is not missed). Steps an engine did not report or spent in sleep mode end a stretch, and a stretch in which the GPUs stayed busy is dropped. Waste is each stretch's GPU-hours less its first 30 minutes, for the delay before scaling down and the start after.",
		"Scale to zero while nothing calls the model: KServe or Knative with minReplicas: 0, or a KEDA ScaledObject with minReplicaCount: 0 on the gateway's request rate, or on a cron trigger when the idle hours repeat daily. Check the model's load time is an acceptable wait for the first request."},
	{"GPU001", "idle-gpu", "GPUs held but never used", true,
		"A pod held GPUs for at least --min-hours and their activity stayed under --idle-activity (5%) at the 95th percentile.",
		"Uses the DCGM exporter's graphics-engine activity (or its coarser utilization field) averaged across the pod's GPUs at each step it held them; at least half of that time must be measured. Serving pods that answered requests are left to the serving rules. Waste is all the pod's GPU-hours no earlier rule counted.",
		"Release the GPUs: delete finished pods, set ttlSecondsAfterFinished on Jobs, cull idle notebooks, and remove GPU requests from containers that do not use them."},
	{"GPU010", "partly-idle", "Pod used only some of its GPUs", true,
		"A pod held two or more GPUs for at least --min-hours, drove some of them and left the others under --idle-activity (5%) at the 95th percentile.",
		"Reads the DCGM exporter's activity for each of the pod's GPUs on its own, over the steps the pod held it. A GPU counts as idle or busy only when at least half of that time was measured; MIG slices are left out. Waste is the idle GPUs times the hours the pod ran, less those an earlier rule counted, at the pod's part of each GPU where it holds a time-sliced slot or shares a ResourceClaim. A pod with no busy GPU at all is left to GPU001 and the serving rules.",
		"Request the GPUs the workload uses, or make it use the ones it has: check a model server's tensor-parallel size or device list, the number of processes a training job launches, and CUDA_VISIBLE_DEVICES in the container."},
	{"GPU005", "excess-replicas", "More replicas than the peak load needed", true,
		"A serving workload ran more replicas than its busiest step needed.",
		"At each step, the replicas needed are the KV cache in use across all replicas divided by --kv-target (80%), rounded up. Replicas beyond the window's peak need, at any time, are waste. Workloads that queued a request at any replica, whose queue was not reported, or whose replicas reported their KV cache use for less than four fifths of the time they held GPUs, are skipped.",
		"Cap the replicas at the peak need, or autoscale on KV cache use or requests in the system rather than CPU. Keep a replica of headroom if this window's peak is not your busiest."},
	{"GPU012", "unrequested-use", "GPUs busy that no pod requested", false,
		"A node's GPUs ran work, at --idle-activity (5%) or above, at times no pod had requested them.",
		"Reads the DCGM exporter's activity for each whole GPU at the steps no pod that requested GPUs held it. At each step the node is credited no more busy GPUs than it had unrequested, so a GPU whose pod the exporter failed to name is not counted. Nodes that time-slice or MPS-share their GPUs are left out. The finding reports the GPU-hours in use and names the pods the exporter saw on the GPUs, when it names any; GPU004 leaves these GPU-hours out of its waste.",
		"Find what runs on the GPUs (nvidia-smi on the node) and have it request them, so the scheduler does not hand them to another pod and their cost reaches an owner."},
	{"GPU004", "stranded-gpus", "GPUs no pod requested", true,
		"A node offered GPUs that no pod requested.",
		"The node's allocatable GPU-hours (kube_node_status_allocatable) minus those its running pods requested, with MIG slices counted as their share of a GPU. These hours belong to no pod, so they never overlap the pod rules.",
		"Let the cluster autoscaler remove the node or shrink its pool, or pack GPU pods onto fewer nodes: KAI Scheduler bin-packs GPUs by default; Volcano needs its binpack plugin weighted for nvidia.com/gpu; the default scheduler needs MostAllocated scoring for it. Pending pods at the same time mean the free GPUs are fragmented."},
	{"GPU014", "pool-spare-nodes", "Node pool could run on fewer nodes", false,
		"A node pool of two nodes or more whose pods would have fitted on fewer of its nodes at every step of the window.",
		"Nodes are grouped by the pool their labels name (GKE, EKS, AKS, Karpenter). At each step the pool's running pods are placed whole onto as few nodes as hold them, the largest pod first, each onto the first node with room: nine GPUs in pods of three need three nodes of four GPUs, not two and a quarter. The spare nodes are those that offered GPUs at the step less those needed; the finding gives the fewest spare at any step and the node-hours they add up to. Not counted as waste: GPU004 counts the same GPU-hours node by node. Pools whose nodes differ in size, offer MIG slices or shared slots, or hold a pod with part of a GPU are not judged.",
		"Lower the pool's size or its autoscaler's minimum by the spare nodes, after cordoning the emptiest node so its pods move; bin-pack GPU pods so they stay on fewer nodes. Accept the finding if the spare is headroom you want."},
	{"GPU009", "unschedulable-while-free", "GPU pods unschedulable while GPUs sat free", false,
		"Pods asking for whole GPUs could be scheduled on no node for at least --min-hours pod-hours while the fleet had GPUs no pod requested.",
		"Reads the GPU requests of pods kube-state-metrics marks unschedulable (kube_pod_status_unschedulable) and, at each step, the GPUs each node had unrequested. The waiting time is split three ways: a node had enough free, so the GPU count was not the obstacle; the fleet had enough in all and no node had, so the free GPUs were in pieces; or fewer were free than the pod asks for. Not counted as waste: GPU004 counts the free GPU-hours. MIG slices are not judged.",
		"By the cause that lasted longest. A node had room: read the pod's scheduling events for the taint, selector, affinity, CPU, memory or quota that kept it off. In pieces: bin-pack GPU pods so whole nodes stay free. Too few free: release the GPUs the other findings name before adding nodes."},
	{"GPU006", "low-duty", "Serving pod busy for a small share of its time", false,
		"A serving pod with traffic had a request running in fewer than --low-duty (25%) of its steps. For a server with no gauge of running requests (TEI, Triton), the steps it answered a request in count.",
		"Reports the idle GPU-hours (GPU-hours times the share of steps with nothing running, less those among them a rule counted as waste) apart from waste, because only scaling to zero or sharing the GPU recovers them, at the price of cold starts or isolation.",
		"Scale to zero between bursts if the model's cold start is acceptable; otherwise share the GPU: several small models per GPU, MIG slices, or one pool serving several models."},
	{"GPU007", "oversized-gpu", "Work much smaller than the GPU", false,
		"A pod did real work, but its GPU activity stayed under 30% at the 95th percentile and, for servers that report it, its KV cache use peaked under 30%.",
		"Advice only. GPU memory is not used to size the GPU, since vLLM and SGLang reserve most of it whatever the model needs.",
		"Try a MIG slice or a smaller GPU type, after checking the model's weights fit; or share the GPU with another workload."},
}

// FindRule returns a rule's documentation by its ID or slug, in any case.
func FindRule(id string) (RuleDoc, bool) {
	for _, r := range Rules {
		if strings.EqualFold(r.Rule, id) || strings.EqualFold(r.Slug, id) {
			return r, true
		}
	}
	return RuleDoc{}, false
}

// SkippedInSome names the rules that were turned off for some of the reports and not for all, as the subject of a
// sentence with its verb: "GPU004 and GPU007 were", or "" when the same rules ran for every report.
func SkippedInSome(reports ...*Report) string {
	off := map[string]int{}
	for _, r := range reports {
		for _, id := range r.SkippedRules {
			off[id]++
		}
	}
	var ids []string
	for id, n := range off {
		if n < len(reports) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	switch len(ids) {
	case 0:
		return ""
	case 1:
		return ids[0] + " was"
	}
	return strings.Join(ids[:len(ids)-1], ", ") + " and " + ids[len(ids)-1] + " were"
}

// WriteRulesMarkdown writes the rules reference, docs/findings.md.
func WriteRulesMarkdown(w io.Writer) error {
	b := &strings.Builder{}
	b.WriteString("# Findings reference\n\n")
	b.WriteString("<!-- Generated from internal/analyze/rules.go by `go test ./internal/analyze -update-docs`. Do not edit by hand. -->\n\n")
	b.WriteString("Rules run in this order, from the most specific cause to the most general. A GPU-hour one rule counts as ")
	b.WriteString("waste is not counted again by a later one, so the findings' waste adds up to the total without double counting.\n\n")
	b.WriteString("| Rule | Finding | Counted as waste |\n|---|---|---|\n")
	for _, r := range Rules {
		counted := "yes"
		if !r.Counted {
			counted = "no, advice"
		}
		fmt.Fprintf(b, "| [%s](#%s) | %s | %s |\n", r.Rule, strings.ToLower(r.Rule)+"-"+r.Slug, r.Title, counted)
	}
	for _, r := range Rules {
		fmt.Fprintf(b, "\n## %s %s\n\n%s\n\n**How it is found.** %s\n\n**Fix.** %s\n", r.Rule, r.Slug, r.What, r.How, r.Fix)
	}
	b.WriteString("\n## Severity\n\nSeverity follows the GPU-hours a finding wastes, not its price, so it means the same with or ")
	b.WriteString("without prices: high from 24 GPU-hours, medium from 4, low below that.\n\n")
	b.WriteString("Advice findings waste nothing and are ranked each by its own hours. GPU006 is info, or low when its idle ")
	b.WriteString("GPU-hours reach 4. GPU007 is always info. GPU012 goes by the GPU-hours of work it found, on the scale above up to ")
	b.WriteString("high, so --fail-on high trips on it. GPU014 goes by the GPU-hours of the spare nodes and GPU009 by those its pods ")
	b.WriteString("asked for while that many were free, both up to medium; a GPU009 with none is info.\n")
	_, err := io.WriteString(w, b.String())
	return err
}
