package synth

import (
	"fmt"
	"math"
	"math/rand/v2"
	"time"
)

// Node is a GPU node in the scenario.
type Node struct {
	Name, Model string
	GPUs        int
	MemoryBytes float64
}

// Workload is a set of pods in the scenario and what they do.
type Workload struct {
	Namespace, Kind, Name string
	Replicas              []Replica
	// Serving workloads run vLLM unless Server says otherwise: the model, and how busy each replica is.
	Model string
	// Server is the model server when it is not vLLM: "sglang", "tgi", "llamacpp", "tei" or "triton". Running is
	// then the requests in flight, from which the requests it answers follow. A Triton server serves Model and
	// a second, smaller model.
	Server string
	// Activity gives a replica's GPU activity at time t.
	Activity func(t time.Time, rng *rand.Rand) float64
	// IdleGPUs is how many of each replica's GPUs, the last by index, the workload never touches.
	IdleGPUs int
	// Running gives a serving replica's running requests at time t; nil for workloads that serve nothing.
	Running func(t time.Time, rng *rand.Rand) float64
	// KV gives a serving replica's KV cache use at time t.
	KV func(t time.Time, rng *rand.Rand) float64
	// Awake gives whether the engine is awake at time t; nil when it never sleeps.
	Awake func(t time.Time) bool
	// TokensPerRequest is the output tokens one finished request generates.
	TokensPerRequest float64
	// Restarts is how many times each replica's container restarts, spread evenly over its run; Terminated is
	// the reason kube-state-metrics gives for its last termination, such as OOMKilled.
	Restarts   int
	Terminated string
	// NeverReady marks pods that pass no readiness check: Running, holding their GPUs, sent no request.
	// NotReadyFor is how long each replica takes to become ready after it starts, for a slow loader.
	NeverReady  bool
	NotReadyFor time.Duration
	// Claim says how the pods get their GPUs when it is not by requesting nvidia.com/gpu from the device plugin:
	// "own" gives each replica a ResourceClaim made from a template; "shared" gives all replicas one claim, so
	// they share its GPUs; "extended" has the pods request nvidia.com/gpu and the scheduler make each a claim.
	Claim string
}

// Slices is how a node publishes its GPUs for Dynamic Resource Allocation.
type Slices struct {
	// Devices is how many devices the node's ResourceSlice lists: the node's GPUs, or more with dynamic MIG on.
	Devices int
	// Allocatable is true when the node advertises nvidia.com/gpu as well, as one that meets requests for the
	// extended resource through DRA does.
	Allocatable bool
}

// AdminClaim is a pod whose ResourceClaim has administrative access to a device, as a monitoring agent's does:
// kube-state-metrics shows the device allocated to the claim with admin_access="true", beside the claim that
// holds it.
type AdminClaim struct {
	Namespace, Pod, Node string
	// Device is the GPU's minor number, the N of NVIDIA's device name gpu-N.
	Device int
}

// Waiting is a Job's pod the scheduler can place nowhere from From to To, offsets from the window's start.
type Waiting struct {
	Namespace, Job string
	GPUs           int
	From, To       time.Duration
}

// Unrequested is work that runs on a node's GPUs from From to To without a pod requesting them: the DCGM exporter
// sees the GPUs busy and can name no pod. It takes the node's highest GPUs no pod holds in that time.
type Unrequested struct {
	Node     string
	GPUs     int
	From, To time.Duration
	Activity float64
}

// Replica is one pod of a workload: its node, GPU count, and when it ran.
type Replica struct {
	Node     string
	GPUs     int
	From, To time.Duration // offsets from the window's start; To 0 means to the end
}

// Scenario is a fleet with known answers.
type Scenario struct {
	Name      string
	End       time.Time
	Window    time.Duration
	Scrape    time.Duration
	Nodes     []Node
	Workloads []Workload
	// Unschedulable are pods that ask for GPUs and wait: the scheduler finds no node for them.
	Unschedulable []Waiting
	// OffBooks is work on GPUs no pod requested.
	OffBooks []Unrequested
	// DRA names the nodes that hand out their GPUs through Dynamic Resource Allocation.
	DRA map[string]Slices
	// AdminClaims are pods with administrative access to a GPU another pod holds through its claim.
	AdminClaims []AdminClaim
	// NodeLabels are the node labels kube-state-metrics is allowed to export, by node and as it spells them: a
	// node's pool, and whether it is spot capacity.
	NodeLabels map[string]map[string]string
	// Prices are the illustrative per-GPU-hour prices the scenario is scanned with.
	Prices map[string]float64
	// Expect lists the findings the scenario was built to produce, with their GPU-hours.
	Expect []Expectation
}

// Expectation is a finding the scenario must produce.
type Expectation struct {
	Rule, Target string
	// GPUHours is the waste the finding should report (or idle hours for advice); Tolerance allows for where the
	// window's first and last steps fall.
	GPUHours, Tolerance float64
}

// Demo is the fleet the README and the end-to-end test use: four GPU nodes, one problem of each kind, and models
// that do their job. Times are fixed, so every run produces the same metrics.
func Demo() Scenario {
	end := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	h := time.Hour
	busy := func(lo, hi float64) func(time.Time, *rand.Rand) float64 {
		return func(t time.Time, rng *rand.Rand) float64 { return diurnal(t, lo, hi, rng) }
	}
	return Scenario{
		Name: "demo", End: end, Window: 24 * h, Scrape: time.Minute,
		Nodes: []Node{
			{"gpu-h100-a", "NVIDIA H100 80GB HBM3", 8, 80e9},
			{"gpu-h100-b", "NVIDIA H100 80GB HBM3", 8, 80e9},
			{"gpu-l4-a", "NVIDIA L4", 4, 24e9},
			{"gpu-l4-b", "NVIDIA L4", 1, 24e9},
		},
		Workloads: []Workload{
			{
				// Three replicas of a 70B model; at the daily peak all three together fill 105% of one replica's
				// KV cache, so two at 80% would do: one replica, 4 GPUs, too many all day.
				Namespace: "ml", Kind: "Deployment", Name: "llama-70b", Model: "meta-llama/Llama-3.3-70B-Instruct",
				Replicas: []Replica{{"gpu-h100-a", 4, 0, 0}, {"gpu-h100-a", 4, 0, 0}, {"gpu-h100-b", 4, 0, 0}},
				Activity: busy(0.25, 0.7), Running: busy(2, 14), KV: busy(0.05, 0.35), TokensPerRequest: 350,
			},
			{
				// A small model with sparse traffic: busy in about one step in eight. Advice, not waste.
				Namespace: "ml", Kind: "Deployment", Name: "qwen-7b", Model: "Qwen/Qwen2.5-7B-Instruct",
				Replicas: []Replica{{"gpu-l4-a", 1, 0, 0}},
				Activity: func(t time.Time, rng *rand.Rand) float64 { return sparse(t, 0.6) },
				Running:  func(t time.Time, rng *rand.Rand) float64 { return sparse(t, 2) },
				KV:       func(t time.Time, rng *rand.Rand) float64 { return sparse(t, 0.1) }, TokensPerRequest: 220,
			},
			{
				// A model nobody calls any more.
				Namespace: "ml", Kind: "Deployment", Name: "legacy-mistral", Model: "mistralai/Mistral-7B-Instruct-v0.3",
				Replicas: []Replica{{"gpu-l4-a", 1, 0, 0}},
				Activity: flat(0.0), Running: flat(0), KV: flat(0), TokensPerRequest: 200,
			},
			{
				// A helpdesk model used from 08:00 to 18:00 UTC and left up the other 14 hours.
				Namespace: "support", Kind: "Deployment", Name: "helpdesk-phi4", Model: "microsoft/phi-4",
				Replicas: []Replica{{"gpu-l4-b", 1, 0, 0}},
				Activity: func(t time.Time, rng *rand.Rand) float64 { return officeHours(t, 0.55) },
				Running:  func(t time.Time, rng *rand.Rand) float64 { return officeHours(t, 4) },
				KV:       func(t time.Time, rng *rand.Rand) float64 { return officeHours(t, 0.4) }, TokensPerRequest: 300,
			},
			{
				// An RL policy server asleep 70% of the day, holding its GPU.
				Namespace: "rl", Kind: "Deployment", Name: "policy-server", Model: "rl/policy-8b",
				Replicas: []Replica{{"gpu-l4-a", 1, 0, 0}},
				Activity: func(t time.Time, rng *rand.Rand) float64 {
					if awakeRL(t) {
						return 0.5
					}
					return 0
				},
				Running: func(t time.Time, rng *rand.Rand) float64 {
					if awakeRL(t) {
						return 3
					}
					return 0
				},
				KV: flat(0.2), Awake: awakeRL, TokensPerRequest: 500,
			},
			{
				// A Text Embeddings Inference server doing real but light work on a whole L4. Advice: a smaller
				// slice may do.
				Namespace: "search", Kind: "Deployment", Name: "embedder", Server: "tei",
				Replicas: []Replica{{"gpu-l4-a", 1, 0, 0}},
				Activity: flat(0.12), Running: flat(2), TokensPerRequest: 180,
			},
			{
				// A notebook left running on an H100 all day.
				Namespace: "research", Kind: "Pod", Name: "notebook-ana",
				Replicas: []Replica{{"gpu-h100-b", 1, 0, 0}},
				Activity: flat(0.0),
			},
			{
				// A fine-tune that ran hard for six hours and finished: no finding.
				Namespace: "training", Kind: "Job", Name: "finetune-llama",
				Replicas: []Replica{{"gpu-h100-b", 2, 2 * h, 8 * h}},
				Activity: flat(0.92),
			},
			{
				// A distillation job that asks for two H100s from 16:00 and trains on one.
				Namespace: "batch", Kind: "Job", Name: "distill-bert",
				Replicas: []Replica{{"gpu-h100-b", 2, 16 * h, 0}},
				Activity: flat(0.88), IdleGPUs: 1,
			},
		},
		// A sweep that asks for four H100s from 10:00 to 16:00 and finds three free, all on gpu-h100-b: the
		// fourth is the one the idle notebook holds.
		Unschedulable: []Waiting{{Namespace: "eval", Job: "sweep", GPUs: 4, From: 10 * h, To: 16 * h}},
		Prices:        map[string]float64{"h100-80gb": 4.00, "l4": 0.70},
		Expect: []Expectation{
			// One replica of 4 GPUs too many, all day: 4 × 24 h.
			{"GPU005", "ml/Deployment/llama-70b", 96, 0.5},
			{"GPU002", "ml/Deployment/legacy-mistral", 24, 0.5},
			// Idle from 00:00 to 08:00 and from 18:00 to 24:00, less half an hour of each stretch.
			{"GPU008", "support/Deployment/helpdesk-phi4", 8 + 6 - 2*0.5, 0.5},
			// Asleep 70% of the day on one GPU.
			{"GPU003", "rl/Deployment/policy-server", 24 * 0.7, 0.5},
			{"GPU001", "research/Pod/notebook-ana", 24, 0.5},
			// One of its two GPUs idle for the 8 hours it ran.
			{"GPU010", "batch/Job/distill-bert", 8, 0.5},
			// gpu-h100-b: 8 GPUs × 24 h offered; 4 × 24 + 1 × 24 + 2 × 6 + 2 × 8 requested.
			{"GPU004", "node/gpu-h100-b", 8*24 - (4*24 + 24 + 2*6 + 2*8), 0.5},
			// qwen-7b runs a request in one step of eight: 7/8 of its 24 GPU-hours idle.
			{"GPU006", "ml/Deployment/qwen-7b", 24 * 7 / 8, 1},
			{"GPU007", "search/Deployment/embedder", 0, 0},
			{"GPU009", "eval/Job/sweep", 0, 0},
		},
	}
}

// Servers is a fleet of one node where each model server gpucost reads, other than vLLM and TEI, which the demo
// covers, does one thing the report must get right. It exists so each server's queries are run against a real
// Prometheus by the end-to-end test.
func Servers() Scenario {
	end := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	h := time.Hour
	busy := func(lo, hi float64) func(time.Time, *rand.Rand) float64 {
		return func(t time.Time, rng *rand.Rand) float64 { return diurnal(t, lo, hi, rng) }
	}
	zero := func(time.Time, *rand.Rand) float64 { return 0 }
	office := func(v float64) func(time.Time, *rand.Rand) float64 {
		return func(t time.Time, _ *rand.Rand) float64 { return officeHours(t, v) }
	}
	one := []Replica{{"gpu-l4-c", 1, 0, 0}}
	return Scenario{
		Name: "servers", End: end, Window: 24 * h, Scrape: time.Minute,
		Nodes: []Node{{"gpu-l4-c", "NVIDIA L4", 5, 24e9}},
		Workloads: []Workload{
			{
				// SGLang, busy all day.
				Namespace: "serve", Kind: "Deployment", Name: "sglang-qwen", Model: "Qwen/Qwen2.5-7B-Instruct", Server: "sglang",
				Replicas: one, Activity: busy(0.3, 0.8), Running: busy(2, 10), KV: busy(0.2, 0.7), TokensPerRequest: 250,
			},
			{
				// TGI, busy all day.
				Namespace: "serve", Kind: "Deployment", Name: "tgi-zephyr", Model: "zephyr", Server: "tgi",
				Replicas: one, Activity: busy(0.3, 0.8), Running: busy(2, 10), TokensPerRequest: 180,
			},
			{
				// TGI that nobody calls.
				Namespace: "serve", Kind: "Deployment", Name: "tgi-unused", Model: "falcon", Server: "tgi",
				Replicas: one, Activity: zero, Running: zero, TokensPerRequest: 180,
			},
			{
				// llama.cpp used from 08:00 to 18:00 UTC and left up the other 14 hours.
				Namespace: "serve", Kind: "Deployment", Name: "llamacpp-gemma", Model: "gemma", Server: "llamacpp",
				Replicas: one, Activity: office(0.5), Running: office(2), TokensPerRequest: 120,
			},
			{
				// Triton serving two models, busy all day.
				Namespace: "serve", Kind: "Deployment", Name: "triton-vision", Model: "detector", Server: "triton",
				Replicas: one, Activity: busy(0.3, 0.8), Running: busy(4, 20),
			},
		},
		Prices: map[string]float64{"l4": 0.70},
		Expect: []Expectation{
			{"GPU002", "serve/Deployment/tgi-unused", 24, 0.2},
			{"GPU008", "serve/Deployment/llamacpp-gemma", 13, 0.5},
		},
	}
}

// Faults is a fleet of one node whose pods each waste GPUs in a way the demo's do not: a server that is OOM-killed
// while it loads its model, a server that crashes now and then and serves in between, a server that is never
// ready, one that takes three hours to become ready, and a training job that drives half its GPUs. Two more GPUs
// run work no pod requested. It exists so the queries behind those findings are run against a real Prometheus by
// the end-to-end test.
func Faults() Scenario {
	end := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	h := time.Hour
	return Scenario{
		Name: "faults", End: end, Window: 24 * h, Scrape: time.Minute,
		Nodes: []Node{{"gpu-l4-d", "NVIDIA L4", 12, 24e9}},
		Workloads: []Workload{
			{
				// Killed for host memory every quarter of an hour, before the server ever listens: no engine
				// metrics, a GPU that does nothing.
				Namespace: "speech", Kind: "Deployment", Name: "whisper-large",
				Replicas: []Replica{{"gpu-l4-d", 1, 0, 0}},
				Activity: flat(0), Restarts: 96, Terminated: "OOMKilled", NeverReady: true,
			},
			{
				// Its readiness probe asks a port the server does not listen on: Running all day, never Ready,
				// and no engine metrics, since nothing scrapes a pod that is not ready through its Service.
				Namespace: "search", Kind: "Deployment", Name: "bge-reranker",
				Replicas: []Replica{{"gpu-l4-d", 1, 0, 0}},
				Activity: flat(0), NeverReady: true,
			},
			{
				// A server gpucost reads no metrics of, which downloads its weights at every start: three hours
				// before it is ready, its GPU idle in them, and at work from then on.
				Namespace: "vision", Kind: "Deployment", Name: "detector",
				Replicas: []Replica{{"gpu-l4-d", 1, 0, 0}},
				Activity: func(t time.Time, rng *rand.Rand) float64 {
					if t.Before(end.Add(-21 * h)) {
						return 0
					}
					return flat(0.8)(t, rng)
				},
				NotReadyFor: 3 * time.Hour,
			},
			{
				// Crashes seven times in the day and serves between crashes.
				Namespace: "serve", Kind: "Deployment", Name: "vllm-flaky", Model: "Qwen/Qwen2.5-7B-Instruct",
				Replicas:         []Replica{{"gpu-l4-d", 1, 0, 0}},
				Activity:         func(t time.Time, rng *rand.Rand) float64 { return diurnal(t, 0.3, 0.8, rng) },
				Running:          func(t time.Time, rng *rand.Rand) float64 { return diurnal(t, 2, 10, rng) },
				KV:               func(t time.Time, rng *rand.Rand) float64 { return diurnal(t, 0.2, 0.6, rng) },
				TokensPerRequest: 250, Restarts: 7, Terminated: "Error",
			},
			{
				// Asks for four GPUs and trains on two.
				Namespace: "training", Kind: "Job", Name: "ddp-resnet",
				Replicas: []Replica{{"gpu-l4-d", 4, 0, 0}},
				Activity: flat(0.9), IdleGPUs: 2,
			},
			{
				// Healthy: restarted once, when its node's kubelet was upgraded.
				Namespace: "training", Kind: "Job", Name: "finetune-bge",
				Replicas: []Replica{{"gpu-l4-d", 2, 0, 0}},
				Activity: flat(0.85), Restarts: 1, Terminated: "Error",
			},
		},
		// The two GPUs no pod requested are busy from 09:00 to 21:00.
		OffBooks: []Unrequested{{Node: "gpu-l4-d", GPUs: 2, From: 9 * h, To: 21 * h, Activity: 0.75}},
		Prices:   map[string]float64{"l4": 0.70},
		Expect: []Expectation{
			// In use, not waste: the expectation's GPU-hours are those in use.
			{"GPU012", "node/gpu-l4-d", 2 * 12, 0.5},
			// 2 GPUs × 24 h unrequested, less the 24 in use.
			{"GPU004", "node/gpu-l4-d", 2*24 - 2*12, 0.5},
			// Never ready and in a restart loop: the restart rule has it, and the not-ready rule leaves it.
			{"GPU011", "speech/Deployment/whisper-large", 24, 0.2},
			{"GPU013", "search/Deployment/bge-reranker", 24, 0.2},
			// Three hours before it was ready, its GPU idle in them.
			{"GPU013", "vision/Deployment/detector", 3, 0.2},
			// Worked between restarts: reported, nothing counted.
			{"GPU011", "serve/Deployment/vllm-flaky", 0, 0.01},
			{"GPU010", "training/Job/ddp-resnet", 2 * 24, 0.5},
		},
	}
}

// DRA is a fleet whose GPUs are handed out through Dynamic Resource Allocation: pods hold them through
// ResourceClaims and request no nvidia.com/gpu, and nodes publish them in ResourceSlices and advertise none. One
// node has dynamic MIG on and publishes fifteen devices for each of its two GPUs; one meets nvidia.com/gpu
// requests through DRA, so its pods show as requests and as claims; and a monitoring pod has administrative access
// to one of the GPUs another pod holds. It exists so the queries that read claims and
// slices are run against a real Prometheus by the end-to-end test, on metrics shaped like kube-state-metrics
// 2.21's and the DCGM exporter's. No part of it has run on a cluster with GPUs.
func DRA() Scenario {
	end := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	h := time.Hour
	busy := func(lo, hi float64) func(time.Time, *rand.Rand) float64 {
		return func(t time.Time, rng *rand.Rand) float64 { return diurnal(t, lo, hi, rng) }
	}
	return Scenario{
		Name: "dra", End: end, Window: 24 * h, Scrape: time.Minute,
		Nodes: []Node{
			{"gpu-h100-dra", "NVIDIA H100 80GB HBM3", 4, 80e9},
			{"gpu-a100-dra", "NVIDIA A100-SXM4-80GB", 2, 80e9},
			{"gpu-l4-ext", "NVIDIA L4", 4, 24e9},
		},
		DRA: map[string]Slices{
			"gpu-h100-dra": {Devices: 4},
			// Dynamic MIG: each GPU is published whole and as each of its fourteen possible MIG devices.
			"gpu-a100-dra": {Devices: 30},
			"gpu-l4-ext":   {Devices: 4, Allocatable: true},
		},
		Workloads: []Workload{
			{
				// Healthy: a model on two GPUs it holds through a claim of its own.
				Namespace: "ml", Kind: "Deployment", Name: "llama-dra", Model: "meta-llama/Llama-3.3-70B-Instruct",
				Replicas:         []Replica{{"gpu-h100-dra", 2, 0, 0}},
				Activity:         busy(0.55, 0.9),
				Running:          busy(8, 24),
				KV:               busy(0.4, 0.8),
				TokensPerRequest: 300, Claim: "own",
			},
			{
				// A notebook that holds a GPU through a claim and does nothing with it.
				Namespace: "research", Kind: "Deployment", Name: "notebook-dra",
				Replicas: []Replica{{"gpu-h100-dra", 1, 0, 0}},
				Activity: flat(0), Claim: "own",
			},
			{
				// Killed for memory while it loads, all day, on a GPU it holds through a claim.
				Namespace: "ml", Kind: "Deployment", Name: "crash-dra",
				Replicas: []Replica{{"gpu-h100-dra", 1, 0, 0}},
				Activity: flat(0), Restarts: 96, Terminated: "OOMKilled", NeverReady: true, Claim: "own",
			},
			{
				// Two pods share one GPU through one claim, and keep it busy.
				Namespace: "search", Kind: "Deployment", Name: "embed-shared",
				Replicas: []Replica{{"gpu-a100-dra", 1, 0, 0}, {"gpu-a100-dra", 1, 0, 0}},
				Activity: flat(0.8), Claim: "shared",
			},
			{
				// Requests nvidia.com/gpu on a node that meets the request through DRA.
				Namespace: "vision", Kind: "Deployment", Name: "detector-ext",
				Replicas: []Replica{{"gpu-l4-ext", 2, 0, 0}},
				Activity: flat(0.85), Claim: "extended",
			},
		},
		// A health agent with administrative access to one of the model's GPUs: it holds no GPU, and the model's
		// two are the model's alone.
		AdminClaims: []AdminClaim{{Namespace: "monitoring", Pod: "gpu-health-h100", Node: "gpu-h100-dra", Device: 0}},
		Prices:      map[string]float64{"h100": 5.00, "a100": 3.00, "l4": 0.70},
		Expect: []Expectation{
			{"GPU001", "research/Deployment/notebook-dra", 24, 0.2},
			{"GPU011", "ml/Deployment/crash-dra", 24, 0.2},
			// gpu-a100-dra: two GPUs, whatever its slice lists, and one of them claimed.
			{"GPU004", "node/gpu-a100-dra", 24, 0.2},
			// gpu-l4-ext: four GPUs, and the two requested are the two claimed.
			{"GPU004", "node/gpu-l4-ext", 48, 0.4},
		},
	}
}

// DemoLater is the demo fleet a week on, after its owners acted on three findings: the notebook is gone, the
// model nobody called is removed, and the 70B model runs two replicas, not three. Nobody removed a node, so the
// GPUs they freed now sit unrequested on gpu-h100-b and gpu-l4-a, and the fleet wastes what it did before. It is
// what gpucost diff is shown on.
func DemoLater() Scenario {
	sc := Demo()
	sc.Name = "demo-later"
	sc.End = sc.End.Add(7 * 24 * time.Hour)
	var kept []Workload
	for _, wl := range sc.Workloads {
		switch wl.Name {
		case "notebook-ana", "legacy-mistral":
			continue
		case "llama-70b":
			// The two replicas left take the third's requests: half as much again each.
			wl.Replicas = wl.Replicas[:2]
			running, kv := wl.Running, wl.KV
			wl.Running = func(t time.Time, rng *rand.Rand) float64 { return 1.5 * running(t, rng) }
			wl.KV = func(t time.Time, rng *rand.Rand) float64 { return 1.5 * kv(t, rng) }
		}
		kept = append(kept, wl)
	}
	sc.Workloads = kept
	sc.Unschedulable = nil
	sc.Expect = []Expectation{
		{"GPU008", "support/Deployment/helpdesk-phi4", 8 + 6 - 2*0.5, 0.5},
		{"GPU003", "rl/Deployment/policy-server", 24 * 0.7, 0.5},
		{"GPU010", "batch/Job/distill-bert", 8, 0.5},
		// gpu-h100-b: 8 GPUs × 24 h offered, and only the two jobs' 2 × 6 + 2 × 8 requested.
		{"GPU004", "node/gpu-h100-b", 8*24 - 2*6 - 2*8, 0.5},
		// gpu-l4-a: the GPU the removed model held, all day.
		{"GPU004", "node/gpu-l4-a", 24, 0.5},
		{"GPU006", "ml/Deployment/qwen-7b", 24 * 7 / 8, 1},
		{"GPU007", "search/Deployment/embedder", 0, 0},
	}
	return sc
}

// Pools is a fleet on EKS whose nodes come in pools: two that Karpenter runs, one of spot capacity and one on
// demand, and a managed node group. Every pod on it does its job but one notebook; what it wastes is nodes.
func Pools() Scenario {
	end := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	h := time.Hour
	busy := func(lo, hi float64) func(time.Time, *rand.Rand) float64 {
		return func(t time.Time, rng *rand.Rand) float64 { return diurnal(t, lo, hi, rng) }
	}
	karpenter := func(pool, capacity string) map[string]string {
		return map[string]string{"label_karpenter_sh_nodepool": pool, "label_karpenter_sh_capacity_type": capacity}
	}
	// A managed node group: eks.amazonaws.com/capacityType, snake-cased by kube-state-metrics.
	group := func(name, capacity string) map[string]string {
		return map[string]string{"label_eks_amazonaws_com_nodegroup": name, "label_eks_amazonaws_com_capacity_type": capacity}
	}
	return Scenario{
		Name: "pools", End: end, Window: 24 * h, Scrape: time.Minute,
		Nodes: []Node{
			{"ip-10-0-1-11", "NVIDIA L4", 4, 24e9},
			{"ip-10-0-1-12", "NVIDIA L4", 4, 24e9},
			{"ip-10-0-1-13", "NVIDIA L4", 4, 24e9},
			{"ip-10-0-1-14", "NVIDIA L4", 4, 24e9},
			{"ip-10-0-2-21", "NVIDIA A100-SXM4-80GB", 8, 80e9},
			{"ip-10-0-2-22", "NVIDIA A100-SXM4-80GB", 8, 80e9},
			{"ip-10-0-2-23", "NVIDIA A100-SXM4-80GB", 8, 80e9},
			{"ip-10-0-3-31", "NVIDIA L4", 4, 24e9},
			{"ip-10-0-3-32", "NVIDIA L4", 4, 24e9},
		},
		NodeLabels: map[string]map[string]string{
			"ip-10-0-1-11": karpenter("inference-spot", "spot"),
			"ip-10-0-1-12": karpenter("inference-spot", "spot"),
			"ip-10-0-1-13": karpenter("inference-spot", "spot"),
			"ip-10-0-1-14": karpenter("inference-spot", "spot"),
			"ip-10-0-2-21": group("train-a100", "ON_DEMAND"),
			"ip-10-0-2-22": group("train-a100", "ON_DEMAND"),
			"ip-10-0-2-23": group("train-a100", "ON_DEMAND"),
			"ip-10-0-3-31": karpenter("research", "on-demand"),
			"ip-10-0-3-32": karpenter("research", "on-demand"),
		},
		Workloads: []Workload{
			{
				// Five replicas of a Text Embeddings Inference server, one GPU each, spread by the scheduler over
				// four nodes that two would hold.
				Namespace: "search", Kind: "Deployment", Name: "embedder", Server: "tei",
				Replicas: []Replica{{"ip-10-0-1-11", 1, 0, 0}, {"ip-10-0-1-11", 1, 0, 0}, {"ip-10-0-1-12", 1, 0, 0}, {"ip-10-0-1-13", 1, 0, 0}, {"ip-10-0-1-14", 1, 0, 0}},
				Activity: busy(0.5, 0.9), Running: busy(4, 12), TokensPerRequest: 180,
			},
			{
				// Three jobs of six GPUs on nodes of eight: two GPUs free on each node, and no node to spare.
				Namespace: "ml", Kind: "Job", Name: "finetune",
				Replicas: []Replica{{"ip-10-0-2-21", 6, 0, 0}, {"ip-10-0-2-22", 6, 0, 0}, {"ip-10-0-2-23", 6, 0, 0}},
				Activity: flat(0.9),
			},
			{
				// One busy pod on one of two nodes; the other node ran nothing all day.
				Namespace: "research", Kind: "Deployment", Name: "eval",
				Replicas: []Replica{{"ip-10-0-3-31", 2, 0, 0}},
				Activity: flat(0.7),
			},
		},
		Prices: map[string]float64{"a100": 3.00, "l4": 0.70},
		Expect: []Expectation{
			{"GPU004", "node/ip-10-0-1-11", 48, 0.4},
			{"GPU004", "node/ip-10-0-1-12", 72, 0.6},
			{"GPU004", "node/ip-10-0-1-13", 72, 0.6},
			{"GPU004", "node/ip-10-0-1-14", 72, 0.6},
			{"GPU004", "node/ip-10-0-2-21", 48, 0.4},
			{"GPU004", "node/ip-10-0-2-22", 48, 0.4},
			{"GPU004", "node/ip-10-0-2-23", 48, 0.4},
			{"GPU004", "node/ip-10-0-3-31", 48, 0.4},
			{"GPU004", "node/ip-10-0-3-32", 96, 0.8},
			// Advice, with no GPU-hours of its own: five GPUs fit on two of four nodes, two on one of two.
			{"GPU014", "pool/inference-spot", 0, 0},
			{"GPU014", "pool/research", 0, 0},
		},
	}
}

// Scenarios are the fleets the end-to-end test runs, by name.
func Scenarios() map[string]Scenario {
	return map[string]Scenario{"demo": Demo(), "demo-later": DemoLater(), "servers": Servers(), "faults": Faults(), "dra": DRA(), "pools": Pools()}
}

// flat is activity near v at all times, within a twentieth of it either way.
func flat(v float64) func(time.Time, *rand.Rand) float64 {
	return func(_ time.Time, rng *rand.Rand) float64 { return math.Max(0, v+(rng.Float64()-0.5)*v*0.1) }
}

// sparse is busy (value v) for 3 minutes of every 24 since midnight, otherwise 0: one sample in eight, whether
// sampled every minute or at a 5-minute step.
func sparse(t time.Time, v float64) float64 {
	if (t.Hour()*60+t.Minute())%24 < 3 {
		return v
	}
	return 0
}

// officeHours is v from 08:00 to 18:00 UTC and 0 for the rest of the day.
func officeHours(t time.Time, v float64) float64 {
	if h := t.Hour(); h >= 8 && h < 18 {
		return v
	}
	return 0
}

// awakeRL is awake from 08:00 to 15:12 UTC: 30% of the day.
func awakeRL(t time.Time) bool {
	m := t.Hour()*60 + t.Minute()
	return m >= 8*60 && m < 8*60+432
}

// Generate produces the scenario's metrics.
func (sc Scenario) Generate() *Fleet {
	start := sc.End.Add(-sc.Window)
	f := &Fleet{Start: start, End: sc.End, Scrape: sc.Scrape}
	// A little past the end, so the last step of a range query still finds a sample.
	stop := sc.End.Add(sc.Scrape)
	rng := rand.New(rand.NewPCG(1, 2))

	taken := slots{}
	for _, n := range sc.Nodes {
		sl, dra := sc.DRA[n.Name]
		if !dra || sl.Allocatable {
			f.add("kube_node_status_allocatable", map[string]string{"node": n.Name, "resource": "nvidia_com_gpu", "unit": "integer"}).
				Samples = constant(f, start, stop, float64(n.GPUs))
		}
		f.add("kube_node_labels", map[string]string{"node": n.Name}).Samples = constant(f, start, stop, 1)
		if dra {
			// One ResourceSlice of GPUs for the node, in a pool named after it, as NVIDIA's driver publishes; and
			// the slice of its second driver, whose devices are no GPUs.
			f.add("kube_resourceslice_devices", map[string]string{"resourceslice": n.Name + "-gpu.nvidia.com-x4k9q", "driver": draDriver, "pool": n.Name, "node": n.Name}).
				Samples = constant(f, start, stop, float64(sl.Devices))
			f.add("kube_resourceslice_devices", map[string]string{"resourceslice": n.Name + "-compute-domain.nvidia.com-7hj2m", "driver": "compute-domain.nvidia.com", "pool": n.Name, "node": n.Name}).
				Samples = constant(f, start, stop, 2048)
		}
	}
	nodeOf := map[string]Node{}
	for _, n := range sc.Nodes {
		nodeOf[n.Name] = n
	}

	// The GPUs of the replica whose claim the next replicas share, and their series.
	type sharedGPU struct {
		index  int
		series []*Series
	}
	var sharedGPUs []sharedGPU
	for _, wl := range sc.Workloads {
		rs := wl.Name + "-7c9d8f"
		if wl.Kind == "Deployment" {
			f.add("kube_replicaset_owner", map[string]string{"namespace": wl.Namespace, "replicaset": rs, "owner_kind": "Deployment", "owner_name": wl.Name, "owner_is_controller": "true"}).
				Samples = constant(f, start, stop, 1)
		}
		for i, r := range wl.Replicas {
			pod := podName(wl, rs, i)
			from, to := start.Add(r.From), stop
			if r.To > 0 {
				to = start.Add(r.To)
			}
			pl := map[string]string{"namespace": wl.Namespace, "pod": pod}
			if wl.Claim == "" || wl.Claim == "extended" {
				f.add("kube_pod_container_resource_requests", copyLabels(pl, "container", "main", "node", r.Node, "resource", "nvidia_com_gpu", "unit", "integer")).
					Samples = constant(f, from, to, float64(r.GPUs))
			}
			f.add("kube_pod_info", copyLabels(pl, "node", r.Node, "uid", "uid-"+pod)).Samples = constant(f, from, to, 1)
			// The pod's ResourceClaim, and whether this replica is the one whose GPUs the others share.
			claim, first := "", true
			switch wl.Claim {
			case "own":
				claim = pod + "-gpu-" + suffix(pod)
			case "extended":
				claim = pod + "-extended-resources-" + suffix(pod)
			case "shared":
				claim, first = wl.Name+"-gpu", i == 0
			}
			switch wl.Claim {
			case "own":
				// The pod's reference to its claim, which kube-state-metrics exports with its pod metrics. A pod
				// given a claim for its nvidia.com/gpu request refers to none.
				f.add("kube_pod_resourceclaim_info", copyLabels(pl, "uid", "uid-"+pod, "claim_name", "gpu", "resourceclaim", claim, "resourceclaimtemplate", wl.Name+"-gpu")).
					Samples = constant(f, from, to, 1)
			case "shared":
				f.add("kube_pod_resourceclaim_info", copyLabels(pl, "uid", "uid-"+pod, "claim_name", "gpu", "resourceclaim", claim)).
					Samples = constant(f, from, to, 1)
			}
			if claim != "" {
				f.add("kube_resourceclaim_status_reserved_for", map[string]string{
					"namespace": wl.Namespace, "resourceclaim": claim, "consumer_resource": "pods", "consumer_name": pod, "consumer_uid": "uid-" + pod,
				}).Samples = constant(f, from, to, 1)
			}
			f.add("kube_pod_status_phase", copyLabels(pl, "phase", "Running")).Samples = constant(f, from, to, 1)
			// The Ready condition, as kube-state-metrics writes it: one series for each of true and false.
			readyTrue := f.add("kube_pod_status_ready", copyLabels(pl, "condition", "true"))
			readyFalse := f.add("kube_pod_status_ready", copyLabels(pl, "condition", "false"))
			f.each(from, to, func(t time.Time, _ int) {
				v := 1.0
				if wl.NeverReady || t.Before(from.Add(wl.NotReadyFor)) {
					v = 0
				}
				readyTrue.Samples = append(readyTrue.Samples, Sample{t, v})
				readyFalse.Samples = append(readyFalse.Samples, Sample{t, 1 - v})
			})
			// kube-state-metrics counts every container's restarts, 0 for most; a pod in CrashLoopBackOff stays
			// Running. The last termination's reason exists once a container has terminated.
			restarts := f.add("kube_pod_container_status_restarts_total", copyLabels(pl, "container", "main"))
			f.each(from, to, func(t time.Time, _ int) {
				// The count is reached at the window's end, where the scan reads it.
				done := math.Min(1, float64(t.Sub(from))/float64(sc.End.Sub(from)))
				restarts.Samples = append(restarts.Samples, Sample{t, math.Floor(done * float64(wl.Restarts))})
			})
			if wl.Terminated != "" {
				f.add("kube_pod_container_status_last_terminated_reason", copyLabels(pl, "container", "main", "reason", wl.Terminated)).
					Samples = constant(f, from, to, 1)
			}
			switch wl.Kind {
			case "Deployment":
				f.add("kube_pod_owner", copyLabels(pl, "owner_kind", "ReplicaSet", "owner_name", rs, "owner_is_controller", "true")).Samples = constant(f, from, to, 1)
			case "Job":
				f.add("kube_pod_owner", copyLabels(pl, "owner_kind", "Job", "owner_name", wl.Name, "owner_is_controller", "true")).Samples = constant(f, from, to, 1)
			}

			// One DCGM series per GPU, mapped to the pod. Prometheus scraped the exporter without honor_labels, so
			// the pod's labels arrive as exported_*, and namespace and pod name the exporter itself.
			n := nodeOf[r.Node]
			if first {
				sharedGPUs = sharedGPUs[:0]
			}
			for g := 0; g < r.GPUs; g++ {
				var idx int
				if first {
					idx = taken.take(r.Node, from, to)
				} else {
					idx = sharedGPUs[g].index
				}
				gl := map[string]string{
					"gpu": fmt.Sprint(idx), "UUID": fmt.Sprintf("GPU-%s-%d", r.Node, idx), "modelName": n.Model,
					"Hostname": r.Node, "namespace": "gpu-operator", "pod": "nvidia-dcgm-exporter-" + r.Node,
					"exported_namespace": wl.Namespace, "exported_pod": pod, "exported_container": "main",
				}
				if claim != "" {
					// The exporter started with --kubernetes-enable-dra names the claim and the device.
					gl["dra_claim_name"], gl["dra_claim_namespace"] = claim, wl.Namespace
					gl["dra_driver_name"], gl["dra_pool_name"], gl["dra_device_name"] = draDriver, r.Node, fmt.Sprintf("gpu-%d", idx)
				}
				if claim != "" && first {
					f.add("kube_resourceclaim_status_allocation_device_info", map[string]string{
						"namespace": wl.Namespace, "resourceclaim": claim, "request": "gpu", "driver": draDriver, "pool": r.Node,
						"device": fmt.Sprintf("gpu-%d", idx), "admin_access": "false",
					}).Samples = constant(f, from, to, 1)
				}
				if !first {
					// A GPU several pods share: the exporter repeats its series for each of them.
					for _, of := range sharedGPUs[g].series {
						f.add(of.Name, gl).Samples = of.Samples
					}
					continue
				}
				act := f.add("DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO", gl)
				mem := f.add("DCGM_FI_DEV_FB_USED_BYTES", gl)
				pw := f.add("DCGM_FI_DEV_BOARD_POWER_WATTS", gl)
				capacity := f.add("DCGM_FI_DEV_FB_CAPACITY_BYTES", gl)
				capacity.Samples = constant(f, from, to, n.MemoryBytes)
				sharedGPUs = append(sharedGPUs, sharedGPU{idx, []*Series{act, mem, pw, capacity}})
				untouched := g >= r.GPUs-wl.IdleGPUs
				f.each(from, to, func(t time.Time, _ int) {
					a := wl.Activity(t, rng)
					if untouched {
						a = 0
					}
					act.Samples = append(act.Samples, Sample{t, round(a)})
					used := 0.02
					if !untouched && wl.Kind == "Job" {
						used = 0.7 // a training job fills most of the GPUs it uses
					}
					if wl.Model != "" {
						used = 0.9 // inference servers reserve most of the memory up front
					}
					mem.Samples = append(mem.Samples, Sample{t, math.Round(n.MemoryBytes * used)})
					pw.Samples = append(pw.Samples, Sample{t, math.Round(60 + 600*a)})
				})
			}

			if wl.Server != "" && wl.Server != "tei" {
				sc.serve(f, wl, pl, from, to, rng)
				continue
			}
			if wl.Server == "tei" {
				// TEI: a queue gauge, a counter of answered requests by method, and the sum of its histogram of
				// input lengths. Each request in flight finishes in about 2 seconds.
				queue := f.add("te_queue_size", pl)
				done := f.add("te_request_success", copyLabels(pl, "method", "single"))
				batch := f.add("te_request_success", copyLabels(pl, "method", "batch"))
				tokens := f.add("te_request_input_length_sum", pl)
				totalDone, totalTokens := 0.0, 0.0
				f.each(from, to, func(t time.Time, _ int) {
					finished := math.Round(wl.Running(t, rng)) * sc.Scrape.Seconds() / 2
					totalDone += finished
					totalTokens += finished * wl.TokensPerRequest
					queue.Samples = append(queue.Samples, Sample{t, 0})
					done.Samples = append(done.Samples, Sample{t, math.Round(totalDone * 0.75)})
					batch.Samples = append(batch.Samples, Sample{t, math.Round(totalDone * 0.25)})
					tokens.Samples = append(tokens.Samples, Sample{t, math.Round(totalTokens)})
				})
				continue
			}
			if wl.Model == "" {
				continue
			}
			vl := copyLabels(pl, "model_name", wl.Model, "engine", "0")
			run := f.add("vllm:num_requests_running", vl)
			wait := f.add("vllm:num_requests_waiting", vl)
			kv := f.add("vllm:kv_cache_usage_perc", vl)
			gen := f.add("vllm:generation_tokens_total", vl)
			prompt := f.add("vllm:prompt_tokens_total", vl)
			done := f.add("vllm:request_success_total", copyLabels(vl, "finished_reason", "stop"))
			var awake *Series
			if wl.Awake != nil {
				awake = f.add("vllm:engine_sleep_state", copyLabels(vl, "sleep_state", "awake"))
			}
			totalGen, totalPrompt, totalDone := 0.0, 0.0, 0.0
			f.each(from, to, func(t time.Time, _ int) {
				running := math.Round(wl.Running(t, rng))
				run.Samples = append(run.Samples, Sample{t, running})
				wait.Samples = append(wait.Samples, Sample{t, 0})
				kv.Samples = append(kv.Samples, Sample{t, round(wl.KV(t, rng))})
				// Each running request finishes in about 20 seconds.
				finished := running * sc.Scrape.Seconds() / 20
				totalDone += finished
				totalGen += finished * wl.TokensPerRequest
				totalPrompt += finished * wl.TokensPerRequest * 3
				gen.Samples = append(gen.Samples, Sample{t, math.Round(totalGen)})
				prompt.Samples = append(prompt.Samples, Sample{t, math.Round(totalPrompt)})
				done.Samples = append(done.Samples, Sample{t, math.Round(totalDone)})
				if awake != nil {
					v := 0.0
					if wl.Awake(t) {
						v = 1
					}
					awake.Samples = append(awake.Samples, Sample{t, v})
				}
			})
		}
	}
	// The exporter reports every GPU of a node, held or not. A GPU no pod holds has no pod labels, and sits at
	// idle power with nothing in memory, unless work runs on it off the books.
	offBooks := map[string]map[int][]Unrequested{}
	for _, u := range sc.OffBooks {
		n := nodeOf[u.Node]
		from, to := start.Add(u.From), start.Add(u.To)
		for idx, left := n.GPUs-1, u.GPUs; idx >= 0 && left > 0; idx-- {
			if taken.free(u.Node, idx, from, to) {
				if offBooks[u.Node] == nil {
					offBooks[u.Node] = map[int][]Unrequested{}
				}
				offBooks[u.Node][idx] = append(offBooks[u.Node][idx], u)
				left--
			}
		}
	}
	for _, n := range sc.Nodes {
		for idx := 0; idx < n.GPUs; idx++ {
			gl := map[string]string{
				"gpu": fmt.Sprint(idx), "UUID": fmt.Sprintf("GPU-%s-%d", n.Name, idx), "modelName": n.Model,
				"Hostname": n.Name, "namespace": "gpu-operator", "pod": "nvidia-dcgm-exporter-" + n.Name,
			}
			var act, mem, pw, capacity []Sample
			f.each(start, stop, func(t time.Time, _ int) {
				if !taken.free(n.Name, idx, t, t.Add(time.Nanosecond)) {
					return
				}
				a := 0.0
				for _, u := range offBooks[n.Name][idx] {
					if !t.Before(start.Add(u.From)) && t.Before(start.Add(u.To)) {
						a = math.Max(0, u.Activity+(rng.Float64()-0.5)*u.Activity*0.1)
					}
				}
				used := 0.0
				if a > 0 {
					used = 0.6
				}
				act = append(act, Sample{t, round(a)})
				mem = append(mem, Sample{t, math.Round(n.MemoryBytes * used)})
				pw = append(pw, Sample{t, math.Round(60 + 600*a)})
				capacity = append(capacity, Sample{t, n.MemoryBytes})
			})
			if len(act) == 0 {
				continue
			}
			f.add("DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO", gl).Samples = act
			f.add("DCGM_FI_DEV_FB_USED_BYTES", gl).Samples = mem
			f.add("DCGM_FI_DEV_BOARD_POWER_WATTS", gl).Samples = pw
			f.add("DCGM_FI_DEV_FB_CAPACITY_BYTES", gl).Samples = capacity
		}
	}
	// Pods with administrative access to a GPU, all window long: they run, refer to their claim, and the claim is
	// allocated the device with admin access.
	for _, ac := range sc.AdminClaims {
		pl := map[string]string{"namespace": ac.Namespace, "pod": ac.Pod}
		claim := ac.Pod + "-gpu-admin-" + suffix(ac.Pod)
		f.add("kube_pod_info", copyLabels(pl, "node", ac.Node, "uid", "uid-"+ac.Pod)).Samples = constant(f, start, stop, 1)
		f.add("kube_pod_status_phase", copyLabels(pl, "phase", "Running")).Samples = constant(f, start, stop, 1)
		f.add("kube_pod_status_ready", copyLabels(pl, "condition", "true")).Samples = constant(f, start, stop, 1)
		f.add("kube_pod_resourceclaim_info", copyLabels(pl, "uid", "uid-"+ac.Pod, "claim_name", "gpu-admin", "resourceclaim", claim)).
			Samples = constant(f, start, stop, 1)
		f.add("kube_resourceclaim_status_reserved_for", map[string]string{
			"namespace": ac.Namespace, "resourceclaim": claim, "consumer_resource": "pods", "consumer_name": ac.Pod, "consumer_uid": "uid-" + ac.Pod,
		}).Samples = constant(f, start, stop, 1)
		f.add("kube_resourceclaim_status_allocation_device_info", map[string]string{
			"namespace": ac.Namespace, "resourceclaim": claim, "request": "gpu-admin", "driver": draDriver, "pool": ac.Node,
			"device": fmt.Sprintf("gpu-%d", ac.Device), "admin_access": "true",
		}).Samples = constant(f, start, stop, 1)
	}
	// Pods that wait for a node: Pending, marked unschedulable, their request on no node.
	for _, u := range sc.Unschedulable {
		pl := map[string]string{"namespace": u.Namespace, "pod": u.Job + "-0-q8wzr"}
		from, to := start.Add(u.From), start.Add(u.To)
		f.add("kube_pod_container_resource_requests", copyLabels(pl, "container", "main", "resource", "nvidia_com_gpu", "unit", "integer")).
			Samples = constant(f, from, to, float64(u.GPUs))
		f.add("kube_pod_status_phase", copyLabels(pl, "phase", "Pending")).Samples = constant(f, from, to, 1)
		f.add("kube_pod_status_phase", copyLabels(pl, "phase", "Running")).Samples = constant(f, from, to, 0)
		f.add("kube_pod_status_unschedulable", pl).Samples = constant(f, from, to, 1)
		f.add("kube_pod_owner", copyLabels(pl, "owner_kind", "Job", "owner_name", u.Job, "owner_is_controller", "true")).Samples = constant(f, from, to, 1)
	}
	// Node labels name the product too, as GPU Feature Discovery would.
	for _, s := range f.Series {
		if s.Name == "kube_node_labels" {
			s.Labels["label_nvidia_com_gpu_product"] = replaceSpaces(nodeOf[s.Labels["node"]].Model)
			for k, v := range sc.NodeLabels[s.Labels["node"]] {
				s.Labels[k] = v
			}
		}
	}
	return f
}

// slots hands out a node's GPUs by index: a pod takes the lowest index no other pod holds at any time it runs,
// as the device plugin gives a freed GPU to the next pod.
type slots map[string][]slot

type slot struct {
	index    int
	from, to time.Time
}

func (s slots) take(node string, from, to time.Time) int {
	for idx := 0; ; idx++ {
		if s.free(node, idx, from, to) {
			s[node] = append(s[node], slot{idx, from, to})
			return idx
		}
	}
}

// free reports whether no pod holds the node's GPU idx at any time from from to to.
func (s slots) free(node string, idx int, from, to time.Time) bool {
	for _, x := range s[node] {
		if x.index == idx && from.Before(x.to) && x.from.Before(to) {
			return false
		}
	}
	return true
}

// serve writes one replica's metrics for a model server other than vLLM and TEI, under the names and labels the
// server itself exports.
func (sc Scenario) serve(f *Fleet, wl Workload, pl map[string]string, from, to time.Time, rng *rand.Rand) {
	// Each request in flight finishes in about 20 seconds.
	finishedAt := func(t time.Time) float64 { return math.Round(wl.Running(t, rng)) * sc.Scrape.Seconds() / 20 }
	switch wl.Server {
	case "sglang":
		// SGLang labels every series with the model, and its counters also by whether the request streamed.
		ml := copyLabels(pl, "model_name", wl.Model)
		run := f.add("sglang:num_running_reqs", ml)
		queue := f.add("sglang:num_queue_reqs", ml)
		kv := f.add("sglang:token_usage", ml)
		counters := map[string][2]*Series{}
		for _, name := range []string{"sglang:generation_tokens_total", "sglang:prompt_tokens_total", "sglang:num_requests_total"} {
			counters[name] = [2]*Series{f.add(name, copyLabels(ml, "is_streaming", "true")), f.add(name, copyLabels(ml, "is_streaming", "false"))}
		}
		done := 0.0
		f.each(from, to, func(t time.Time, _ int) {
			running := math.Round(wl.Running(t, rng))
			run.Samples = append(run.Samples, Sample{t, running})
			queue.Samples = append(queue.Samples, Sample{t, 0})
			kv.Samples = append(kv.Samples, Sample{t, round(wl.KV(t, rng))})
			done += running * sc.Scrape.Seconds() / 20
			// Four requests in five stream.
			for name, per := range map[string]float64{"sglang:generation_tokens_total": wl.TokensPerRequest, "sglang:prompt_tokens_total": wl.TokensPerRequest * 3, "sglang:num_requests_total": 1} {
				counters[name][0].Samples = append(counters[name][0].Samples, Sample{t, math.Round(done * per * 0.8)})
				counters[name][1].Samples = append(counters[name][1].Samples, Sample{t, math.Round(done * per * 0.2)})
			}
		})
	case "tgi":
		// TGI: gauges of the running batch and the queue, a counter of answered requests, and the sums of its
		// histograms of generated tokens and input lengths. No label names the model.
		batch := f.add("tgi_batch_current_size", pl)
		queue := f.add("tgi_queue_size", pl)
		ok := f.add("tgi_request_success", pl)
		gen := f.add("tgi_request_generated_tokens_sum", pl)
		in := f.add("tgi_request_input_length_sum", pl)
		done := 0.0
		f.each(from, to, func(t time.Time, _ int) {
			batch.Samples = append(batch.Samples, Sample{t, math.Round(wl.Running(t, rng))})
			queue.Samples = append(queue.Samples, Sample{t, 0})
			done += finishedAt(t)
			ok.Samples = append(ok.Samples, Sample{t, math.Round(done)})
			gen.Samples = append(gen.Samples, Sample{t, math.Round(done * wl.TokensPerRequest)})
			in.Samples = append(in.Samples, Sample{t, math.Round(done * wl.TokensPerRequest * 3)})
		})
	case "llamacpp":
		// llama-server: slots processing and requests deferred, and counters of tokens. It counts no requests.
		busy := f.add("llamacpp:requests_processing", pl)
		deferred := f.add("llamacpp:requests_deferred", pl)
		gen := f.add("llamacpp:tokens_predicted_total", pl)
		in := f.add("llamacpp:prompt_tokens_total", pl)
		done := 0.0
		f.each(from, to, func(t time.Time, _ int) {
			busy.Samples = append(busy.Samples, Sample{t, math.Round(wl.Running(t, rng))})
			deferred.Samples = append(deferred.Samples, Sample{t, 0})
			done += finishedAt(t)
			gen.Samples = append(gen.Samples, Sample{t, math.Round(done * wl.TokensPerRequest)})
			in.Samples = append(in.Samples, Sample{t, math.Round(done * wl.TokensPerRequest * 3)})
		})
	case "triton":
		// Triton: a counter of answered requests and a gauge of pending ones for each model and version. Three
		// requests in four go to the first model.
		type model struct {
			ok, pending *Series
			share       float64
		}
		var models []model
		for _, m := range []struct {
			name  string
			share float64
		}{{wl.Model, 0.75}, {wl.Model + "-preprocess", 0.25}} {
			ml := copyLabels(pl, "model", m.name, "version", "1")
			models = append(models, model{f.add("nv_inference_request_success", ml), f.add("nv_inference_pending_request_count", ml), m.share})
		}
		done := 0.0
		f.each(from, to, func(t time.Time, _ int) {
			done += finishedAt(t)
			for _, m := range models {
				m.ok.Samples = append(m.ok.Samples, Sample{t, math.Round(done * m.share)})
				m.pending.Samples = append(m.pending.Samples, Sample{t, 0})
			}
		})
	default:
		panic("synth: unknown model server " + wl.Server)
	}
}

// draDriver is the driver name of NVIDIA's DRA driver for GPUs.
const draDriver = "gpu.nvidia.com"

// suffix is five characters that depend on the name, like the ones the API server appends to a generated name.
func suffix(name string) string {
	const letters = "bcdfghjklmnpqrstvwxz2456789"
	h := uint32(2166136261)
	for i := 0; i < len(name); i++ {
		h = (h ^ uint32(name[i])) * 16777619
	}
	out := make([]byte, 5)
	for i := range out {
		out[i] = letters[h%uint32(len(letters))]
		h /= uint32(len(letters))
	}
	return string(out)
}

func podName(wl Workload, rs string, i int) string {
	switch wl.Kind {
	case "Deployment":
		return fmt.Sprintf("%s-%c%c%c%c%c", rs, 'a'+i, 'x', 'k', 'q'+i%3, 'z')
	case "Job":
		return fmt.Sprintf("%s-%d-bx7kq", wl.Name, i)
	}
	return wl.Name
}

func constant(f *Fleet, from, to time.Time, v float64) []Sample {
	var out []Sample
	f.each(from, to, func(t time.Time, _ int) { out = append(out, Sample{t, v}) })
	return out
}

func round(v float64) float64 { return math.Round(v*1e4) / 1e4 }

func replaceSpaces(s string) string {
	out := []rune(s)
	for i, r := range out {
		if r == ' ' {
			out[i] = '-'
		}
	}
	return string(out)
}
