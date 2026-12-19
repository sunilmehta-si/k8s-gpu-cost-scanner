package analyze

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/fleet"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/price"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/synth"
)

// demoSnapshot is the synthetic fleet as a real Prometheus returned it: the committed recording, or a fresh one
// from hack/e2e.sh when GPUCOST_E2E_SNAPSHOT names it.
func demoSnapshot(t *testing.T) *snapshot.Snapshot {
	t.Helper()
	path := os.Getenv("GPUCOST_E2E_SNAPSHOT")
	if path == "" {
		path = filepath.Join("..", "..", "testdata", "demo.snapshot.json.gz")
	}
	s, err := snapshot.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestDemoMeetsExpectations checks every finding the synthetic fleet was built to produce, and that nothing else
// is counted as waste.
func TestDemoMeetsExpectations(t *testing.T) {
	r := meetsExpectations(t, synth.Demo(), demoSnapshot(t))
	// The fine-tune ran hard and finished: no finding names it.
	for _, fd := range r.Findings {
		if fd.Namespace == "training" {
			t.Errorf("the finished fine-tune was flagged: %+v", fd)
		}
	}
}

// TestDemoLaterMeetsExpectations does the same for the fleet a week on: the three fixed findings are gone, and
// the GPUs they freed show as unrequested on the node nobody removed.
func TestDemoLaterMeetsExpectations(t *testing.T) {
	path := os.Getenv("GPUCOST_E2E_LATER_SNAPSHOT")
	if path == "" {
		path = filepath.Join("..", "..", "testdata", "demo-later.snapshot.json.gz")
	}
	s, err := snapshot.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	meetsExpectations(t, synth.DemoLater(), s)
}

// TestFaultsScenario checks the faults fleet as a real Prometheus returned it: the committed recording, or a fresh
// one from hack/e2e.sh when GPUCOST_E2E_FAULTS_SNAPSHOT names it.
func TestFaultsScenario(t *testing.T) {
	path := os.Getenv("GPUCOST_E2E_FAULTS_SNAPSHOT")
	if path == "" {
		path = filepath.Join("..", "..", "testdata", "faults.snapshot.json.gz")
	}
	s, err := snapshot.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	r := meetsExpectations(t, synth.Faults(), s)
	for _, fd := range r.Findings {
		ev := strings.Join(fd.Evidence, "\n")
		switch fd.Target {
		case "speech/Deployment/whisper-large":
			// 96 restarts in the day, read back from increase() over the window.
			if !strings.Contains(ev, "restarted 96 times") || !strings.Contains(ev, "one restart every 15m0s") || !strings.Contains(ev, "OOMKilled") {
				t.Errorf("whisper-large evidence:\n%s", ev)
			}
		case "serve/Deployment/vllm-flaky":
			if !strings.Contains(ev, "restarted 7 times") || !strings.Contains(ev, "last termination: Error") || fd.Severity != Info {
				t.Errorf("vllm-flaky = %s\n%s", fd.Severity, ev)
			}
		case "node/gpu-l4-d":
			if fd.Rule == "GPU012" && (!strings.Contains(ev, "2 GPUs ran work") || !strings.Contains(ev, "GPU 10") || !strings.Contains(ev, "GPU 11") || !strings.Contains(ev, "names no pod")) {
				t.Errorf("GPU012 evidence:\n%s", ev)
			}
		case "search/Deployment/bge-reranker":
			if !strings.Contains(ev, "not Ready for 24.1 of the 24.1 hours") || !strings.Contains(ev, "ready at no time in the window") {
				t.Errorf("bge-reranker evidence:\n%s", ev)
			}
		case "vision/Deployment/detector":
			if !strings.Contains(ev, "not ready Oct 31 00:00 to 02:55 UTC (3.0 h)") || !strings.Contains(ev, "GPU activity while not ready: average 0.0%") {
				t.Errorf("detector evidence:\n%s", ev)
			}
		case "training/Job/ddp-resnet":
			if !strings.Contains(ev, "held 4 GPUs") || !strings.Contains(ev, "used 2 of them") {
				t.Errorf("ddp-resnet evidence:\n%s", ev)
			}
		}
	}
}

// TestDRAScenario checks the fleet whose GPUs are handed out through Dynamic Resource Allocation, as a real
// Prometheus returned it: the committed recording, or a fresh one from hack/e2e.sh when GPUCOST_E2E_DRA_SNAPSHOT
// names it. Its pods request no nvidia.com/gpu and two of its three nodes advertise none.
func TestDRAScenario(t *testing.T) {
	path := os.Getenv("GPUCOST_E2E_DRA_SNAPSHOT")
	if path == "" {
		path = filepath.Join("..", "..", "testdata", "dra.snapshot.json.gz")
	}
	s, err := snapshot.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	r := meetsExpectations(t, synth.DRA(), s)
	f := fleet.Build(s)
	// The health agent's claim has administrative access to one of the model's GPUs: it holds none.
	if _, ok := f.Pods[fleet.PodKey{Namespace: "monitoring", Name: "gpu-health-h100"}]; ok {
		t.Error("a pod with administrative access to a GPU is counted as holding it")
	}
	if len(f.Pods) != 6 {
		t.Fatalf("%d GPU pods", len(f.Pods))
	}
	gpus := map[string]float64{}
	for _, p := range f.SortedPods() {
		if len(p.Claims) != 1 {
			t.Errorf("%s holds its GPUs through %v", p.Key, p.Claims)
		}
		if p.Readiness == nil || p.Usage.Coverage < 0.99 {
			t.Errorf("%s: readiness %v, DCGM coverage %v", p.Key, p.Readiness, p.Usage.Coverage)
		}
		gpus[p.Key.Namespace] += p.GPUs()
	}
	// Two GPUs of the model, one of the crash loop; one notebook; two pods on one shared GPU; and the two GPUs a
	// pod both requests and is given a claim for, counted once.
	for ns, want := range map[string]float64{"ml": 3, "research": 1, "search": 1, "vision": 2} {
		if gpus[ns] != want {
			t.Errorf("namespace %s holds %v GPUs, want %v", ns, gpus[ns], want)
		}
	}
	// The slice of the node with dynamic MIG lists 30 devices: it has the two GPUs the DCGM exporter reports.
	for node, want := range map[string]float64{"gpu-h100-dra": 4, "gpu-a100-dra": 2, "gpu-l4-ext": 4} {
		n := f.Nodes[node]
		if n == nil || n.Offered["nvidia_com_gpu"] != want {
			t.Errorf("node %s offers %v", node, n)
		}
	}
	if !f.Nodes["gpu-h100-dra"].DRA || !f.Nodes["gpu-a100-dra"].DRA || f.Nodes["gpu-l4-ext"].DRA {
		t.Error("which nodes offer their GPUs through ResourceSlices alone")
	}
	for _, fd := range r.Findings {
		ev := strings.Join(fd.Evidence, "\n")
		if fd.Target == "ml/Deployment/crash-dra" && (!strings.Contains(ev, "restarted 96 times") || !strings.Contains(ev, "OOMKilled")) {
			t.Errorf("crash-dra evidence:\n%s", ev)
		}
		if fd.Target == "research/Deployment/notebook-dra" && (len(fd.Claims) != 1 || !strings.Contains(ev, "it holds its GPUs through ResourceClaim notebook-dra-")) {
			t.Errorf("notebook-dra claims %v, evidence:\n%s", fd.Claims, ev)
		}
	}
	if r.Summary.ClaimPods != 6 || r.Summary.DRANodes != 2 || math.Abs(r.Summary.ClaimGPUHours-r.Summary.RequestedGPUHours) > 1e-9 {
		t.Errorf("summary: %d pods with claims, %v of %v GPU-hours, %d DRA nodes", r.Summary.ClaimPods, r.Summary.ClaimGPUHours, r.Summary.RequestedGPUHours, r.Summary.DRANodes)
	}
	// The two pods that share a GPU split its energy: one A100 near 540 W for a day, not two.
	shared := false
	for _, w := range r.Workloads {
		if w.Name == "embed-shared" {
			shared = true
			if w.EnergyKWh < 12 || w.EnergyKWh > 14 || w.Pods != 2 {
				t.Errorf("embed-shared: %d pods drew %v kWh", w.Pods, w.EnergyKWh)
			}
		}
	}
	if !shared {
		t.Errorf("no workload embed-shared among %d", len(r.Workloads))
	}
}

// meetsExpectations scans a scenario's recording and checks its findings against the scenario's list: each is
// there with its GPU-hours, nothing else is, and there are no blind spots.
func meetsExpectations(t *testing.T, sc synth.Scenario, s *snapshot.Snapshot) *Report {
	t.Helper()
	f := fleet.Build(s)
	tb := price.NewTable()
	for k, v := range sc.Prices {
		tb.Set(k, v, "demo prices")
	}
	r := Run(f, s, price.Resolve(tb, f, s), Options{Now: time.Now()})

	found := map[string]Finding{}
	for _, fd := range r.Findings {
		found[fd.Rule+" "+fd.Target] = fd
	}
	for _, e := range sc.Expect {
		fd, ok := found[e.Rule+" "+e.Target]
		if !ok {
			t.Errorf("missing %s on %s", e.Rule, e.Target)
			continue
		}
		got := fd.WasteGPUHours
		if fd.WasteGPUHours == 0 {
			got = fd.IdleGPUHours + fd.BusyGPUHours
		}
		if math.Abs(got-e.GPUHours) > e.Tolerance {
			t.Errorf("%s on %s: %.2f GPU-hours, want %.2f ± %.2f", e.Rule, e.Target, got, e.GPUHours, e.Tolerance)
		}
		delete(found, e.Rule+" "+e.Target)
	}
	for key, fd := range found {
		t.Errorf("unexpected finding %s: %.2f GPU-hours", key, fd.WasteGPUHours)
	}
	if len(r.BlindSpots) != 0 {
		t.Errorf("the fleet exports everything, yet: %+v", r.BlindSpots)
	}
	return r
}

// The pools fleet, as a real Prometheus returned it: nine nodes in three pools, every pod busy, and the waste in
// nodes the pools did not need.
func TestPoolsScenario(t *testing.T) {
	path := os.Getenv("GPUCOST_E2E_POOLS_SNAPSHOT")
	if path == "" {
		path = filepath.Join("..", "..", "testdata", "pools.snapshot.json.gz")
	}
	s, err := snapshot.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	r := meetsExpectations(t, synth.Pools(), s)
	if len(r.Pools) != 3 {
		t.Fatalf("pools = %+v", r.Pools)
	}
	by := map[string]PoolUse{}
	for _, p := range r.Pools {
		by[p.Pool] = p
	}
	for name, want := range map[string]PoolUse{
		"inference-spot": {Capacity: "spot", GPU: "l4", Nodes: 4, GPUs: 16},
		"research":       {Capacity: "on-demand", GPU: "l4", Nodes: 2, GPUs: 8},
		// eks.amazonaws.com/capacityType says ON_DEMAND.
		"train-a100": {Capacity: "on-demand", GPU: "a100-80gb", Nodes: 3, GPUs: 24},
	} {
		got := by[name]
		if got.Capacity != want.Capacity || got.GPU != want.GPU || got.Nodes != want.Nodes || got.GPUs != want.GPUs || !got.Priced || !got.Measured {
			t.Errorf("pool %s = %+v", name, got)
		}
	}
	// The pools' waste is the nodes': all of it GPU004's.
	var waste float64
	for _, p := range r.Pools {
		waste += p.WasteGPUHours
	}
	if math.Abs(waste-r.Summary.WasteGPUHours) > 1e-6 {
		t.Errorf("pools waste %v, the fleet %v", waste, r.Summary.WasteGPUHours)
	}
	for target, want := range map[string][]string{
		"pool/inference-spot": {"4 nodes of 4 GPUs each", "its pods requested 5 GPUs, which fit on 2 nodes", "2 nodes were spare at every step", "the pool's nodes are spot capacity"},
		"pool/research":       {"2 nodes of 4 GPUs each", "its pods requested 2 GPUs, which fit on 1 node", "1 node was spare at every step", "the pool's nodes are on-demand capacity"},
	} {
		fd := find(r, "GPU014", target)
		if fd == nil {
			continue
		}
		ev := strings.Join(fd.Evidence, "\n")
		for _, w := range want {
			if !strings.Contains(ev, w) {
				t.Errorf("%s: evidence lacks %q:\n%s", target, w, ev)
			}
		}
		if fd.WasteGPUHours != 0 || fd.Severity != Medium {
			t.Errorf("%s: %s, %v GPU-hours of waste", target, fd.Severity, fd.WasteGPUHours)
		}
	}
	// Three jobs of six GPUs on nodes of eight: GPUs free on every node, and none of the nodes to spare.
	if fd := find(r, "GPU014", "pool/train-a100"); fd != nil {
		t.Errorf("train-a100 needs its three nodes: %+v", fd)
	}
}

// serversSnapshot is the servers fleet as a real Prometheus returned it: the committed recording, or a fresh one
// from hack/e2e.sh when GPUCOST_E2E_SERVERS_SNAPSHOT names it.
func serversSnapshot(t *testing.T) *snapshot.Snapshot {
	t.Helper()
	path := os.Getenv("GPUCOST_E2E_SERVERS_SNAPSHOT")
	if path == "" {
		path = filepath.Join("..", "..", "testdata", "servers.snapshot.json.gz")
	}
	s, err := snapshot.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestServersScenario reads each model server other than vLLM and TEI from what Prometheus returned for its
// queries: the server is recognised, its requests and tokens are counted, and the idle ones are found.
func TestServersScenario(t *testing.T) {
	sc := synth.Servers()
	s := serversSnapshot(t)
	f := fleet.Build(s)
	tb := price.NewTable()
	for k, v := range sc.Prices {
		tb.Set(k, v, "demo prices")
	}
	r := Run(f, s, price.Resolve(tb, f, s), Options{Now: time.Now()})

	models := map[string]ModelCost{}
	for _, m := range r.Models {
		models[m.Workload] = m
	}
	for _, want := range []struct {
		workload, engine, model string
		output, input           bool
	}{
		{"Deployment/sglang-qwen", "sglang", "Qwen/Qwen2.5-7B-Instruct", true, true},
		{"Deployment/tgi-zephyr", "tgi", "(unnamed)", true, true},
		{"Deployment/tgi-unused", "tgi", "(unnamed)", false, false},
		{"Deployment/llamacpp-gemma", "llamacpp", "(unnamed)", true, true},
		{"Deployment/triton-vision", "triton", "2 models", false, false},
	} {
		m, ok := models[want.workload]
		if !ok {
			t.Errorf("no model row for %s", want.workload)
			continue
		}
		if m.Engine != want.engine || m.Model != want.model {
			t.Errorf("%s: read as %s serving %q, want %s serving %q", want.workload, m.Engine, m.Model, want.engine, want.model)
		}
		if (m.GenerationTokens > 0) != want.output || (m.PromptTokens > 0) != want.input {
			t.Errorf("%s: %v output and %v input tokens", want.workload, m.GenerationTokens, m.PromptTokens)
		}
	}
	// What the scenario wrote, to within the window's first and last steps: requests finish at one every 20
	// seconds for each in flight.
	if m := models["Deployment/tgi-zephyr"]; m.GenerationTokens > 0 && math.Abs(m.PromptTokens/m.GenerationTokens-3) > 0.01 {
		t.Errorf("TGI: %v input tokens for %v output, want three times as many", m.PromptTokens, m.GenerationTokens)
	}
	if m := models["Deployment/triton-vision"]; m.Requests <= 0 {
		t.Errorf("Triton: %v requests", m.Requests)
	}
	if m := models["Deployment/sglang-qwen"]; m.Requests <= 0 || math.Abs(m.GenerationTokens/m.Requests-250) > 1 {
		t.Errorf("SGLang: %v output tokens over %v requests, want 250 a request", m.GenerationTokens, m.Requests)
	}

	found := map[string]Finding{}
	for _, fd := range r.Findings {
		found[fd.Rule+" "+fd.Target] = fd
	}
	for _, e := range sc.Expect {
		fd, ok := found[e.Rule+" "+e.Target]
		if !ok {
			t.Errorf("missing %s on %s", e.Rule, e.Target)
			continue
		}
		if math.Abs(fd.WasteGPUHours-e.GPUHours) > e.Tolerance {
			t.Errorf("%s on %s: %.2f GPU-hours, want %.2f ± %.2f", e.Rule, e.Target, fd.WasteGPUHours, e.GPUHours, e.Tolerance)
		}
		delete(found, e.Rule+" "+e.Target)
	}
	for key, fd := range found {
		if fd.WasteGPUHours > 0 {
			t.Errorf("unexpected waste, %s: %.2f GPU-hours", key, fd.WasteGPUHours)
		}
	}
	if len(r.BlindSpots) != 0 {
		t.Errorf("blind spots: %+v", r.BlindSpots)
	}
}

// scenarioReport analyses one of the committed recordings, unpriced.
func scenarioReport(t *testing.T, name string) *Report {
	t.Helper()
	s, err := snapshot.Read(filepath.Join("..", "..", "testdata", name+".snapshot.json.gz"))
	if err != nil {
		t.Fatal(err)
	}
	f := fleet.Build(s)
	return Run(f, s, price.Resolve(price.NewTable(), f, s), Options{Now: time.Now()})
}
