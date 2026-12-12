package cli

import (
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

func TestExplain(t *testing.T) {
	code, out, _ := run("explain")
	if code != 0 || !strings.Contains(out, "GPU005  excess-replicas") || !strings.Contains(out, "GPU007  oversized-gpu    Work much smaller than the GPU (advice") {
		t.Errorf("explain list: %d\n%s", code, out)
	}
	code, out, _ = run("explain", "idle-gpu")
	if code != 0 || !strings.HasPrefix(out, "GPU001 idle-gpu: GPUs held but never used") || !strings.Contains(out, "ttlSecondsAfterFinished") {
		t.Errorf("explain idle-gpu: %d\n%s", code, out)
	}
	if code, _, _ := run("explain", "GPU999"); code != exitUsage {
		t.Errorf("unknown rule: exit %d", code)
	}
}
