package analyze

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
)

func TestNoTraffic(t *testing.T) {
	w := newWorld(t)
	// Exactly the two GPUs the pods request, so no node-level waste adds to the total.
	w.node("n1", "", 2)
	w.pod("ml", "forgotten-0", "n1", "forgotten", 1, always)
	w.activity("ml", "forgotten-0", "GPU-1", constant(0.0))
	w.vllm("ml", "forgotten-0", "old-model", constant(0), nil, 0, 0)
	w.pod("ml", "busy-0", "n1", "busy", 1, always)
	w.vllm("ml", "busy-0", "new-model", constant(3), nil, 9000, 120)
	r := w.run()
	got := findings(r, "GPU002")
	if len(got) != 1 || got[0].Target != "ml/Deployment/forgotten" || !near(got[0].WasteGPUHours, 11) {
		t.Fatalf("no-traffic = %+v", got)
	}
	// Claimed by the more specific rule, the same pod is not also called idle.
	if idle := findings(r, "GPU001"); len(idle) != 0 {
		t.Errorf("counted twice: %+v", idle)
	}
	if !near(r.Summary.WasteGPUHours, 11) {
		t.Errorf("total waste = %v, want 11", r.Summary.WasteGPUHours)
	}
}

func TestNoTrafficWithoutCounters(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 8)
	w.pod("ml", "quiet-0", "n1", "", 1, always)
	w.s.Range["vllm_running"] = append(w.s.Range["vllm_running"], prom.Series{
		Labels: prom.Labels{"namespace": "ml", "pod": "quiet-0"}, Points: w.series(constant(0)),
	})
	got := findings(w.run(), "GPU002")
	if len(got) != 1 || !strings.Contains(strings.Join(got[0].Evidence, " "), "counters were not collected") {
		t.Fatalf("no-traffic = %+v", got)
	}
}

func TestAsleep(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 8)
	w.pod("rl", "policy-0", "n1", "", 2, always)
	w.vllm("rl", "policy-0", "policy", constant(0), nil, 100, 2)
	// Awake for 3 of 11 steps.
	w.s.Range["vllm_awake"] = append(w.s.Range["vllm_awake"], prom.Series{
		Labels: prom.Labels{"namespace": "rl", "pod": "policy-0", "engine": "0"},
		Points: w.series(func(i int) float64 {
			if i < 3 {
				return 1
			}
			return 0
		}),
	})
	got := findings(w.run(), "GPU003")
	// 2 GPUs × 11 h × 8/11 asleep = 16 GPU-hours.
	if len(got) != 1 || !near(got[0].WasteGPUHours, 16) {
		t.Fatalf("asleep = %+v", got)
	}
}

func TestAsleepButGPUBusyIsNotFlagged(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 8)
	w.pod("rl", "shared-0", "n1", "", 1, always)
	w.activity("rl", "shared-0", "GPU-1", constant(0.7))
	w.vllm("rl", "shared-0", "policy", constant(0), nil, 100, 2)
	w.s.Range["vllm_awake"] = append(w.s.Range["vllm_awake"], prom.Series{
		Labels: prom.Labels{"namespace": "rl", "pod": "shared-0"}, Points: w.series(constant(0)),
	})
	if got := findings(w.run(), "GPU003"); len(got) != 0 {
		t.Errorf("flagged a sleeping engine whose GPU another engine kept busy: %+v", got)
	}
}

// A TGI pod nobody calls is found like a vLLM one, and named by its engine.
func TestNoTrafficTGI(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 1)
	w.pod("ml", "zephyr-0", "n1", "zephyr", 1, always)
	l := prom.Labels{"namespace": "ml", "pod": "zephyr-0"}
	w.s.Range["tgi_running"] = []prom.Series{{Labels: l, Points: w.series(constant(0))}}
	w.s.Instant["tgi_generation_tokens"] = []prom.Sample{{Labels: l, Value: 0}}
	w.s.Instant["tgi_requests"] = []prom.Sample{{Labels: l, Value: 0}}
	got := findings(w.run(), "GPU002")
	if len(got) != 1 || !strings.Contains(strings.Join(got[0].Evidence, " "), "TGI (unnamed model) finished 0 requests and generated 0 tokens") {
		t.Fatalf("no-traffic = %+v", got)
	}
}

// llama.cpp counts tokens and no requests: a server that read prompts all day (embeddings) is not silent, one
// that processed nothing is.
func TestNoTrafficLlamaCpp(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 2)
	for _, pod := range []struct {
		name   string
		prompt float64
	}{{"embed-0", 52000}, {"unused-0", 0}} {
		w.pod("edge", pod.name, "n1", "", 1, always)
		l := prom.Labels{"namespace": "edge", "pod": pod.name}
		w.s.Range["llamacpp_running"] = append(w.s.Range["llamacpp_running"], prom.Series{Labels: l, Points: w.series(constant(0))})
		w.s.Instant["llamacpp_generation_tokens"] = append(w.s.Instant["llamacpp_generation_tokens"], prom.Sample{Labels: l, Value: 0})
		w.s.Instant["llamacpp_prompt_tokens"] = append(w.s.Instant["llamacpp_prompt_tokens"], prom.Sample{Labels: l, Value: pod.prompt})
	}
	got := findings(w.run(), "GPU002")
	if len(got) != 1 || got[0].Target != "edge/Pod/unused-0" || !strings.Contains(strings.Join(got[0].Evidence, " "), "llama.cpp (unnamed model) processed 0 tokens") {
		t.Fatalf("no-traffic = %+v", got)
	}
}

// tei adds a Text Embeddings Inference server's series for a pod: the requests it answered in each step.
func (w *world) tei(ns, pod string, finished func(int) float64, requests, tokens float64) {
	l := prom.Labels{"namespace": ns, "pod": pod}
	w.s.Range["tei_finished"] = append(w.s.Range["tei_finished"], prom.Series{Labels: l, Points: w.series(finished)})
	w.s.Instant["tei_requests"] = append(w.s.Instant["tei_requests"], prom.Sample{Labels: l, Value: requests})
	w.s.Instant["tei_prompt_tokens"] = append(w.s.Instant["tei_prompt_tokens"], prom.Sample{Labels: l, Value: tokens})
}

func TestEmbeddingsServer(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 3)
	// Answers all day on a GPU it barely loads: advice to use a smaller one, on GPU activity alone.
	w.pod("search", "embed-0", "n1", "embed", 1, always)
	w.tei("search", "embed-0", constant(30), 330, 90000)
	w.activity("search", "embed-0", "GPU-1", constant(0.1))
	// Answers nothing.
	w.pod("search", "rerank-0", "n1", "rerank", 1, always)
	w.tei("search", "rerank-0", constant(0), 0, 0)
	// Answers in 2 of 11 steps, with gaps too short to scale to zero for.
	w.pod("search", "classify-0", "n1", "classify", 1, always)
	w.tei("search", "classify-0", func(i int) float64 {
		if i == 2 || i == 7 {
			return 5
		}
		return 0
	}, 10, 800)
	r := w.runWith(func(th *Thresholds) { th.IdleStretch = 6 })

	if got := findings(r, "GPU007"); len(got) != 1 || got[0].Target != "search/Deployment/embed" || strings.Contains(strings.Join(got[0].Evidence, " "), "KV cache") {
		t.Errorf("oversized = %+v", got)
	}
	got := findings(r, "GPU002")
	if len(got) != 1 || got[0].Target != "search/Deployment/rerank" || !strings.Contains(strings.Join(got[0].Evidence, " "), "TEI (unnamed model) answered 0 requests in the window") {
		t.Errorf("no-traffic = %+v", got)
	}
	got = findings(r, "GPU006")
	if len(got) != 1 || got[0].Target != "search/Deployment/classify" || !strings.Contains(strings.Join(got[0].Evidence, " "), "answered a request in 18.2% of the steps") {
		t.Errorf("low duty = %+v", got)
	}
}

// A Triton pod with several models and no request for any of them.
func TestNoTrafficTriton(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 1)
	w.pod("vision", "triton-0", "n1", "triton", 1, always)
	w.s.Range["triton_finished"] = []prom.Series{{Labels: prom.Labels{"namespace": "vision", "pod": "triton-0"}, Points: w.series(constant(0))}}
	for _, m := range []string{"detector", "ocr"} {
		w.s.Instant["triton_requests"] = append(w.s.Instant["triton_requests"], prom.Sample{Labels: prom.Labels{"namespace": "vision", "pod": "triton-0", "model": m}})
	}
	got := findings(w.run(), "GPU002")
	if len(got) != 1 || !strings.Contains(strings.Join(got[0].Evidence, " "), "Triton (2 models) answered 0 requests in the window") {
		t.Fatalf("no-traffic = %+v", got)
	}
}

// The query for a server's counters over the window failed, and the one for the requests it finished step by step
// did not: a Triton that answered in every step is not a pod in a restart loop that "answered no request", nor one
// whose GPUs were "never used", and a vLLM whose requests came and went between two samples of its gauge is not a
// model with no traffic.
func TestServerWithoutWindowCountersIsJudgedByItsSteps(t *testing.T) {
	triton := func(w *world, pod string) {
		w.pod("ml", pod, "n1", pod, 1, always)
		w.s.Range["triton_finished"] = append(w.s.Range["triton_finished"], prom.Series{
			Labels: prom.Labels{"namespace": "ml", "pod": pod}, Points: w.series(constant(30)),
		})
		// A small model: the GPU is hardly loaded, as an idle one would be.
		w.activity("ml", pod, "GPU-"+pod, constant(0.02))
	}
	w := newWorld(t)
	w.node("n1", "", 3)
	triton(w, "looping-0")
	w.restarts("ml", "looping-0", 9, "Error")
	triton(w, "steady-0")
	w.pod("ml", "bursts-0", "n1", "bursts-0", 1, always)
	w.s.Range["vllm_running"] = append(w.s.Range["vllm_running"], prom.Series{
		Labels: prom.Labels{"namespace": "ml", "pod": "bursts-0", "engine": "0"}, Points: w.series(constant(0)),
	})
	w.finished("ml", "bursts-0", constant(12))
	r := w.run()
	loop := findings(r, "GPU011")
	if len(loop) != 1 || loop[0].WasteGPUHours != 0 || !strings.Contains(strings.Join(loop[0].Evidence, "\n"), "Triton (unnamed model) still answered requests between restarts") {
		t.Errorf("restart loop = %+v", loop)
	}
	if idle := findings(r, "GPU001"); len(idle) != 0 {
		t.Errorf("a server that answered requests is called idle: %+v", idle)
	}
	if silent := findings(r, "GPU002"); len(silent) != 0 {
		t.Errorf("a server that finished requests is called one with no traffic: %+v", silent)
	}
	if r.Summary.WasteGPUHours != 0 {
		t.Errorf("waste = %v GPU-hours", r.Summary.WasteGPUHours)
	}
}

// A server in a restart loop that reported nothing at the steps its pod held GPUs, and whose counters were not
// collected: what it did is not known, so its GPUs' activity decides, as for a pod that serves no model.
func TestRestartLoopOfAServerThatReportedNothing(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 1)
	w.pod("ml", "late-0", "n1", "late", 1, func(i int) bool { return i >= 2 })
	// Its only samples are from before the pod held its GPU.
	w.s.Range["vllm_running"] = append(w.s.Range["vllm_running"], prom.Series{
		Labels: prom.Labels{"namespace": "ml", "pod": "late-0", "engine": "0"}, Points: w.series(constant(0))[:2],
	})
	w.activity("ml", "late-0", "GPU-1", constant(0.6))
	w.restarts("ml", "late-0", 9, "Error")
	got := findings(w.runWith(func(t *Thresholds) { t.MinStrandedHours = 1e9 }), "GPU011")
	if len(got) != 1 || got[0].WasteGPUHours != 0 || !strings.Contains(strings.Join(got[0].Evidence, "\n"), "GPU activity averaged 60.0% between restarts") {
		t.Errorf("restart loop = %+v", got)
	}
}

// The sleep rule runs after the restart-loop and not-ready rules. A sleeping engine whose pod was not ready all along
// has no GPU-hour left for it: it was reported all the same, a finding of 0 GPU-hours that says only what the other
// one does.
func TestAsleepWithNothingLeftIsNoFinding(t *testing.T) {
	asleep := func(w *world, pod string) {
		w.vllm("rl", pod, "policy", constant(0), nil, 0, 0)
		w.s.Range["vllm_awake"] = append(w.s.Range["vllm_awake"], prom.Series{
			Labels: prom.Labels{"namespace": "rl", "pod": pod, "engine": "0"}, Points: w.series(constant(0)),
		})
		w.activity("rl", pod, "GPU-"+pod, constant(0))
	}
	w := newWorld(t)
	w.node("n1", "", 2)
	w.pod("rl", "stuck-0", "n1", "stuck", 1, always)
	asleep(w, "stuck-0")
	w.ready("rl", "stuck-0", constant(0))
	w.pod("rl", "slow-0", "n1", "slow", 1, always)
	asleep(w, "slow-0")
	w.ready("rl", "slow-0", readyFrom(3))
	r := w.run()
	if got := findings(r, "GPU013"); len(got) != 2 {
		t.Fatalf("not ready = %+v", got)
	}
	// The pod that became ready has the eight hours after it for the sleep rule.
	got := findings(r, "GPU003")
	if len(got) != 1 || got[0].Target != "rl/Deployment/slow" || !near(got[0].WasteGPUHours, 8) {
		t.Errorf("asleep = %+v", got)
	}
	if !near(r.Summary.WasteGPUHours, 22) {
		t.Errorf("total waste = %v, want 22", r.Summary.WasteGPUHours)
	}
}

// Hours two rules took whole leave the rounding of the sum behind, and that is no GPU-hour to report either: over a
// day of five-minute steps the no-traffic rule made a low finding of 0.0 GPU-hours out of it, enough to trip
// --fail-on low.
func TestRoundingLeftByEarlierRulesIsNoFinding(t *testing.T) {
	win, err := snapshot.PlanWindow(24*time.Hour, 5*time.Minute, time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	for n := 13; n < 250; n += 12 {
		w := &world{t: t, s: snapshot.New("gpucost test", "synthetic", win)}
		for i := 0; i < win.Points(); i++ {
			w.ts = append(w.ts, win.Start.Add(time.Duration(i)*5*time.Minute).UnixMilli())
		}
		w.node("n1", "", 1)
		w.pod("rl", "p-0", "n1", "p", 1, always)
		w.activity("rl", "p-0", "GPU-1", constant(0))
		w.vllm("rl", "p-0", "policy", constant(0), nil, 0, 0)
		// Not ready for the first n steps, and asleep from then on.
		w.ready("rl", "p-0", readyFrom(n))
		w.s.Range["vllm_awake"] = append(w.s.Range["vllm_awake"], prom.Series{
			Labels: prom.Labels{"namespace": "rl", "pod": "p-0", "engine": "0"}, Points: w.series(func(i int) float64 { return 1 - readyFrom(n)(i) }),
		})
		for _, f := range w.run().Findings {
			if f.WasteGPUHours < 1 {
				t.Errorf("ready after %d steps: %s of %g GPU-hours, severity %s", n, f.Rule, f.WasteGPUHours, f.Severity)
			}
		}
	}
}

// A readiness probe that fails while the engine sleeps: the eight hours asleep are the eight not ready, counted by
// the not-ready rule, and the three hours the engine was awake and ready are no waste.
func TestAsleepDoesNotCountNotReadyHoursAgain(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 1)
	w.pod("rl", "policy-0", "n1", "", 1, always)
	w.vllm("rl", "policy-0", "policy", during(0, 2), nil, 100, 2)
	w.activity("rl", "policy-0", "GPU-1", during(0, 2))
	w.s.Range["vllm_awake"] = append(w.s.Range["vllm_awake"], prom.Series{
		Labels: prom.Labels{"namespace": "rl", "pod": "policy-0", "engine": "0"}, Points: w.series(during(0, 2)),
	})
	w.ready("rl", "policy-0", during(0, 2))
	r := w.run()
	if got := findings(r, "GPU013"); len(got) != 1 || !near(got[0].WasteGPUHours, 8) {
		t.Fatalf("not ready = %+v", got)
	}
	if got := findings(r, "GPU003"); len(got) != 0 || !near(r.Summary.WasteGPUHours, 8) {
		t.Errorf("waste = %v GPU-hours, want 8; asleep = %+v", r.Summary.WasteGPUHours, got)
	}
}

// One of a server's two window counters failed to load, and the other says it worked: an embeddings server that read
// 90,000 tokens, in requests every step, is no model without traffic because its count of requests is missing.
func TestNoTrafficNeedsEveryCounterToSaySo(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 1)
	w.pod("search", "embed-0", "n1", "embed", 1, always)
	w.tei("search", "embed-0", constant(30), 0, 90000)
	delete(w.s.Instant, "tei_requests")
	if got := findings(w.run(), "GPU002"); len(got) != 0 {
		t.Errorf("no traffic = %+v", got)
	}
	// The steps alone say it too, when the tokens are missing and the count of requests is not this pod's.
	w.s.Instant["tei_prompt_tokens"][0].Value = 0
	if got := findings(w.run(), "GPU002"); len(got) != 0 {
		t.Errorf("no traffic = %+v", got)
	}
}

// An engine scraped for two hours of its pod's eleven, asleep in both: the nine hours it reported nothing in are not
// known to be hours asleep.
func TestAsleepCountsTheHoursTheEngineReported(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 1)
	w.pod("rl", "policy-0", "n1", "policy", 1, always)
	last := func(i int) float64 {
		if i >= 9 {
			return 0
		}
		return math.NaN()
	}
	w.vllm("rl", "policy-0", "policy", last, nil, 100, 2)
	w.s.Range["vllm_awake"] = append(w.s.Range["vllm_awake"], prom.Series{
		Labels: prom.Labels{"namespace": "rl", "pod": "policy-0", "engine": "0"}, Points: w.series(last),
	})
	if got := findings(w.run(), "GPU003"); len(got) != 1 || !near(got[0].WasteGPUHours, 2) {
		t.Errorf("asleep = %+v, want the 2 hours it was asleep in", got)
	}
}

// A server scraped for the last two hours of its pod's eleven, silent in them while its GPU had worked all day: its
// counters say nothing of the other nine hours.
func TestNoTrafficNeedsTheServerToReportForItsTime(t *testing.T) {
	for from, want := range map[int]int{9: 0, 3: 1} {
		w := newWorld(t)
		w.node("n1", "", 1)
		w.pod("ml", "chat-0", "n1", "chat", 1, always)
		w.activity("ml", "chat-0", "GPU-1", constant(0.6))
		w.vllm("ml", "chat-0", "m", func(i int) float64 {
			if i >= from {
				return 0
			}
			return math.NaN()
		}, nil, 0, 0)
		if got := findings(w.run(), "GPU002"); len(got) != want {
			t.Errorf("scraped from hour %d: no traffic = %+v, want %d", from, got, want)
		}
	}
}
