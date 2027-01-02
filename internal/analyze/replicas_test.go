package analyze

import (
	"math"
	"strings"
	"testing"
)

func TestExcessReplicas(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 8)
	// Four replicas of one Deployment, each 1 GPU; KV use per replica peaks at 0.3, so all four together peak at
	// 1.2 of one replica's cache: two replicas at 80% would have done. Two replicas too many for 11 hours.
	for _, name := range []string{"llm-a", "llm-b", "llm-c", "llm-d"} {
		w.pod("ml", name, "n1", "llm", 1, always)
		w.vllm("ml", name, "llama", constant(2), func(i int) float64 {
			if i == 5 {
				return 0.3
			}
			return 0.1
		}, 1000, 50)
	}
	r := w.run()
	got := findings(r, "GPU005")
	if len(got) != 1 {
		t.Fatalf("excess replicas = %+v", got)
	}
	f := got[0]
	if f.Target != "ml/Deployment/llm" || !near(f.WasteGPUHours, 22) || len(f.Pods) != 4 {
		t.Errorf("finding = %+v", f)
	}
	if !strings.Contains(f.Recommendation, "Cap the workload at 2 replicas") {
		t.Errorf("recommendation = %s", f.Recommendation)
	}
}

func TestQueueingWorkloadIsNotOverprovisioned(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 8)
	for _, name := range []string{"q-a", "q-b"} {
		w.pod("ml", name, "n1", "q", 1, always)
		w.vllm("ml", name, "m", constant(1), constant(0.05), 10, 5)
	}
	// One replica queued requests at some point.
	for i := range w.s.Range["vllm_waiting"] {
		w.s.Range["vllm_waiting"][i].Points[3].V = 4
	}
	if got := findings(w.run(), "GPU005"); len(got) != 0 {
		t.Errorf("flagged a workload that queued requests: %+v", got)
	}
}

func TestExcessReplicasNeedKV(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 8)
	for _, name := range []string{"x-a", "x-b", "x-c"} {
		w.pod("ml", name, "n1", "x", 1, always)
		w.vllm("ml", name, "m", constant(1), nil, 10, 5)
	}
	if got := findings(w.run(), "GPU005"); len(got) != 0 {
		t.Errorf("judged replicas without KV cache data: %+v", got)
	}
}

// Three replicas of a model busy for four hours of eleven, one of which would have done. The idle-stretch rule has
// the seven idle hours of all three; the replica that was needed in the busy hours is no waste under any rule.
func TestExcessReplicasLeaveTheNeededReplicaAfterAnIdleStretch(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 3)
	for _, name := range []string{"day-a", "day-b", "day-c"} {
		w.pod("ml", name, "n1", "day", 1, always)
		w.vllm("ml", name, "m", during(0, 3), constant(0.1), 1000, 50)
	}
	r := w.run()
	if got := findings(r, "GPU008"); len(got) != 1 || !near(got[0].WasteGPUHours, 19.5) {
		t.Fatalf("idle stretch = %+v", got)
	}
	// Two replicas too many for the four busy hours, and for the half hour of the stretch the other rule left.
	if got := findings(r, "GPU005"); len(got) != 1 || !near(got[0].WasteGPUHours, 9) {
		t.Fatalf("excess replicas = %+v", got)
	}
	if !near(r.Summary.WasteGPUHours, 28.5) {
		t.Errorf("waste = %v of 33 GPU-hours, want 28.5", r.Summary.WasteGPUHours)
	}
}

// Of three replicas one is needed and one, which no request reaches, is GPU002's: one is left over, not two.
func TestExcessReplicasLeaveTheNeededReplicaBesideASilentOne(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 3)
	for _, name := range []string{"llm-a", "llm-b"} {
		w.pod("ml", name, "n1", "llm", 1, always)
		w.vllm("ml", name, "m", constant(1), constant(0.1), 1000, 50)
	}
	w.pod("ml", "llm-c", "n1", "llm", 1, always)
	w.vllm("ml", "llm-c", "m", constant(0), constant(0), 0, 0)
	r := w.run()
	if got := findings(r, "GPU002"); len(got) != 1 || !near(got[0].WasteGPUHours, 11) {
		t.Fatalf("no traffic = %+v", got)
	}
	if got := findings(r, "GPU005"); len(got) != 1 || !near(got[0].WasteGPUHours, 11) {
		t.Fatalf("excess replicas = %+v", got)
	}
}

// A replica whose KV cache nobody read may be the busy one: three replicas of which one reported nothing, or for
// two steps of eleven, are not sized on what the other two say.
func TestExcessReplicasNeedKVFromTheWholeWorkload(t *testing.T) {
	for name, reported := range map[string]int{"never": 0, "for two steps": 2} {
		w := newWorld(t)
		w.node("n1", "", 3)
		for _, pod := range []string{"llm-a", "llm-b", "llm-c"} {
			w.pod("ml", pod, "n1", "llm", 1, always)
		}
		w.vllm("ml", "llm-a", "m", constant(1), constant(0.1), 1000, 50)
		w.vllm("ml", "llm-b", "m", constant(1), constant(0.1), 1000, 50)
		if reported > 0 {
			until := func(i int) float64 {
				if i < reported {
					return 0.1
				}
				return math.NaN()
			}
			w.vllm("ml", "llm-c", "m", until, until, 1000, 50)
		}
		if got := findings(w.run(), "GPU005"); len(got) != 0 {
			t.Errorf("%s: judged replicas without a third of their KV cache data: %+v", name, got)
		}
	}
}

// The query for the requests waiting failed: that no request queued is then not known, and a workload that queued may
// have needed every replica.
func TestExcessReplicasNeedTheQueue(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 3)
	for _, pod := range []string{"llm-a", "llm-b", "llm-c"} {
		w.pod("ml", pod, "n1", "llm", 1, always)
		w.vllm("ml", pod, "m", constant(1), constant(0.1), 1000, 50)
	}
	if got := findings(w.run(), "GPU005"); len(got) != 1 {
		t.Fatalf("with the queue's length = %+v", got)
	}
	delete(w.s.Range, "vllm_waiting")
	if got := findings(w.run(), "GPU005"); len(got) != 0 {
		t.Errorf("judged replicas without knowing whether requests queued: %+v", got)
	}
}
