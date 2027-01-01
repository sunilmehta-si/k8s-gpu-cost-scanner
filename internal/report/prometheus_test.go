package report

import (
	"regexp"
	"strings"
	"testing"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
)

func renderProm(t *testing.T, r *analyze.Report) string {
	t.Helper()
	var b strings.Builder
	if err := Prometheus(&b, r); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestPrometheus(t *testing.T) {
	r := sampleReport()
	r.Summary.WasteCostPerMonth, r.Summary.EnergyKWh = 20440, 2
	r.Namespaces = []analyze.NamespaceCost{
		{Namespace: "research", Pods: 1, GPUHours: 24, Cost: 96, Priced: true, WasteGPUHours: 24},
		{Namespace: "ml", Pods: 3, GPUHours: 48, Cost: 192, Priced: true, Activity: 0.41, Measured: true},
	}
	out := renderProm(t, r)
	for _, want := range []string{
		"# HELP gpucost_info The gpucost that wrote these metrics.\n# TYPE gpucost_info gauge\ngpucost_info{version=\"test\"} 1\n",
		"gpucost_window_seconds 86400\n",
		"gpucost_window_end_timestamp_seconds 1794477600\n",
		"gpucost_nodes 2\n", "gpucost_gpu_pods 3\n",
		// 240 GPU-hours requested, in GPU-seconds.
		"gpucost_requested_gpu_seconds 864000\n",
		"gpucost_gpu_activity_ratio 0.31\n",
		`gpucost_requested_cost{currency="USD"} 960` + "\n",
		"gpucost_waste_gpu_seconds 604800\n",
		`gpucost_waste_cost{currency="USD"} 672` + "\n",
		`gpucost_waste_cost_per_month{currency="USD"} 20440` + "\n",
		// 2 kWh is 7.2 MJ.
		"gpucost_energy_joules 7200000\n",
		// Every severity, the empty ones at zero.
		`gpucost_findings{severity="high"} 2` + "\n", `gpucost_findings{severity="medium"} 0` + "\n",
		`gpucost_findings{severity="low"} 0` + "\n", `gpucost_findings{severity="info"} 1` + "\n",
		`gpucost_finding_waste_gpu_seconds{rule="GPU001",slug="idle-gpu",severity="high",namespace="research",target="research/notebook-0"} 86400` + "\n",
		// A node's finding has no namespace, and so no namespace label.
		`gpucost_finding_waste_gpu_seconds{rule="GPU004",slug="stranded-gpus",severity="high",target="node/gpu-b"} 518400` + "\n",
		// Advice is there at zero, and has no cost.
		`gpucost_finding_waste_gpu_seconds{rule="GPU007",slug="oversized-gpu",severity="info",target="ml/small-0"} 0` + "\n",
		`gpucost_finding_waste_cost{rule="GPU004",slug="stranded-gpus",severity="high",target="node/gpu-b",currency="USD"} 576` + "\n",
		`gpucost_namespace_requested_gpu_seconds{namespace="ml"} 172800` + "\n",
		`gpucost_namespace_waste_gpu_seconds{namespace="research"} 86400` + "\n",
		`gpucost_namespace_gpu_activity_ratio{namespace="ml"} 0.41` + "\n",
		`gpucost_model_cost_per_million_tokens{namespace="ml",workload="Deployment/llama",model="meta-llama/Llama-3.1-8B-Instruct",engine="vllm",currency="USD"} 15.61` + "\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("metrics lack %q", want)
		}
	}
	if strings.Contains(out, `gpucost_finding_waste_cost{rule="GPU007"`) || strings.Contains(out, `gpucost_namespace_gpu_activity_ratio{namespace="research"}`) ||
		strings.Contains(out, "gpucost_emissions") {
		t.Errorf("a figure that was not measured is reported:\n%s", out)
	}
	checkExposition(t, out)
}

// checkExposition checks the shape the text format requires: each family declared once, before its samples, and
// every sample line well formed. hack/e2e.sh runs promtool over the real thing.
func checkExposition(t *testing.T, out string) {
	t.Helper()
	sample := regexp.MustCompile(`^([a-z_]+)(\{([a-z_]+="(\\.|[^"\\])*",?)+\})? -?[0-9.e+-]+$`)
	declared, current, seen := map[string]bool{}, "", map[string]bool{}
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "# HELP "):
			current = strings.Fields(line)[2]
			if declared[current] {
				t.Errorf("%s is declared twice", current)
			}
			declared[current] = true
		case strings.HasPrefix(line, "# TYPE "):
			if f := strings.Fields(line); f[2] != current || f[3] != "gauge" {
				t.Errorf("TYPE out of place: %s", line)
			}
		default:
			m := sample.FindStringSubmatch(line)
			if m == nil || m[1] != current {
				t.Errorf("bad sample under %s: %s", current, line)
			}
			// One sample per series: a second is refused by the Pushgateway and by promtool.
			if id := line[:strings.LastIndex(line, " ")]; seen[id] {
				t.Errorf("series written twice: %s", id)
			} else {
				seen[id] = true
			}
		}
	}
}

// Names from the cluster go into label values escaped.
func TestPrometheusEscapesLabelValues(t *testing.T) {
	r := sampleReport()
	r.Models[0].Model = "a\"b\\c\nd"
	out := renderProm(t, r)
	if want := `model="a\"b\\c\nd"`; !strings.Contains(out, want) {
		t.Errorf("metrics lack %s:\n%s", want, out)
	}
	checkExposition(t, out)
}

// Without prices there is no cost at zero that reads as free; without measurement, no activity.
func TestPrometheusLeavesOutWhatWasNotKnown(t *testing.T) {
	r := sampleReport()
	r.Summary.PricedShare, r.Summary.OfferedCost, r.Summary.MeasuredGPUHours = 0, 0, 0
	for i := range r.Findings {
		r.Findings[i].Priced = false
	}
	r.Models[0].Priced = false
	out := renderProm(t, r)
	if strings.Contains(out, "_cost") || strings.Contains(out, "gpucost_gpu_activity_ratio") {
		t.Errorf("unknown figures reported:\n%s", out)
	}
	if !strings.Contains(out, "gpucost_priced_ratio 0\n") || !strings.Contains(out, "gpucost_waste_gpu_seconds 604800\n") {
		t.Errorf("metrics:\n%s", out)
	}
	checkExposition(t, out)
}

// Two idle pods of one Deployment are two findings with one target: one series, their sum.
func TestPrometheusAddsUpFindingsOfOneSeries(t *testing.T) {
	r := sampleReport()
	idle := analyze.Finding{Rule: "GPU001", Slug: "idle-gpu", Severity: analyze.Medium, Namespace: "ml", Target: "ml/Deployment/batch",
		Pods: []string{"batch-0"}, WasteGPUHours: 2, WasteCost: 8, Priced: true}
	other := idle
	other.Pods, other.WasteGPUHours, other.WasteCost = []string{"batch-1"}, 3, 12
	r.Findings = append(r.Findings, idle, other)
	out := renderProm(t, r)
	checkExposition(t, out)
	for _, want := range []string{
		`gpucost_finding_waste_gpu_seconds{rule="GPU001",slug="idle-gpu",severity="medium",namespace="ml",target="ml/Deployment/batch"} 18000` + "\n",
		`gpucost_finding_waste_cost{rule="GPU001",slug="idle-gpu",severity="medium",namespace="ml",target="ml/Deployment/batch",currency="USD"} 20` + "\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("metrics lack %q", want)
		}
	}
	// A cost known for one of the pods only is no cost of the series.
	r.Findings[len(r.Findings)-1].Priced, r.Findings[len(r.Findings)-1].WasteCost = false, 0
	if out := renderProm(t, r); strings.Contains(out, `gpucost_finding_waste_cost{rule="GPU001",slug="idle-gpu",severity="medium"`) {
		t.Errorf("a partly priced series has a cost:\n%s", out)
	}
}

// A Deployment rolled from vLLM to SGLang inside the window serves the same model name from two engines, and the
// report has a model cost for each. Without the engine as a label they were two samples of one series, which makes
// the Pushgateway refuse the push and the textfile collector drop the file.
func TestPrometheusModelSeriesNameTheEngine(t *testing.T) {
	r := sampleReport()
	sg := r.Models[0]
	sg.Engine, sg.GPUHours, sg.CostPerMillionTokens = "sglang", 6, 12.5
	r.Models = append(r.Models, sg)
	out := renderProm(t, r)
	checkExposition(t, out)
	for _, want := range []string{
		`gpucost_model_gpu_seconds{namespace="ml",workload="Deployment/llama",model="meta-llama/Llama-3.1-8B-Instruct",engine="sglang"} 21600` + "\n",
		`gpucost_model_gpu_seconds{namespace="ml",workload="Deployment/llama",model="meta-llama/Llama-3.1-8B-Instruct",engine="vllm"} 172800` + "\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("metrics lack %q\n%s", want, out)
		}
	}
}

// An embedding model reads tokens and generates none: the table, Markdown and HTML reports give its cost per million
// input tokens, and the metrics gave nothing.
func TestPrometheusInputOnlyModelCost(t *testing.T) {
	r := sampleReport()
	r.Models = append(r.Models, analyze.ModelCost{
		Namespace: "search", Workload: "Deployment/embedder", Model: "bge-large", Engine: "tei", GPUHours: 24, Cost: 16.86, Priced: true,
		PromptTokens: 15_600_000, CostPerMillionInputTokens: 1.08, GPUHoursPerMillionInputTokens: 1.54,
	})
	out := renderProm(t, r)
	checkExposition(t, out)
	want := `gpucost_model_cost_per_million_input_tokens{namespace="search",workload="Deployment/embedder",model="bge-large",engine="tei",currency="USD"} 1.08` + "\n"
	if !strings.Contains(out, want) {
		t.Errorf("metrics lack %q\n%s", want, out)
	}
	if strings.Contains(out, `gpucost_model_cost_per_million_tokens{namespace="search"`) {
		t.Error("an input-only model has a cost per million output tokens")
	}
	// Without a price there is no cost.
	r.Models[len(r.Models)-1].Priced = false
	if out := renderProm(t, r); strings.Contains(out, "gpucost_model_cost_per_million_input_tokens") {
		t.Error("an unpriced model has a cost per million input tokens")
	}
}
