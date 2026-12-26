package fleet

import (
	"strings"
	"testing"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/signals"
)

func TestAttachVLLM(t *testing.T) {
	s, ts := newSnap(t)
	s.Range["pod_gpu_requests"] = []prom.Series{
		{Labels: prom.Labels{"namespace": "ml", "pod": "llama-0", "resource": "nvidia_com_gpu"}, Points: points(ts, 2, 2, 2, 2)},
	}
	pod := func(extra prom.Labels) prom.Labels {
		l := prom.Labels{"namespace": "ml", "pod": "llama-0", "model_name": "meta-llama/Llama-3.1-8B-Instruct"}
		for k, v := range extra {
			l[k] = v
		}
		return l
	}
	s.Range["vllm_running"] = []prom.Series{
		// Two data-parallel engines: their requests add up.
		{Labels: pod(prom.Labels{"engine": "0"}), Points: points(ts, 0, 2, 4, 0, 9)},
		{Labels: pod(prom.Labels{"engine": "1"}), Points: points(ts, 0, 1, 2, 0, 9)},
		// The same engine scraped twice is not counted twice.
		{Labels: pod(prom.Labels{"engine": "1", "job": "dup"}), Points: points(ts, 0, 1, 2, 0, 9)},
	}
	s.Range["vllm_kv_usage"] = []prom.Series{
		{Labels: pod(prom.Labels{"engine": "0"}), Points: points(ts, 0, 0.2, 0.6, 0)},
		{Labels: pod(prom.Labels{"engine": "1"}), Points: points(ts, 0, 0.4, 0.2, 0)},
	}
	s.Range["vllm_awake"] = []prom.Series{{Labels: pod(nil), Points: points(ts, 1, 1, 1, 0)}}
	s.Instant["vllm_generation_tokens"] = []prom.Sample{
		{Labels: pod(prom.Labels{"engine": "0"}), Value: 1000},
		{Labels: pod(prom.Labels{"engine": "1"}), Value: 500},
	}
	s.Instant["vllm_requests"] = []prom.Sample{{Labels: pod(nil), Value: 12}}

	f := Build(s)
	e := f.Pods[PodKey{"ml", "llama-0"}].Engine
	if e == nil {
		t.Fatal("no engine attached")
	}
	if e.Kind != VLLM || e.Model != "meta-llama/Llama-3.1-8B-Instruct" {
		t.Errorf("engine = %+v", e)
	}
	// Running per held step: 0, 3, 6, 0 (the fifth point is after the pod stopped).
	if e.Running.Max != 6 || e.Running.N != 4 || e.BusyShare != 0.5 {
		t.Errorf("running = %+v, busy %v", e.Running, e.BusyShare)
	}
	// KV averaged across engines: 0, 0.3, 0.4, 0.
	if !close(e.KV.Max, 0.4) {
		t.Errorf("kv = %+v", e.KV)
	}
	if e.AwakeShare == nil || *e.AwakeShare != 0.75 {
		t.Errorf("awake = %v", e.AwakeShare)
	}
	if !e.HasCounts || !e.CountsRequests || e.GenerationTokens != 1500 || e.Requests != 12 {
		t.Errorf("counts = %+v", e)
	}
	if got := e.Timeline(); len(got) != 4 || got[0] != ts[0] {
		t.Errorf("timeline = %v", got)
	}
}

// A server scraped twice, by two jobs or two Prometheus replicas behind one query endpoint, has every counter
// twice. Its gauges are collapsed; its tokens and requests were added up, so the model read as having produced
// twice its tokens at half the cost of each.
func TestCountersScrapedTwiceAreCountedOnce(t *testing.T) {
	s, ts := newSnap(t)
	s.Range["pod_gpu_requests"] = []prom.Series{
		{Labels: prom.Labels{"namespace": "ml", "pod": "llama-0", "resource": "nvidia_com_gpu"}, Points: points(ts, 2, 2, 2, 2)},
		{Labels: prom.Labels{"namespace": "vision", "pod": "triton-0", "resource": "nvidia_com_gpu"}, Points: points(ts, 1, 1, 1, 1)},
	}
	vllm := func(engine, replica string) prom.Labels {
		return prom.Labels{"namespace": "ml", "pod": "llama-0", "model_name": "llama", "engine": engine, "prometheus_replica": replica}
	}
	s.Range["vllm_running"] = []prom.Series{
		{Labels: vllm("0", "a"), Points: points(ts, 1, 1, 1, 1)}, {Labels: vllm("0", "b"), Points: points(ts, 1, 1, 1, 1)},
		{Labels: vllm("1", "a"), Points: points(ts, 1, 1, 1, 1)}, {Labels: vllm("1", "b"), Points: points(ts, 1, 1, 1, 1)},
	}
	// Two data-parallel engines, each seen by both replicas; the replicas' increases differ by a scrape.
	s.Instant["vllm_generation_tokens"] = []prom.Sample{
		{Labels: vllm("0", "a"), Value: 1000}, {Labels: vllm("0", "b"), Value: 998},
		{Labels: vllm("1", "a"), Value: 500}, {Labels: vllm("1", "b"), Value: 500},
	}
	s.Instant["vllm_prompt_tokens"] = []prom.Sample{{Labels: vllm("0", "a"), Value: 300}, {Labels: vllm("0", "b"), Value: 300}}
	s.Instant["vllm_requests"] = []prom.Sample{{Labels: vllm("0", "a"), Value: 12}, {Labels: vllm("0", "b"), Value: 12}}
	// Triton has a series for each model, which do add up, and each of them twice.
	triton := func(model, job string) prom.Labels {
		return prom.Labels{"namespace": "vision", "pod": "triton-0", "model": model, "job": job}
	}
	s.Range["triton_finished"] = []prom.Series{{Labels: prom.Labels{"namespace": "vision", "pod": "triton-0"}, Points: points(ts, 9, 0, 0, 4)}}
	s.Instant["triton_requests"] = []prom.Sample{
		{Labels: triton("detector", "triton"), Value: 100}, {Labels: triton("detector", "triton-canary"), Value: 100},
		{Labels: triton("ocr", "triton"), Value: 30}, {Labels: triton("ocr", "triton-canary"), Value: 30},
	}
	f := Build(s)
	if e := f.Pods[PodKey{"ml", "llama-0"}].Engine; e == nil || e.GenerationTokens != 1500 || e.PromptTokens != 300 || e.Requests != 12 {
		t.Errorf("vLLM scraped twice: %+v, want 1500 generated, 300 read, 12 requests", e)
	}
	if e := f.Pods[PodKey{"vision", "triton-0"}].Engine; e == nil || e.Requests != 130 || e.Model != "2 models" {
		t.Errorf("Triton scraped twice: %+v, want 130 requests of 2 models", e)
	}
}

func TestSGLangRanksAreNotAdded(t *testing.T) {
	s, ts := newSnap(t)
	s.Range["pod_gpu_requests"] = []prom.Series{
		{Labels: prom.Labels{"kubernetes_namespace": "x", "namespace": "ml", "pod": "sgl-0", "resource": "nvidia_com_gpu"}, Points: points(ts, 4, 4)},
	}
	s.Range["sglang_running"] = []prom.Series{
		{Labels: prom.Labels{"kubernetes_namespace": "ml", "kubernetes_pod_name": "sgl-0", "tp_rank": "0"}, Points: points(ts, 5, 7)},
		{Labels: prom.Labels{"kubernetes_namespace": "ml", "kubernetes_pod_name": "sgl-0", "tp_rank": "1"}, Points: points(ts, 5, 7)},
	}
	f := Build(s)
	e := f.Pods[PodKey{"ml", "sgl-0"}].Engine
	if e == nil || e.Kind != SGLang || e.Running.Max != 7 {
		t.Fatalf("engine = %+v", e)
	}
	if e.HasCounts || e.AwakeShare != nil {
		t.Errorf("counts or sleep state invented: %+v", e)
	}
}

func TestEngineOnPodWithoutGPUsIsIgnored(t *testing.T) {
	s, ts := newSnap(t)
	s.Range["vllm_running"] = []prom.Series{{Labels: prom.Labels{"namespace": "ml", "pod": "cpu-only"}, Points: points(ts, 1)}}
	if f := Build(s); len(f.Pods) != 0 {
		t.Errorf("pods = %v", f.Pods)
	}
}

// A gauge sampled once a step misses a request that came and went between samples; the per-step counter does
// not, so a step with nothing running is idle only when nothing finished in it either.
func TestStepIsIdleOnlyWhenNothingFinished(t *testing.T) {
	s, ts := newSnap(t)
	l := prom.Labels{"namespace": "ml", "pod": "qwen-0"}
	s.Range["pod_gpu_requests"] = []prom.Series{{Labels: prom.Labels{"namespace": "ml", "pod": "qwen-0", "resource": "nvidia_com_gpu"}, Points: points(ts, 1, 1, 1, 1)}}
	s.Range["vllm_running"] = []prom.Series{{Labels: l, Points: points(ts, 0, 0, 2, 0)}}
	s.Range["vllm_finished"] = []prom.Series{
		{Labels: prom.Labels{"namespace": "ml", "pod": "qwen-0", "engine": "0"}, Points: points(ts, 0, 3, 5, 0)},
		{Labels: prom.Labels{"namespace": "ml", "pod": "qwen-0", "engine": "1"}, Points: points(ts, 0, 1, 0, 0)},
	}
	e := Build(s).Pods[PodKey{"ml", "qwen-0"}].Engine
	var idle []bool
	for _, at := range e.Timeline() {
		idle = append(idle, e.Steps[at].Idle())
	}
	if len(idle) != 4 || !idle[0] || idle[1] || idle[2] || !idle[3] {
		t.Errorf("idle steps = %v, want only the first and last", idle)
	}
	if got := e.Steps[ts[1]]; got.Finished != 4 || !got.HasFinished {
		t.Errorf("the engines' finished requests add up: %+v", got)
	}

	// Without the counter (a snapshot from 0.1.0), the gauge alone decides.
	delete(s.Range, "vllm_finished")
	e = Build(s).Pods[PodKey{"ml", "qwen-0"}].Engine
	if got := e.Steps[ts[1]]; got.HasFinished || !got.Idle() {
		t.Errorf("without the counter: %+v", got)
	}
}

// TestEngineSpecsNameRealSignals checks every signal an engine spec names is in the catalogue with the right
// kind, and carries the engine's prefix: the analysis tells an optional engine's signals by it.
func TestEngineSpecsNameRealSignals(t *testing.T) {
	for _, e := range Engines {
		if e.Name == "" || e.Probe == "" || EngineName(e.Kind) != e.Name {
			t.Errorf("%s: name %q, probe %q", e.Kind, e.Name, e.Probe)
		}
		check := func(name string, kind signals.Kind) {
			if name == "" {
				return
			}
			sig, ok := signals.ByName(name)
			if !ok || sig.Kind != kind || !strings.HasPrefix(name, e.Kind+"_") {
				t.Errorf("%s: signal %q: found %v, kind %v", e.Kind, name, ok, sig.Kind)
			}
		}
		for _, n := range []string{e.Running, e.Waiting, e.KV, e.Awake, e.Finished} {
			check(n, signals.Range)
		}
		for _, n := range []string{e.GenerationTokens, e.PromptTokens, e.Requests} {
			check(n, signals.Instant)
		}
		probed := false
		for _, m := range signals.Metrics() {
			probed = probed || m == e.Probe
		}
		if !probed {
			t.Errorf("%s: probe %q is not a metric gpucost asks for", e.Kind, e.Probe)
		}
	}
	if got := EngineNames(); got != "vLLM, SGLang, TGI, llama.cpp, TEI or Triton" {
		t.Errorf("EngineNames() = %q", got)
	}
}

func TestAttachTGI(t *testing.T) {
	s, ts := newSnap(t)
	l := prom.Labels{"namespace": "ml", "pod": "zephyr-0", "job": "tgi"}
	s.Range["pod_gpu_requests"] = []prom.Series{{Labels: prom.Labels{"namespace": "ml", "pod": "zephyr-0", "resource": "nvidia_com_gpu"}, Points: points(ts, 1, 1, 1, 1)}}
	s.Range["tgi_running"] = []prom.Series{{Labels: l, Points: points(ts, 0, 4, 2, 0)}}
	s.Range["tgi_waiting"] = []prom.Series{{Labels: l, Points: points(ts, 0, 3, 0, 0)}}
	s.Range["tgi_finished"] = []prom.Series{{Labels: l, Points: points(ts, 0, 10, 6, 1)}}
	s.Instant["tgi_generation_tokens"] = []prom.Sample{{Labels: l, Value: 4200}}
	s.Instant["tgi_prompt_tokens"] = []prom.Sample{{Labels: l, Value: 9000}}
	s.Instant["tgi_requests"] = []prom.Sample{{Labels: l, Value: 17}}
	e := Build(s).Pods[PodKey{"ml", "zephyr-0"}].Engine
	if e == nil || e.Kind != TGI || e.Model != "" {
		t.Fatalf("engine = %+v", e)
	}
	if e.Running.Max != 4 || e.Waiting.Max != 3 || e.BusyShare != 0.5 || e.KV.Measured() {
		t.Errorf("load = running %+v, waiting %+v, busy %v, kv %+v", e.Running, e.Waiting, e.BusyShare, e.KV)
	}
	if !e.HasCounts || e.GenerationTokens != 4200 || e.PromptTokens != 9000 || e.Requests != 17 {
		t.Errorf("counts = %+v", e)
	}
	// The last step had nothing in the batch, yet a request finished in it: not idle.
	if e.Steps[ts[3]].Idle() || !e.Steps[ts[0]].Idle() {
		t.Errorf("steps = %+v", e.Steps)
	}
}

func TestAttachLlamaCpp(t *testing.T) {
	s, ts := newSnap(t)
	l := prom.Labels{"namespace": "edge", "pod": "gemma-0"}
	s.Range["pod_gpu_requests"] = []prom.Series{{Labels: prom.Labels{"namespace": "edge", "pod": "gemma-0", "resource": "nvidia_com_gpu"}, Points: points(ts, 1, 1, 1, 1)}}
	s.Range["llamacpp_running"] = []prom.Series{{Labels: l, Points: points(ts, 0, 2, 0, 0)}}
	s.Range["llamacpp_waiting"] = []prom.Series{{Labels: l, Points: points(ts, 0, 1, 0, 0)}}
	// Tokens generated per step stand in for requests finished: the third step worked though no slot was busy
	// when it was sampled.
	s.Range["llamacpp_finished"] = []prom.Series{{Labels: l, Points: points(ts, 0, 800, 120, 0)}}
	s.Instant["llamacpp_generation_tokens"] = []prom.Sample{{Labels: l, Value: 920}}
	s.Instant["llamacpp_prompt_tokens"] = []prom.Sample{{Labels: l, Value: 3100}}
	e := Build(s).Pods[PodKey{"edge", "gemma-0"}].Engine
	if e == nil || e.Kind != LlamaCpp || EngineName(e.Kind) != "llama.cpp" {
		t.Fatalf("engine = %+v", e)
	}
	if !e.HasCounts || e.CountsRequests || e.GenerationTokens != 920 || e.PromptTokens != 3100 || e.Requests != 0 {
		t.Errorf("counts = %+v", e)
	}
	if e.Running.Max != 2 || e.Waiting.Max != 1 {
		t.Errorf("load = %+v %+v", e.Running, e.Waiting)
	}
	if !e.Steps[ts[0]].Idle() || e.Steps[ts[2]].Idle() || !e.Steps[ts[3]].Idle() {
		t.Errorf("steps = %+v", e.Steps)
	}
}

// TEI has no gauge of requests running: the steps it answered a request in are its load.
func TestAttachTEI(t *testing.T) {
	s, ts := newSnap(t)
	l := prom.Labels{"namespace": "search", "pod": "embedder-0"}
	s.Range["pod_gpu_requests"] = []prom.Series{{Labels: prom.Labels{"namespace": "search", "pod": "embedder-0", "resource": "nvidia_com_gpu"}, Points: points(ts, 1, 1, 1, 1)}}
	s.Range["tei_finished"] = []prom.Series{{Labels: l, Points: points(ts, 0, 40, 0, 12)}}
	s.Range["tei_waiting"] = []prom.Series{{Labels: l, Points: points(ts, 0, 6, 0, 0)}}
	s.Instant["tei_requests"] = []prom.Sample{{Labels: l, Value: 52}}
	s.Instant["tei_prompt_tokens"] = []prom.Sample{{Labels: l, Value: 18000}}
	e := Build(s).Pods[PodKey{"search", "embedder-0"}].Engine
	if e == nil || e.Kind != TEI || e.HasGauge() || e.ReportsKV() || e.Generates() || !e.Measured() {
		t.Fatalf("engine = %+v", e)
	}
	if e.Running.Measured() || e.BusyShare != 0.5 || e.Waiting.Max != 6 {
		t.Errorf("load = running %+v, busy %v, waiting %+v", e.Running, e.BusyShare, e.Waiting)
	}
	if !e.HasCounts || !e.CountsRequests || e.Requests != 52 || e.PromptTokens != 18000 || e.GenerationTokens != 0 {
		t.Errorf("counts = %+v", e)
	}
	if got := e.Timeline(); len(got) != 4 || !e.Steps[ts[0]].Idle() || e.Steps[ts[1]].Idle() {
		t.Errorf("steps = %+v", e.Steps)
	}
}

// Triton serves several models from one pod, each with its own series: the pod's load is all of them together.
func TestAttachTriton(t *testing.T) {
	s, ts := newSnap(t)
	l := func(model string) prom.Labels {
		out := prom.Labels{"namespace": "vision", "pod": "triton-0"}
		if model != "" {
			out["model"] = model
		}
		return out
	}
	s.Range["pod_gpu_requests"] = []prom.Series{{Labels: prom.Labels{"namespace": "vision", "pod": "triton-0", "resource": "nvidia_com_gpu"}, Points: points(ts, 2, 2, 2, 2)}}
	// The queries sum the models away for the per-step series.
	s.Range["triton_finished"] = []prom.Series{{Labels: l(""), Points: points(ts, 90, 0, 0, 40)}}
	s.Range["triton_waiting"] = []prom.Series{{Labels: l(""), Points: points(ts, 4, 0, 0, 0)}}
	s.Instant["triton_requests"] = []prom.Sample{
		{Labels: l("detector"), Value: 100}, {Labels: l("ocr"), Value: 30}, {Labels: l("unused"), Value: 0},
	}
	e := Build(s).Pods[PodKey{"vision", "triton-0"}].Engine
	if e == nil || e.Kind != Triton || e.Model != "3 models" || e.HasGauge() || e.Generates() {
		t.Fatalf("engine = %+v", e)
	}
	if !e.HasCounts || !e.CountsRequests || e.Requests != 130 || e.BusyShare != 0.5 || e.Waiting.Max != 4 {
		t.Errorf("engine = %+v", e)
	}

	// One model: it is named.
	s.Instant["triton_requests"] = s.Instant["triton_requests"][:1]
	if e := Build(s).Pods[PodKey{"vision", "triton-0"}].Engine; e.Model != "detector" {
		t.Errorf("model = %q", e.Model)
	}
}

// Triton with its vLLM backend exports both servers' metrics from one pod: vLLM's are the ones read.
func TestVLLMBehindTritonIsReadAsVLLM(t *testing.T) {
	s, ts := newSnap(t)
	l := prom.Labels{"namespace": "ml", "pod": "triton-vllm-0"}
	s.Range["pod_gpu_requests"] = []prom.Series{{Labels: prom.Labels{"namespace": "ml", "pod": "triton-vllm-0", "resource": "nvidia_com_gpu"}, Points: points(ts, 1, 1, 1, 1)}}
	s.Range["vllm_running"] = []prom.Series{{Labels: prom.Labels{"namespace": "ml", "pod": "triton-vllm-0", "model_name": "llama"}, Points: points(ts, 1, 2, 3, 1)}}
	s.Range["triton_finished"] = []prom.Series{{Labels: l, Points: points(ts, 5, 5, 5, 5)}}
	s.Instant["triton_requests"] = []prom.Sample{{Labels: prom.Labels{"namespace": "ml", "pod": "triton-vllm-0", "model": "vllm_model"}, Value: 20}}
	e := Build(s).Pods[PodKey{"ml", "triton-vllm-0"}].Engine
	if e == nil || e.Kind != VLLM || e.Model != "llama" || e.Running.Max != 3 {
		t.Fatalf("engine = %+v", e)
	}
}

// vLLM with three data-parallel engines reports the KV cache of each, and the pod's is their average: a sum of
// three floats, which differs in its last digit with the order they are added in. Added up over a map of the
// engines, the pod's KV cache use, and the report's JSON, changed from one run to the next on the same snapshot.
func TestKVOfThreeEnginesIsTheSameEveryRun(t *testing.T) {
	s, ts := newSnap(t)
	s.Range["pod_gpu_requests"] = []prom.Series{
		{Labels: prom.Labels{"namespace": "ml", "pod": "llama-0", "resource": "nvidia_com_gpu"}, Points: points(ts, 3, 3, 3, 3, 3)},
	}
	engine := func(n string) prom.Labels {
		return prom.Labels{"namespace": "ml", "pod": "llama-0", "model_name": "m", "engine": n}
	}
	for n, kv := range map[string]float64{"0": 0.1, "1": 0.2, "2": 0.3} {
		s.Range["vllm_running"] = append(s.Range["vllm_running"], prom.Series{Labels: engine(n), Points: points(ts, 1, 1, 1, 1, 1)})
		s.Range["vllm_kv_usage"] = append(s.Range["vllm_kv_usage"], prom.Series{Labels: engine(n), Points: points(ts, kv, kv, kv, kv, kv)})
	}
	first := Build(s).Pods[PodKey{"ml", "llama-0"}].Engine.KV
	for i := 0; i < 200; i++ {
		if got := Build(s).Pods[PodKey{"ml", "llama-0"}].Engine.KV; got != first {
			t.Fatalf("build %d: KV cache use %+v, the first build gave %+v", i+2, got, first)
		}
	}
}
