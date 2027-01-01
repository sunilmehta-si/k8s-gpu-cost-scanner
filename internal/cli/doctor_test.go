package cli

import (
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/fleet"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
	"path/filepath"
	"strings"
	"testing"
)

func TestDoctor(t *testing.T) {
	code, out, _ := run("doctor", "--snapshot", fixture(t))
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	for _, want := range []string{
		"gpucost doctor · synthetic · 4h window\n",
		"✓ kube-state-metrics: GPU requests for 1 pod on 1 node",
		"! kube-state-metrics: no pod owners",
		"- kube-state-metrics: no container restart counts, so pods that crash-loop on their GPUs (GPU011) are reported as idle instead",
		"- kube-state-metrics: no pod readiness, so pods that hold GPUs while not Ready (GPU013) are reported as idle instead",
		"✓ DCGM exporter before 4.9: graphics-engine activity",
		"✓ DCGM exporter: activity for 1 of 1 GPU pod, 100.0% of GPU-hours",
		"- DCGM exporter: no power draw (DCGM_FI_DEV_POWER_USAGE), so the report leaves energy out",
		"- Model servers: none found (vLLM, SGLang, TGI, llama.cpp, TEI or Triton)",
		"- OpenCost: not found",
		"Ready: gpucost scan has what it needs.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor output lacks %q:\n%s", want, out)
		}
	}
}

// doctor --snapshot checks the file and asks no server. Given a server as well it checked the file and said
// "Ready", of a cluster it had not looked at; scan refuses the two together, and so does doctor. The server from
// the environment is not a choice made on the command line, and the snapshot is checked.
func TestDoctorRefusesASnapshotAndAServer(t *testing.T) {
	snap := fixture(t)
	code, out, errOut := run("doctor", "--snapshot", snap, "--prometheus", "http://prometheus.invalid:9090")
	if code != exitUsage || out != "" || !strings.Contains(errOut, "use either --snapshot or --prometheus, not both") {
		t.Errorf("exit %d, want %d\n%s%s", code, exitUsage, out, errOut)
	}
	t.Setenv("GPUCOST_PROMETHEUS_URL", "http://prometheus.invalid:9090")
	if code, out, errOut := run("doctor", "--snapshot", snap); code != 0 || !strings.Contains(out, "Ready: gpucost scan has what it needs.") {
		t.Errorf("with the server in the environment: exit %d\n%s%s", code, out, errOut)
	}
}

// The servers a fleet runs get a line each; the ones it does not run share one.
func TestDoctorListsModelServers(t *testing.T) {
	for file, want := range map[string][]string{
		"demo.snapshot.json.gz": {
			"✓ DCGM exporter: power draw for 11 of 11 GPU pods, so the report gives energy in kWh",
			"✓ kube-state-metrics: container restarts counted; no GPU pod is in a restart loop",
			"✓ kube-state-metrics: pod readiness reported; no GPU pod stayed not Ready",
			"✓ vLLM: serving metrics for 7 GPU pods",
			"✓ TEI: serving metrics for 1 GPU pod\n",
			"- Not found, and fine if you do not run them: SGLang, TGI, llama.cpp, Triton\n",
		},
		"servers.snapshot.json.gz": {
			"✓ SGLang: serving metrics for 1 GPU pod\n",
			"✓ TGI: serving metrics for 2 GPU pods",
			"✓ llama.cpp: serving metrics for 1 GPU pod\n",
			"✓ Triton: serving metrics for 1 GPU pod\n",
			"- Not found, and fine if you do not run them: vLLM, TEI\n",
		},
		"dra.snapshot.json.gz": {
			"✓ kube-state-metrics: GPU requests for 6 pods on 3 nodes",
			"✓ kube-state-metrics: ResourceClaims exported; 6 GPU pods hold GPUs through 5 claims",
			"✓ kube-state-metrics: ResourceSlices exported; 2 nodes offer GPUs through them alone",
			"✓ DCGM exporter: activity for 6 of 6 GPU pods, 100.0% of GPU-hours",
		},
		"faults.snapshot.json.gz": {
			"✓ kube-state-metrics: container restarts counted; 2 GPU pods restarted 5 times or more in the window",
			"✓ kube-state-metrics: pod readiness reported; 3 GPU pods held GPUs while not Ready for 1 hour or more",
		},
	} {
		code, out, errOut := run("doctor", "--snapshot", filepath.Join("..", "..", "testdata", file))
		if code != 0 {
			t.Fatalf("%s: exit %d: %s", file, code, errOut)
		}
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("%s: doctor output lacks %q:\n%s", file, w, out)
			}
		}
		if strings.Contains(out, ": not found (fine if you do not run it") || strings.Contains(out, "none found") {
			t.Errorf("%s: a line for each server the fleet does not run:\n%s", file, out)
		}
	}
}

func TestDoctorFailsWithoutDCGM(t *testing.T) {
	code, out, _ := run("doctor", "--snapshot", fixtureWithout(t, "gpu_activity"))
	if code != exitError || !strings.Contains(out, "✗ DCGM exporter: no GPU activity metrics") {
		t.Errorf("exit %d:\n%s", code, out)
	}
}

// withFailedQuery is a recording as it would be had the server failed one of its queries.
func withFailedQuery(t *testing.T, file, signal string) string {
	t.Helper()
	s, err := snapshot.Read(filepath.Join("..", "..", "testdata", file))
	if err != nil {
		t.Fatal(err)
	}
	delete(s.Range, signal)
	delete(s.Instant, signal)
	s.Note("%s: query failed: prometheus: execution: query processing would load too many samples", signal)
	path := filepath.Join(t.TempDir(), "failed.json")
	if err := snapshot.Write(path, s); err != nil {
		t.Fatal(err)
	}
	return path
}

// The same for what is optional: a failed query counted no restarts and saw no pod's readiness, so doctor cannot say
// that no pod restarted and none was held back.
func TestDoctorDoesNotVouchForAFailedQuery(t *testing.T) {
	for _, c := range []struct{ file, signal, want, not string }{
		{"faults.snapshot.json.gz", "pod_restarts", "! kube-state-metrics: container restarts could not be read", "no GPU pod is in a restart loop"},
		{"faults.snapshot.json.gz", "pod_ready", "! kube-state-metrics: pod readiness could not be read", "no GPU pod stayed not Ready"},
		{"dra.snapshot.json.gz", "dra_claim_devices", "! kube-state-metrics: ResourceClaims could not be read", "no running pod holds a GPU through one"},
		{"demo.snapshot.json.gz", "opencost_gpu_hourly", "! OpenCost: GPU prices could not be read", "OpenCost: GPU prices per node"},
	} {
		path := withFailedQuery(t, c.file, c.signal)
		if c.signal == "opencost_gpu_hourly" {
			s, _ := snapshot.Read(path)
			s.Present = append(s.Present, "node_gpu_hourly_cost")
			snapshot.Write(path, s)
		}
		code, out, _ := run("doctor", "--snapshot", path)
		if code != exitOK || !strings.Contains(out, c.want) || strings.Contains(out, c.not) {
			t.Errorf("%s: exit %d, want %q and not %q:\n%s", c.signal, code, c.want, c.not, out)
		}
	}
}

// A query the server failed leaves its PromQL in the snapshot and no result. The PromQL alone was read as the metric
// being there: doctor named the exporter's version, checked nothing further and said the scan was ready.
func TestDoctorFailsWhenARequiredQueryDid(t *testing.T) {
	for signal, c := range map[string]struct{ want, not string }{
		"gpu_activity":     {"✗ DCGM exporter: its GPU activity could not be read", "graphics-engine activity"},
		"pod_gpu_requests": {"✗ kube-state-metrics: the pods' GPU requests could not be read", "no pod requested nvidia.com/gpu"},
	} {
		code, out, _ := run("doctor", "--snapshot", withFailedQuery(t, "demo.snapshot.json.gz", signal))
		if code != exitError || !strings.Contains(out, c.want) || strings.Contains(out, c.not) || strings.Contains(out, "Ready:") {
			t.Errorf("%s: exit %d, want %q and not %q:\n%s", signal, code, c.want, c.not, out)
		}
	}
	// The exporter's metric is there and no series of it is a GPU's: nothing is tied to a pod either.
	empty := draWithout(t, func(s *snapshot.Snapshot) { s.Range["gpu_activity"] = nil })
	if code, out, _ := run("doctor", "--snapshot", empty); code != exitError || !strings.Contains(out, "✗ DCGM exporter: no GPU activity in the window") {
		t.Errorf("no activity: exit %d:\n%s", code, out)
	}
}

func TestExplain(t *testing.T) {
	code, out, _ := run("explain")
	if code != 0 || !strings.Contains(out, "GPU005  excess-replicas") || !strings.Contains(out, "GPU007  oversized-gpu    Work much smaller than the GPU (advice") {
		t.Errorf("explain list: %d\n%s", code, out)
	}
	code, out, _ = run("explain", "idle-gpu")
	if code != 0 || !strings.HasPrefix(out, "GPU001 idle-gpu: GPUs held but never used") || !strings.Contains(out, "ttlSecondsAfterFinished") {
		t.Errorf("explain idle-gpu: %d\n%s", code, out)
	}
	// The help says to run any command with -h.
	for _, h := range []string{"-h", "--help"} {
		if code, _, errOut := run("explain", h); code != 0 || !strings.Contains(errOut, "Usage: gpucost explain [RULE]") {
			t.Errorf("explain %s: exit %d: %s", h, code, errOut)
		}
	}
	if code, _, errOut := run("explain", "--no-such-flag"); code != exitUsage || !strings.Contains(errOut, "no-such-flag") {
		t.Errorf("explain --no-such-flag: exit %d: %s", code, errOut)
	}
	if code, _, _ := run("explain", "GPU999"); code != exitUsage {
		t.Errorf("unknown rule: exit %d", code)
	}
	// Of the rules whose findings are advice, low-duty alone reports idle GPU-hours. GPU012's are hours of work,
	// GPU014's are waste GPU004 counts, and the others have none.
	for _, r := range analyze.Rules {
		_, out, _ := run("explain", r.Rule)
		if got := strings.Contains(out, "\nAdvice: "); got == r.Counted {
			t.Errorf("explain %s: says it is advice: %v\n%s", r.Rule, got, out)
		}
		if got := strings.Contains(out, "reported as idle time"); got != (r.Rule == "GPU006") {
			t.Errorf("explain %s: says its GPU-hours are reported as idle time: %v\n%s", r.Rule, got, out)
		}
	}
}

// draWithout is the recording of the fleet that hands out GPUs through Dynamic Resource Allocation, changed.
func draWithout(t *testing.T, change func(*snapshot.Snapshot)) string {
	t.Helper()
	s, err := snapshot.Read(filepath.Join("..", "..", "testdata", "dra.snapshot.json.gz"))
	if err != nil {
		t.Fatal(err)
	}
	change(s)
	path := filepath.Join(t.TempDir(), "dra.json")
	if err := snapshot.Write(path, s); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDoctorOnDynamicResourceAllocation(t *testing.T) {
	drop := func(signals ...string) func(*snapshot.Snapshot) {
		return func(s *snapshot.Snapshot) {
			for _, sig := range signals {
				delete(s.Range, sig)
				delete(s.Instant, sig)
				delete(s.Queries, sig)
			}
		}
	}
	for name, c := range map[string]struct {
		change func(*snapshot.Snapshot)
		want   []string
		not    []string
	}{
		// kube-state-metrics older than 2.21, or without resourceclaims in --resources: pods refer to claims
		// nothing describes.
		"claims not exported": {
			drop("dra_claim_devices", "dra_claim_pods", "node_dra_devices"),
			[]string{
				"! kube-state-metrics: 5 pods refer to ResourceClaims, and no ResourceClaim is exported",
				"Run kube-state-metrics 2.21.0 or later with resourceclaims and resourceslices added to --resources.",
			},
			[]string{"ResourceSlices"},
		},
		"claims without slices": {
			drop("node_dra_devices"),
			[]string{
				"✓ kube-state-metrics: ResourceClaims exported; 6 GPU pods hold GPUs through 5 claims",
				"! kube-state-metrics: no ResourceSlices, so GPUs that nodes offer through Dynamic Resource Allocation and no pod claimed cannot be found",
			},
			[]string{"no allocatable GPUs per node"},
		},
		// The exporter runs without its DRA support: it reports every GPU and names no pod on them.
		"exporter names no pod": {
			func(s *snapshot.Snapshot) {
				for _, sig := range []string{"gpu_activity", "gpu_memory_used_bytes"} {
					for _, series := range s.Range[sig] {
						for _, l := range []string{"exported_namespace", "exported_pod", "exported_container"} {
							delete(series.Labels, l)
						}
					}
				}
			},
			[]string{
				"! DCGM exporter: no GPU tied to 6 of 6 GPU pods that hold GPUs through ResourceClaims",
				"--kubernetes-enable-dra (KUBERNETES_ENABLE_DRA=true)",
			},
			nil,
		},
	} {
		_, out, _ := run("doctor", "--snapshot", draWithout(t, c.change))
		for _, w := range c.want {
			if !strings.Contains(strings.Join(strings.Fields(out), " "), w) {
				t.Errorf("%s: doctor output lacks %q:\n%s", name, w, out)
			}
		}
		for _, n := range c.not {
			if strings.Contains(out, n) {
				t.Errorf("%s: doctor output has %q:\n%s", name, n, out)
			}
		}
	}
	// A cluster with no sign of DRA hears nothing about it.
	_, out, _ := run("doctor", "--snapshot", filepath.Join("..", "..", "testdata", "demo.snapshot.json.gz"))
	if strings.Contains(out, "ResourceClaim") || strings.Contains(out, "ResourceSlice") {
		t.Errorf("the demo fleet has no ResourceClaims, yet:\n%s", out)
	}
}

// Doctor says whether node labels name the pools, and which labels to export when none does.
func TestDoctorOnNodePools(t *testing.T) {
	code, out, errOut := run("doctor", "--snapshot", filepath.Join("..", "..", "testdata", "pools.snapshot.json.gz"))
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if want := "✓ kube-state-metrics: node labels name the pool of 9 of 9 GPU nodes, in 3 pools; spot or on-demand known for each\n"; !strings.Contains(out, want) {
		t.Errorf("doctor lacks %q:\n%s", want, out)
	}
	if strings.Contains(out, "--metric-labels-allowlist") {
		t.Errorf("a fleet with pool labels told to export them:\n%s", out)
	}
	// The demo fleet's nodes carry no pool label: optional, said once, with the flag that exports them.
	code, out, errOut = run("doctor", "--snapshot", filepath.Join("..", "..", "testdata", "demo.snapshot.json.gz"))
	if code != 0 {
		t.Fatalf("a fleet without pool labels fails doctor: exit %d: %s", code, errOut)
	}
	for _, want := range []string{
		"  - Node pools: no node label names a pool",
		"--metric-labels-allowlist=nodes=[...]",
		"karpenter.sh/nodepool", "cloud.google.com/gke-nodepool", "eks.amazonaws.com/nodegroup", "kubernetes.azure.com/agentpool",
		"Ready: gpucost scan has what it needs.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor lacks %q:\n%s", want, out)
		}
	}
	// The optional lines come after the checks that passed.
	if strings.Index(out, "- Node pools") < strings.LastIndex(out, "✓ DCGM") {
		t.Errorf("an optional line among the checks:\n%s", out)
	}
}

func TestDiagnosePools(t *testing.T) {
	node := func(pool, capacity string) *fleet.Node { return &fleet.Node{Pool: pool, Capacity: capacity} }
	for _, c := range []struct {
		nodes        map[string]*fleet.Node
		status, text string
	}{
		{map[string]*fleet.Node{"a": node("p", "spot")}, "", ""},
		{map[string]*fleet.Node{"a": node("p", "spot"), "b": node("p", ""), "c": node("", "")}, "ok", "the pool of 2 of 3 GPU nodes, in 1 pool; spot or on-demand known for 1"},
		{map[string]*fleet.Node{"a": node("p", ""), "b": node("q", "")}, "ok", "the pool of 2 of 2 GPU nodes, in 2 pools; none says whether it is spot or on-demand"},
		{map[string]*fleet.Node{"a": node("", ""), "b": node("", "")}, "skip", "no node label names a pool"},
	} {
		got := diagnosePools(&fleet.Fleet{Nodes: c.nodes})
		if c.status == "" {
			if len(got) != 0 {
				t.Errorf("one node: %+v", got)
			}
			continue
		}
		if len(got) != 1 || got[0].status != c.status || !strings.Contains(got[0].text, c.text) {
			t.Errorf("got %+v, want %s %q", got, c.status, c.text)
		}
	}
}
