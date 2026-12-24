package analyze

import (
	"strings"
	"testing"
	"time"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/fleet"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/price"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
)

func TestModelCosts(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 4)
	w.pod("ml", "llama-a", "n1", "llama", 1, always)
	w.pod("ml", "llama-b", "n1", "llama", 1, func(i int) bool { return i < 5 })
	w.activity("ml", "llama-a", "GPU-1", constant(0.6))
	w.activity("ml", "llama-b", "GPU-2", constant(0.2))
	w.vllm("ml", "llama-a", "llama-8b", constant(4), constant(0.5), 1_000_000, 900)
	w.vllm("ml", "llama-b", "llama-8b", constant(1), constant(0.2), 100_000, 100)
	w.pod("ml", "trainer-0", "n1", "", 2, always)
	r := w.run()
	if len(r.Models) != 1 {
		t.Fatalf("models = %+v", r.Models)
	}
	m := r.Models[0]
	// 11 + 5 GPU-hours at 2 per hour.
	if m.Workload != "Deployment/llama" || !near(m.GPUHours, 16) || !near(m.Cost, 32) || m.MaxReplicas != 2 {
		t.Errorf("model = %+v", m)
	}
	// 32 for 1.1M output tokens.
	if !near(m.CostPerMillionTokens, 32/1.1) || !near(m.GPUHoursPerMillionTokens, 16/1.1) {
		t.Errorf("per million = %v, %v", m.CostPerMillionTokens, m.GPUHoursPerMillionTokens)
	}
	// Weighted by GPU-hours: (11 × 0.6 + 5 × 0.2) / 16.
	if !near(m.Activity, (11*0.6+5*0.2)/16) || !near(m.Replicas, 16.0/10) {
		t.Errorf("activity %v, replicas %v", m.Activity, m.Replicas)
	}
	if len(r.Workloads) != 2 || r.Workloads[0].Kind != "Pod" || !near(r.Workloads[0].GPUHours, 22) || r.Workloads[0].Measured {
		t.Errorf("workloads = %+v", r.Workloads)
	}
}

func TestBlindSpots(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 2)
	w.pod("ml", "a", "n1", "", 2, always)
	w.s.Note("vllm_running: skipped, the server has none of vllm:num_requests_running")
	w.s.Note("sglang_running: skipped, the server has none of sglang:num_running_reqs")
	f := fleet.Build(w.s)
	r := Run(f, w.s, price.Resolve(price.NewTable(), f, w.s), Options{Now: time.Now()})
	codes := map[string]BlindSpot{}
	var gaps []string
	for _, b := range r.BlindSpots {
		codes[b.Code] = b
		if b.Code == "B005" {
			gaps = append(gaps, b.Detail)
		}
	}
	if b := codes["B001"]; !near(b.GPUHours, 22) || b.Share != 1 {
		t.Errorf("unmeasured = %+v", b)
	}
	if b := codes["B002"]; !near(b.GPUHours, 22) || !strings.Contains(b.Detail, "n1") {
		t.Errorf("unpriced = %+v", b)
	}
	if _, ok := codes["B003"]; !ok {
		t.Error("unknown product not reported")
	}
	// No model server at all is said once, not for each signal of each server.
	joined := strings.Join(gaps, "\n")
	if strings.Contains(joined, "vllm_running") || strings.Contains(joined, "sglang_running") ||
		strings.Count(joined, "no model server metrics") != 1 || !strings.Contains(joined, "GPU activity") {
		t.Errorf("collection gaps = %s", joined)
	}
}

// A node with no price is named as a blind spot whether or not a pod ran on it. An empty node of a GPU the prices
// file does not list is all unrequested: its GPU004 has no cost, the total reads lower than it is, and nothing
// else in the report says a price is missing.
func TestUnpricedNodeWithoutPodsIsABlindSpot(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "NVIDIA-H100-80GB-HBM3", 2)
	w.pod("ml", "a", "n1", "", 2, always)
	w.activity("ml", "a", "GPU-1", constant(0.9))
	w.activity("ml", "a", "GPU-2", constant(0.9))
	w.node("n2", "NVIDIA-L4", 4)
	f := fleet.Build(w.s)
	tb := price.NewTable()
	tb.Set("h100-80gb", 4, "test")
	r := Run(f, w.s, price.Resolve(tb, f, w.s), Options{Now: time.Now()})
	st := findings(r, "GPU004")
	if len(st) != 1 || st[0].Node != "n2" || st[0].Priced || !near(st[0].WasteGPUHours, 44) {
		t.Fatalf("stranded = %+v", st)
	}
	var spot *BlindSpot
	for i, b := range r.BlindSpots {
		if b.Code == "B002" {
			spot = &r.BlindSpots[i]
		}
	}
	if spot == nil {
		t.Fatalf("no B002 for the unpriced node n2: %+v", r.BlindSpots)
	}
	// Every requested GPU-hour has a price: the blind spot counts none, and names the node.
	if !strings.Contains(spot.Detail, "n2") || strings.Contains(spot.Detail, "n1") || spot.GPUHours != 0 {
		t.Errorf("blind spot = %+v", *spot)
	}
}

// A fleet that serves with one model server is not told about the others it does not run, vLLM included; a
// signal missing from the server it does run is still a gap.
func TestBlindSpotsNameOnlyTheServersInUse(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 1)
	w.pod("search", "embed-0", "n1", "embed", 1, always)
	w.activity("search", "embed-0", "GPU-a", constant(0.5))
	w.tei("search", "embed-0", constant(30), 330, 4e6)
	w.s.Note("vllm_running: skipped, the server has none of vllm:num_requests_running")
	w.s.Note("vllm_kv_usage: skipped, the server has none of vllm:kv_cache_usage_perc")
	w.s.Note("triton_requests: skipped, the server has none of nv_inference_request_success")
	w.s.Note("tei_prompt_tokens: skipped, the server has none of te_request_input_length_sum")
	var gaps []string
	for _, b := range w.run().BlindSpots {
		if b.Code == "B005" {
			gaps = append(gaps, b.Detail)
		}
	}
	if len(gaps) != 1 || !strings.HasPrefix(gaps[0], "tei_prompt_tokens") {
		t.Errorf("collection gaps = %q", gaps)
	}
}

// A model that reads tokens and generates none is priced per million input tokens; one with output is not, since
// its cost is not split between the two.
func TestInputOnlyModelIsPricedPerInputToken(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 2)
	w.pod("search", "embed-0", "n1", "embed", 1, always)
	w.tei("search", "embed-0", constant(30), 330, 4e6)
	w.pod("ml", "chat-0", "n1", "chat", 1, always)
	w.vllm("ml", "chat-0", "m", constant(2), nil, 2e6, 500)
	w.s.Instant["vllm_prompt_tokens"] = append(w.s.Instant["vllm_prompt_tokens"], prom.Sample{Labels: prom.Labels{"namespace": "ml", "pod": "chat-0"}, Value: 8e6})
	r := w.run()
	byWorkload := map[string]ModelCost{}
	for _, m := range r.Models {
		byWorkload[m.Workload] = m
	}
	// 11 GPU-hours at 2 an hour over 4M input tokens.
	if m := byWorkload["Deployment/embed"]; m.Engine != "tei" || !near(m.CostPerMillionInputTokens, 5.5) || !near(m.GPUHoursPerMillionInputTokens, 2.75) || m.CostPerMillionTokens != 0 {
		t.Errorf("embeddings model = %+v", m)
	}
	if m := byWorkload["Deployment/chat"]; !near(m.CostPerMillionTokens, 11) || m.CostPerMillionInputTokens != 0 || m.PromptTokens != 8e6 {
		t.Errorf("chat model = %+v", m)
	}
}

// Two namespaces running the same Deployment of the same model, for the same GPU-hours, tie on everything but the
// namespace. The order of the models must not change from run to run: it used to follow Go's map order, so the same
// snapshot gave reports, and a golden file, in either order.
func TestModelsTieBrokenByNamespace(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 4)
	for _, ns := range []string{"team-b", "team-a", "team-c"} {
		w.pod(ns, "llama-0", "n1", "llama", 1, always)
		w.vllm(ns, "llama-0", "llama-8b", constant(1), constant(0.2), 1000, 10)
	}
	for i := 0; i < 40; i++ {
		r := w.run()
		var got []string
		for _, m := range r.Models {
			got = append(got, m.Namespace)
		}
		if strings.Join(got, ",") != "team-a,team-b,team-c" {
			t.Fatalf("run %d: models in the order %v", i, got)
		}
		var wl []string
		for _, x := range r.Workloads {
			wl = append(wl, x.Namespace)
		}
		if strings.Join(wl, ",") != "team-a,team-b,team-c" {
			t.Fatalf("run %d: workloads in the order %v", i, wl)
		}
	}
}
