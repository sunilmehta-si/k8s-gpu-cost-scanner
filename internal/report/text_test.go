package report

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
)

func TestText(t *testing.T) {
	var buf bytes.Buffer
	if err := Text(&buf, sampleReport(), TextOptions{}); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"gpucost · 1d window ending 2026-11-12 10:00 UTC · http://prometheus.monitoring:9090",
		"2 nodes · 3 GPU pods · 384.0 GPU-hours offered · 240.0 requested (62.5%)",
		"Recoverable waste $672.00 · 168.0 GPU-hours · 3 findings (2 high, 1 info)",
		"HIGH   GPU004 GPUs no pod requested · node/gpu-b · 144.0 GPU-hours · $576.00",
		"→ Let the cluster autoscaler remove the node.",
		"meta-llama/Llama-3.1-8B-Instruct",
		"12.3M",
		"$15.61",
		"(1 more finding of severity info; --verbose shows it)",
		"B001 GPU time without activity data · 12.0 GPU-hours (5.0%)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("text report lacks %q\n%s", want, out)
		}
	}
	if strings.Contains(out, "GPU007") || strings.Contains(out, "Queries") {
		t.Error("info findings or queries shown without --verbose")
	}
	buf.Reset()
	Text(&buf, sampleReport(), TextOptions{Verbose: true})
	if !strings.Contains(buf.String(), "GPU007") || !strings.Contains(buf.String(), "DCGM_FI_PROF_GR_ENGINE_ACTIVE") {
		t.Error("--verbose hides info findings or queries")
	}
}

func TestTextWithoutPrices(t *testing.T) {
	r := sampleReport()
	r.Summary.PricedShare, r.Summary.OfferedCost = 0, 0
	var buf bytes.Buffer
	Text(&buf, r, TextOptions{})
	if !strings.Contains(buf.String(), "No prices: costs are in GPU-hours") || strings.Contains(buf.String(), "Recoverable waste $") {
		t.Errorf("unpriced report:\n%s", buf.String())
	}
}

// A model that generates nothing shows its input tokens and its price per million of them, marked as input.
func TestModelsTableMarksInputOnlyModels(t *testing.T) {
	r := sampleReport()
	r.Models = append(r.Models, analyze.ModelCost{
		Namespace: "search", Workload: "Deployment/embedder", Model: "(unnamed)", Engine: "tei", GPUHours: 24, Cost: 16.8, Priced: true,
		PromptTokens: 62.2e6, CostPerMillionInputTokens: 0.27, GPUHoursPerMillionInputTokens: 0.39,
	}, analyze.ModelCost{
		Namespace: "search", Workload: "Deployment/unpriced", Model: "(unnamed)", Engine: "tei", GPUHours: 24,
		PromptTokens: 12e6, GPUHoursPerMillionInputTokens: 2,
	})
	for name, render := range map[string]func(*bytes.Buffer) error{
		"text":     func(b *bytes.Buffer) error { return Text(b, r, TextOptions{}) },
		"markdown": func(b *bytes.Buffer) error { return Markdown(b, r) },
	} {
		var buf bytes.Buffer
		if err := render(&buf); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"62.2M input", "$0.27 input", "12.0M input", "2.00 GPU-h input"} {
			if !strings.Contains(buf.String(), want) {
				t.Errorf("%s report lacks %q\n%s", name, want, buf.String())
			}
		}
	}
}

func TestEnergyIsShownWhereTheExporterReportedPower(t *testing.T) {
	r := sampleReport()
	render := func() string {
		var out strings.Builder
		for _, f := range []func(*bytes.Buffer) error{
			func(b *bytes.Buffer) error { return Text(b, r, TextOptions{}) },
			func(b *bytes.Buffer) error { return Markdown(b, r) },
		} {
			var buf bytes.Buffer
			if err := f(&buf); err != nil {
				t.Fatal(err)
			}
			out.WriteString(buf.String())
		}
		return out.String()
	}
	if got := render(); strings.Contains(got, "kWh drawn") || strings.Contains(got, "Energy drawn") {
		t.Errorf("a report with no power data has an energy line\n%s", got)
	}
	r.Summary.EnergyKWh, r.Summary.PoweredShare = 1234.56, 0.875
	got := render()
	for _, want := range []string{
		"Energy 1,234.6 kWh drawn by requested GPUs (power reported for 87.5% of their GPU-hours)",
		"| Energy drawn by requested GPUs | 1,234.6 kWh (power reported for 87.5% of GPU-hours) |",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("report lacks %q\n%s", want, got)
		}
	}
	if energyCell(0) != "n/a" || energyCell(12.34) != "12.3" {
		t.Errorf("energyCell = %q and %q", energyCell(0), energyCell(12.34))
	}
}

// A server that counts requests and no tokens, as Triton does, is not shown as having produced nothing.
func TestModelsTableShowsRequestsWhereThereAreNoTokenCounts(t *testing.T) {
	r := sampleReport()
	r.Models = []analyze.ModelCost{
		{Namespace: "serve", Workload: "Deployment/triton", Model: "2 models", Engine: "triton", GPUHours: 24, Cost: 16.8, Priced: true, Requests: 211300},
		{Namespace: "serve", Workload: "Deployment/unused", Model: "(unnamed)", Engine: "tgi", GPUHours: 24, Cost: 16.8, Priced: true},
	}
	for name, render := range map[string]func(*bytes.Buffer) error{
		"text":     func(b *bytes.Buffer) error { return Text(b, r, TextOptions{}) },
		"markdown": func(b *bytes.Buffer) error { return Markdown(b, r) },
	} {
		var buf bytes.Buffer
		if err := render(&buf); err != nil {
			t.Fatal(err)
		}
		got := buf.String()
		if !strings.Contains(got, "211.3K requests") || !strings.Contains(got, "no token counts") {
			t.Errorf("%s: the Triton row lacks its requests\n%s", name, got)
		}
		// The server nobody called still reads 0 and no output.
		if strings.Count(got, "no output") != 1 {
			t.Errorf("%s: want one row with no output\n%s", name, got)
		}
	}
}

// One node and one pod are not "1 nodes" and "1 GPU pods".
func TestTextCountsInTheSingular(t *testing.T) {
	r := sampleReport()
	r.Summary.Nodes, r.Summary.Pods = 1, 1
	var b strings.Builder
	if err := Text(&b, r, TextOptions{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "  1 node · 1 GPU pod · ") || !strings.Contains(b.String(), "(1 more finding of severity info; --verbose shows it)") {
		t.Errorf("summary line:\n%s", b.String())
	}
}

// GPU012's GPU-hours are in use, not wasted, and each format says so.
func TestFormatsSayGPUHoursInUse(t *testing.T) {
	r := sampleReport()
	r.Findings = append(r.Findings, analyze.Finding{
		Rule: "GPU012", Slug: "unrequested-use", Title: "GPUs busy that no pod requested", Severity: analyze.Medium,
		Target: "node/gpu-b", Node: "gpu-b", BusyGPUHours: 16, BusyCost: 64, Priced: true,
		Evidence: []string{"2 GPUs ran work"}, Recommendation: "Have it request its GPUs.",
	})
	var text, md strings.Builder
	if err := Text(&text, r, TextOptions{}); err != nil {
		t.Fatal(err)
	}
	if want := "MEDIUM GPU012 GPUs busy that no pod requested · node/gpu-b · 16.0 GPU-hours in use · $64.00 charged to nobody\n"; !strings.Contains(text.String(), want) {
		t.Errorf("text lacks %q:\n%s", want, text.String())
	}
	if err := Markdown(&md, r); err != nil {
		t.Fatal(err)
	}
	if want := "| medium | GPU012 | GPUs busy that no pod requested | `node/gpu-b` | 16.0 GPU-h in use, not waste |"; !strings.Contains(md.String(), want) {
		t.Errorf("markdown lacks %q:\n%s", want, md.String())
	}
	r.Findings[len(r.Findings)-1].Priced = false
	text.Reset()
	if err := Text(&text, r, TextOptions{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "node/gpu-b · 16.0 GPU-hours in use\n") {
		t.Errorf("unpriced:\n%s", text.String())
	}
}

// Accepted findings are listed apart, with why and until when, in text and Markdown.
func TestFormatsListAcceptedFindings(t *testing.T) {
	r := sampleReport()
	r.Accepted = []analyze.AcceptedFinding{
		{Finding: r.Findings[0], Reason: "launch headroom", Until: "2027-01-31"},
		{Finding: r.Findings[2]},
	}
	r.Findings = r.Findings[1:2]
	r.Summary.AcceptedGPUHours, r.Summary.AcceptedCost = 144, 576
	r.AcceptNotes = []string{"line 9: the acceptance of GPU004 on node/gone covers no finding of this report and can go"}
	var text, md strings.Builder
	if err := Text(&text, r, TextOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"  Accepted, and in no total above: 2 findings · $576.00 · 144.0 GPU-hours\n",
		"\nAccepted findings\n  GPU004 GPUs no pod requested · node/gpu-b · 144.0 GPU-hours · $576.00\n         accepted until 2027-01-31: launch headroom\n",
		"  GPU007 Work much smaller than the GPU · ml/small-0\n         accepted with no end date\n",
		"  ! line 9: the acceptance of GPU004 on node/gone covers no finding",
	} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("text lacks %q:\n%s", want, text.String())
		}
	}
	if err := Markdown(&md, r); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"| Accepted, in no total above | 2 findings · $576.00 · 144.0 GPU-hours |",
		"### Accepted findings\n\n| Rule | Finding | Target | Waste | Accepted |",
		"| GPU004 | GPUs no pod requested | `node/gpu-b` | $576.00 (144.0 GPU-h) | until 2027-01-31: launch headroom |",
		"| GPU007 | Work much smaller than the GPU | `ml/small-0` | advice | with no end date |",
		"- line 9: the acceptance of GPU004 on node/gone covers no finding of this report and can go\n",
	} {
		if !strings.Contains(md.String(), want) {
			t.Errorf("markdown lacks %q:\n%s", want, md.String())
		}
	}
}

// The node table is there for a fleet of several nodes, in text and Markdown, and left out for one node.
func TestFormatsShowNodes(t *testing.T) {
	r := sampleReport()
	r.Nodes = []analyze.NodeUse{
		{Node: "gpu-b", GPU: "h100-80gb", GPUs: 8, Pods: 1, OfferedGPUHours: 192, RequestedGPUHours: 48, Activity: 0.41, Measured: true, Cost: 768, Priced: true, WasteGPUHours: 144},
		{Node: "gpu-a", GPU: "unknown", GPUs: 2.5, Pods: 2, OfferedGPUHours: 192, RequestedGPUHours: 192},
	}
	var text, md strings.Builder
	if err := Text(&text, r, TextOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"\nNodes\n  NODE   GPU        GPUS  PODS  OFFERED  REQUESTED       ACTIVITY  COST      WASTE GPU-HOURS\n",
		"  gpu-b  h100-80gb  8     1     192.0    48.0 (25.0%)    41.0%     $768.00   144.0\n",
		"  gpu-a  -          2.5   2     192.0    192.0 (100.0%)  n/a       unpriced  0.0\n",
	} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("text lacks %q:\n%s", want, text.String())
		}
	}
	if err := Markdown(&md, r); err != nil {
		t.Fatal(err)
	}
	if want := "| gpu-b | h100-80gb | 8 | 1 | 192.0 | 48.0 (25.0%) | 41.0% | $768.00 | 144.0 GPU-h |"; !strings.Contains(md.String(), want) {
		t.Errorf("markdown lacks %q:\n%s", want, md.String())
	}
	r.Nodes = r.Nodes[:1]
	text.Reset()
	if err := Text(&text, r, TextOptions{}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text.String(), "\nNodes\n") {
		t.Errorf("a table for one node:\n%s", text.String())
	}
}

func TestMonthlyProjection(t *testing.T) {
	r := sampleReport()
	r.Summary.WasteGPUHoursPerMonth, r.Summary.WasteCostPerMonth = 5110, 20440
	if got, want := monthly(r), "at this rate $20,440.00 a month (5,110 GPU-hours over 730 hours)"; got != want {
		t.Errorf("monthly = %q, want %q", got, want)
	}
	var text, md strings.Builder
	if err := Text(&text, r, TextOptions{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "3 findings (2 high, 1 info)\n         at this rate $20,440.00 a month") {
		t.Errorf("text:\n%s", text.String())
	}
	if err := Markdown(&md, r); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(md.String(), "| | at this rate $20,440.00 a month (5,110 GPU-hours over 730 hours) |") {
		t.Errorf("markdown:\n%s", md.String())
	}
	// Without prices the projection is in GPU-hours; a window of a month needs none; nor does a clean fleet.
	r.Summary.PricedShare, r.Summary.OfferedCost = 0, 0
	if got := monthly(r); got != "at this rate 5,110 GPU-hours a month (730 hours)" {
		t.Errorf("unpriced = %q", got)
	}
	r.Window.Start = r.Window.End.Add(-31 * 24 * time.Hour)
	if got := monthly(r); got != "" {
		t.Errorf("a month's window projects %q", got)
	}
	r = sampleReport()
	if got := monthly(r); got != "" {
		t.Errorf("no waste projects %q", got)
	}
}

// The GPU model table is there for a fleet of several products, in every format that has tables.
func TestFormatsShowGPUModels(t *testing.T) {
	r := sampleReport()
	r.GPUModels = []analyze.GPUModelUse{
		{GPU: "h100-80gb", Nodes: 2, GPUs: 16, OfferedGPUHours: 384, RequestedGPUHours: 288, Activity: 0.45, Measured: true, Cost: 1536, Priced: true, WasteGPUHours: 96},
		{GPU: "unknown", Nodes: 1, GPUs: 4, OfferedGPUHours: 96, RequestedGPUHours: 96},
	}
	var text, md, page strings.Builder
	if err := Text(&text, r, TextOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"\nGPU models\n  GPU        NODES  GPUS  OFFERED  REQUESTED      ACTIVITY  COST       WASTE GPU-HOURS\n",
		"  h100-80gb  2      16    384.0    288.0 (75.0%)  45.0%     $1,536.00  96.0\n",
		"  -          1      4     96.0     96.0 (100.0%)  n/a       unpriced   0.0\n",
	} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("text lacks %q:\n%s", want, text.String())
		}
	}
	if err := Markdown(&md, r); err != nil {
		t.Fatal(err)
	}
	if want := "| h100-80gb | 2 | 16 | 384.0 | 288.0 (75.0%) | 45.0% | $1,536.00 | 96.0 GPU-h |"; !strings.Contains(md.String(), want) {
		t.Errorf("markdown lacks %q", want)
	}
	if err := HTML(&page, r); err != nil {
		t.Fatal(err)
	}
	if want := `<h2>GPU models</h2>`; !strings.Contains(page.String(), want) || !strings.Contains(page.String(), `<td>h100-80gb</td><td class="n">2</td><td class="n">16</td>`) {
		t.Errorf("page lacks the GPU model table")
	}
	r.GPUModels = r.GPUModels[:1]
	text.Reset()
	Text(&text, r, TextOptions{})
	if strings.Contains(text.String(), "\nGPU models\n") {
		t.Errorf("a table for one product")
	}
}

// Waste by rule is shown when some rule has several findings, and not when it would repeat the findings.
func TestFormatsShowWasteByRule(t *testing.T) {
	r := sampleReport()
	one := []analyze.RuleWaste{
		{Rule: "GPU004", Title: "GPUs no pod requested", Findings: 1, WasteGPUHours: 144, WasteCost: 576, Priced: true},
		{Rule: "GPU001", Title: "GPUs held but never used", Findings: 1, WasteGPUHours: 24, WasteCost: 96, Priced: true},
	}
	r.WasteByRule = one
	var text, md, page strings.Builder
	Text(&text, r, TextOptions{})
	if strings.Contains(text.String(), "Waste by rule") {
		t.Errorf("a table that repeats the findings:\n%s", text.String())
	}
	r.WasteByRule = []analyze.RuleWaste{
		{Rule: "GPU001", Title: "GPUs held but never used", Findings: 14, WasteGPUHours: 336, WasteCost: 1200, Priced: false},
		{Rule: "GPU004", Title: "GPUs no pod requested", Findings: 1, WasteGPUHours: 144, WasteCost: 576, Priced: true},
		{Rule: "GPU010", Title: "Pod used only some of its GPUs", Findings: 2, WasteGPUHours: 16},
	}
	text.Reset()
	if err := Text(&text, r, TextOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"\nWaste by rule\n  RULE    WHAT                            FINDINGS  GPU-HOURS  COST\n",
		"  GPU001  GPUs held but never used        14        336.0      at least $1,200.00\n",
		"  GPU004  GPUs no pod requested           1         144.0      $576.00\n",
		"  GPU010  Pod used only some of its GPUs  2         16.0       unpriced\n\nFindings\n",
	} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("text lacks %q:\n%s", want, text.String())
		}
	}
	if err := Markdown(&md, r); err != nil {
		t.Fatal(err)
	}
	if want := "### Waste by rule\n\n| Rule | What | Findings | GPU-hours | Cost |\n|---|---|---|---|---|\n| GPU001 | GPUs held but never used | 14 | 336.0 | at least $1,200.00 |\n"; !strings.Contains(md.String(), want) {
		t.Errorf("markdown lacks %q:\n%s", want, md.String())
	}
	if err := HTML(&page, r); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.String(), `<h2>Waste by rule</h2>`) || !strings.Contains(page.String(), `<td>GPU001</td><td>GPUs held but never used</td><td class="n">14</td><td class="n">336.0</td><td class="n">at least $1,200.00</td>`) {
		t.Errorf("page lacks waste by rule")
	}
}
