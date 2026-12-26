package fleet

import (
	"fmt"
	"sort"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
)

// Engine kinds.
const (
	VLLM   = "vllm"
	SGLang = "sglang"
	TGI    = "tgi"
	// LlamaCpp is llama.cpp's llama-server.
	LlamaCpp = "llamacpp"
	// TEI is Hugging Face Text Embeddings Inference.
	TEI = "tei"
	// Triton is NVIDIA Triton Inference Server.
	Triton = "triton"
)

// Load is a serving engine's load at one step.
type Load struct {
	Running float64
	// KV is the share of the KV cache in use; HasKV is false when the engine did not report it at that step.
	KV    float64
	HasKV bool
	// Asleep is true when the engine reported being in sleep mode at that step.
	Asleep bool
	// Finished is the requests the engine finished in the step that ends here (the tokens it generated, for a
	// server that counts no requests); HasFinished is false when that counter was not collected step by step,
	// as in snapshots recorded before 0.2.0.
	Finished    float64
	HasFinished bool
}

// Idle reports whether the engine did nothing at this step: no request running, and none finished since the
// step before, when that is known.
func (l Load) Idle() bool { return l.Running == 0 && (!l.HasFinished || l.Finished == 0) }

// Engine is what a pod's inference server reported about its own work.
type Engine struct {
	Kind  string `json:"kind"`
	Model string `json:"model"`
	// Running and Waiting are requests in the batch and in the queue, summed over the pod's data-parallel engines.
	Running Stats `json:"running"`
	Waiting Stats `json:"waiting"`
	// BusyShare is the share of the steps the pod held GPUs with at least one request running.
	BusyShare float64 `json:"busy_share"`
	// KV is the share of the KV cache in use, averaged over the pod's engines.
	KV Stats `json:"kv"`
	// AwakeShare is the share of steps the engine was awake; nil when the engine does not report sleep mode.
	AwakeShare *float64 `json:"awake_share,omitempty"`
	// GenerationTokens, PromptTokens and Requests are counted over the window; HasCounts is false when the
	// engine's counters were missing, and CountsRequests when the server has no counter of requests at all.
	GenerationTokens float64 `json:"generation_tokens"`
	PromptTokens     float64 `json:"prompt_tokens"`
	Requests         float64 `json:"requests"`
	HasCounts        bool    `json:"has_counts"`
	CountsRequests   bool    `json:"counts_requests"`
	// Steps is the load at each step the pod held GPUs, keyed by Unix milliseconds.
	Steps map[int64]Load `json:"-"`
}

// enginePod returns the pod a serving engine's series was scraped from. The engine exports no pod label of its
// own, so this is the scrape's target labels: namespace and pod from a PodMonitor or ServiceMonitor, or the
// kubernetes_* names older scrape configs use.
func enginePod(l prom.Labels) (PodKey, bool) {
	for _, pair := range [][2]string{{"namespace", "pod"}, {"kubernetes_namespace", "kubernetes_pod_name"}, {"k8s_namespace_name", "k8s_pod_name"}, {"namespace", "pod_name"}} {
		if ns, pod := l[pair[0]], l[pair[1]]; ns != "" && pod != "" {
			return PodKey{ns, pod}, true
		}
	}
	return PodKey{}, false
}

// combine merges an engine's series for one pod at one step. vLLM reports one series per data-parallel engine
// (the engine label), whose requests add up; SGLang repeats the scheduler's numbers on every tensor-parallel
// rank, so its series are not added. Duplicate scrapes of the same engine are collapsed either way.
func combine(kind string, series []prom.Series, sum bool) map[int64]float64 {
	// Most pods have one series: its points are the answer.
	if len(series) == 1 {
		out := make(map[int64]float64, len(series[0].Points))
		for _, pt := range series[0].Points {
			if !isNaN(pt.V) {
				out[pt.T] = pt.V
			}
		}
		return out
	}
	size := 0
	for _, s := range series {
		if len(s.Points) > size {
			size = len(s.Points)
		}
	}
	groups := map[string]map[int64]float64{}
	for _, s := range series {
		g := s.Labels["engine"]
		if kind == SGLang {
			g = ""
		}
		m := groups[g]
		if m == nil {
			m = make(map[int64]float64, size)
			groups[g] = m
		}
		for _, pt := range s.Points {
			if isNaN(pt.V) {
				continue
			}
			if cur, ok := m[pt.T]; !ok || pt.V > cur {
				m[pt.T] = pt.V
			}
		}
	}
	out := make(map[int64]float64, size)
	count := map[int64]int{}
	// The engines in name order: a sum of three engines' floats differs in its last digit with the order.
	for _, g := range sortedKeys(groups) {
		for t, v := range groups[g] {
			if sum {
				out[t] += v
			} else {
				out[t] += v
				count[t]++
			}
		}
	}
	if !sum {
		for t := range out {
			out[t] /= float64(count[t])
		}
	}
	return out
}

// EngineSpec describes one kind of inference server gpucost reads: its name, and the signals that carry its
// numbers. A signal the server has no metric for is left empty.
type EngineSpec struct {
	Kind string
	// Name is how reports spell the server.
	Name string
	// Probe is a metric every scrape of the server has: finding it without a GPU pod's labels means the scrape
	// does not say which pod it came from.
	Probe string
	// Range signals: requests running and waiting, KV cache use, awake or asleep, requests finished per step.
	Running, Waiting, KV, Awake, Finished string
	// Instant signals, counted over the window.
	GenerationTokens, PromptTokens, Requests string
	// ModelLabel is the label that names the model on the server's series; model_name when empty.
	ModelLabel string
}

// Engines lists the inference servers gpucost reads, in the order they are tried.
var Engines = []EngineSpec{
	{
		Kind: VLLM, Name: "vLLM", Probe: "vllm:num_requests_running",
		Running: "vllm_running", Waiting: "vllm_waiting", KV: "vllm_kv_usage", Awake: "vllm_awake", Finished: "vllm_finished",
		GenerationTokens: "vllm_generation_tokens", PromptTokens: "vllm_prompt_tokens", Requests: "vllm_requests",
	},
	{
		Kind: SGLang, Name: "SGLang", Probe: "sglang:num_running_reqs",
		Running: "sglang_running", Waiting: "sglang_waiting", KV: "sglang_kv_usage", Finished: "sglang_finished",
		GenerationTokens: "sglang_generation_tokens", PromptTokens: "sglang_prompt_tokens", Requests: "sglang_requests",
	},
	{
		// Hugging Face Text Generation Inference: no KV cache gauge and no model label.
		Kind: TGI, Name: "TGI", Probe: "tgi_batch_current_size",
		Running: "tgi_running", Waiting: "tgi_waiting", Finished: "tgi_finished",
		GenerationTokens: "tgi_generation_tokens", PromptTokens: "tgi_prompt_tokens", Requests: "tgi_requests",
	},
	{
		// llama.cpp's llama-server counts tokens and not requests: a step it generated a token in is a step it
		// worked in.
		Kind: LlamaCpp, Name: "llama.cpp", Probe: "llamacpp:requests_processing",
		Running: "llamacpp_running", Waiting: "llamacpp_waiting", Finished: "llamacpp_finished",
		GenerationTokens: "llamacpp_generation_tokens", PromptTokens: "llamacpp_prompt_tokens",
	},
	{
		// Hugging Face Text Embeddings Inference: embeddings, rerankers and classifiers. It has a queue gauge but
		// none of requests running, and its tokens are all input.
		Kind: TEI, Name: "TEI", Probe: "te_queue_size",
		Waiting: "tei_waiting", Finished: "tei_finished",
		PromptTokens: "tei_prompt_tokens", Requests: "tei_requests",
	},
	{
		// NVIDIA Triton Inference Server: one server, often several models, each with its own series. It counts
		// requests and no tokens. With its vLLM backend it also exports vLLM's metrics, and the pod is then read
		// as vLLM, which comes first.
		Kind: Triton, Name: "Triton", Probe: "nv_inference_request_success", ModelLabel: "model",
		Waiting: "triton_waiting", Finished: "triton_finished",
		Requests: "triton_requests",
	},
}

// EngineName is how reports spell an engine kind.
func EngineName(kind string) string {
	for _, e := range Engines {
		if e.Kind == kind {
			return e.Name
		}
	}
	return kind
}

// EngineNames lists the servers by name, as in "vLLM or SGLang".
func EngineNames() string {
	out := ""
	for i, e := range Engines {
		switch {
		case i == 0:
		case i == len(Engines)-1:
			out += " or "
		default:
			out += ", "
		}
		out += e.Name
	}
	return out
}

// attachEngines joins each inference server's metrics to the pods that serve them.
func (f *Fleet) attachEngines(s *snapshot.Snapshot) {
	found := 0
	for _, set := range Engines {
		byPod := func(name string) map[PodKey][]prom.Series {
			out := map[PodKey][]prom.Series{}
			if name == "" {
				return out
			}
			for _, series := range s.Range[name] {
				if key, ok := enginePod(series.Labels); ok {
					out[key] = append(out[key], series)
				}
			}
			return out
		}
		running, waiting, kv, finished := byPod(set.Running), byPod(set.Waiting), byPod(set.KV), byPod(set.Finished)
		// A server with no gauge of running requests is found by the requests it finished per step.
		primary, gauge := running, set.Running != ""
		if !gauge {
			primary = finished
			found += len(s.Range[set.Finished])
		}
		found += len(s.Range[set.Running])
		awake := byPod(set.Awake)
		modelLabel := set.ModelLabel
		if modelLabel == "" {
			modelLabel = "model_name"
		}
		// A pod's count is the sum over its engines and models. The same counter scraped twice (two jobs, two
		// Prometheus replicas) arrives as two samples of one engine and model: they are one count, the larger,
		// as combine has it for the series.
		counts := func(name string) map[PodKey]float64 {
			type part struct {
				pod           PodKey
				engine, model string
			}
			partOf := func(l prom.Labels) (part, bool) {
				key, ok := enginePod(l)
				p := part{pod: key, engine: l["engine"], model: l[modelLabel]}
				if set.Kind == SGLang {
					p.engine = ""
				}
				return p, ok
			}
			most := map[part]float64{}
			for _, smp := range s.Instant[name] {
				if p, ok := partOf(smp.Labels); ok && !isNaN(smp.Value) {
					if cur, seen := most[p]; !seen || smp.Value > cur {
						most[p] = smp.Value
					}
				}
			}
			// Added up in the order the samples came, each part once: a sum over the map would differ in its
			// last digits from run to run.
			out := map[PodKey]float64{}
			for _, smp := range s.Instant[name] {
				if p, ok := partOf(smp.Labels); ok && !isNaN(smp.Value) {
					if v, left := most[p]; left {
						out[p.pod] += v
						delete(most, p)
					}
				}
			}
			return out
		}
		gen, prompt, reqs := counts(set.GenerationTokens), counts(set.PromptTokens), counts(set.Requests)
		haveCounts := false
		for _, name := range []string{set.GenerationTokens, set.PromptTokens, set.Requests} {
			if _, ok := s.Instant[name]; ok && name != "" {
				haveCounts = true
			}
		}

		// The models each pod's series name: on the load series, or on the request counts of a server that
		// has one series per model.
		models := map[PodKey]map[string]bool{}
		name := func(l prom.Labels) {
			key, ok := enginePod(l)
			if m := l[modelLabel]; ok && m != "" {
				if models[key] == nil {
					models[key] = map[string]bool{}
				}
				models[key][m] = true
			}
		}
		for _, rs := range primary {
			for _, series := range rs {
				name(series.Labels)
			}
		}
		for _, smp := range s.Instant[set.Requests] {
			name(smp.Labels)
		}

		for key := range primary {
			pod := f.Pods[key]
			// A pod an earlier server in the list already claimed keeps it: Triton with its vLLM backend
			// exports both servers' metrics, and vLLM's say more.
			if pod == nil || pod.Engine != nil {
				continue
			}
			e := &Engine{Kind: set.Kind, Steps: make(map[int64]Load, len(pod.held)), Model: modelText(models[key])}
			run := combine(set.Kind, running[key], true)
			wait := combine(set.Kind, waiting[key], true)
			use := combine(set.Kind, kv[key], false)
			done := combine(set.Kind, finished[key], true)
			var runV, waitV, kvV, doneV []float64
			for t := range pod.held {
				l := Load{}
				if v, ok := run[t]; ok {
					l.Running = v
					runV = append(runV, v)
				}
				if v, ok := wait[t]; ok {
					waitV = append(waitV, v)
				}
				if v, ok := use[t]; ok {
					l.KV, l.HasKV = v, true
					kvV = append(kvV, v)
				}
				_, known := run[t]
				if v, ok := done[t]; ok {
					l.Finished, l.HasFinished = v, true
					doneV = append(doneV, v)
					known = known || !gauge
				}
				if known {
					e.Steps[t] = l
				}
			}
			e.Running, e.Waiting, e.KV = Summarize(runV), Summarize(waitV), Summarize(kvV)
			e.BusyShare = ShareAbove(runV, 0)
			if !gauge {
				// The share of steps the server answered a request in: an upper bound on the time it was
				// busy, since one short request marks its whole step.
				e.BusyShare = ShareAbove(doneV, 0)
			}
			if a := awake[key]; len(a) > 0 {
				aw := combine(set.Kind, a, false)
				var awV []float64
				for t := range pod.held {
					if v, ok := aw[t]; ok {
						awV = append(awV, v)
					}
				}
				if len(awV) > 0 {
					share := ShareAbove(awV, 0.5)
					e.AwakeShare = &share
				}
				for t, v := range aw {
					if l, ok := e.Steps[t]; ok && v < 0.5 {
						l.Asleep = true
						e.Steps[t] = l
					}
				}
			}
			if haveCounts {
				e.HasCounts = true
				e.CountsRequests = set.Requests != ""
				e.GenerationTokens, e.PromptTokens, e.Requests = gen[key], prompt[key], reqs[key]
			}
			pod.Engine = e
		}
	}
	serving := 0
	for _, p := range f.Pods {
		if p.Engine != nil {
			serving++
		}
	}
	if serving == 0 && len(f.Pods) > 0 && found > 0 {
		f.note("%s metrics were found, but none carry the namespace and pod of a GPU pod: scrape the "+
			"servers with a PodMonitor or ServiceMonitor so their series are labelled with their pod", EngineNames())
	}
}

// modelText names the models a pod's series carry: the one model, or how many when the server holds several.
func modelText(names map[string]bool) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		for n := range names {
			return n
		}
	}
	return fmt.Sprintf("%d models", len(names))
}

// Measured reports whether the engine reported its load at any step the pod held GPUs.
func (e *Engine) Measured() bool { return len(e.Steps) > 0 }

// HasGauge reports whether this kind of server has a gauge of the requests it is running. Without one, its load
// is read from the requests it finished in each step.
func (e *Engine) HasGauge() bool { return specOf(e.Kind).Running != "" }

// ReportsKV reports whether this kind of server has a gauge of its KV cache use.
func (e *Engine) ReportsKV() bool { return specOf(e.Kind).KV != "" }

// Generates reports whether this kind of server counts generated tokens; an embeddings server does not.
func (e *Engine) Generates() bool { return specOf(e.Kind).GenerationTokens != "" }

func specOf(kind string) EngineSpec {
	for _, e := range Engines {
		if e.Kind == kind {
			return e
		}
	}
	return EngineSpec{}
}

// Timeline returns the engine's load at each step, in time order.
func (e *Engine) Timeline() []int64 {
	ts := make([]int64, 0, len(e.Steps))
	for t := range e.Steps {
		ts = append(ts, t)
	}
	sort.Slice(ts, func(i, j int) bool { return ts[i] < ts[j] })
	return ts
}
