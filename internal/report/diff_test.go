package report

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/diff"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/trend"
)

// sampleDiff compares the sample report with the same fleet a week later: the stranded node smaller, the notebook
// gone, a new idle stretch, the model cheaper per token.
func sampleDiff(t *testing.T) *diff.Result {
	t.Helper()
	before, after := sampleReport(), sampleReport()
	after.Window.Start, after.Window.End = after.Window.Start.Add(7*24*time.Hour), after.Window.End.Add(7*24*time.Hour)
	after.Findings = []analyze.Finding{
		{Rule: "GPU004", Slug: "stranded-gpus", Title: "GPUs no pod requested", Severity: analyze.Medium, Target: "node/gpu-b",
			WasteGPUHours: 48, WasteCost: 192, Priced: true},
		{Rule: "GPU008", Slug: "idle-stretch", Title: "Model served nobody for hours at a time", Severity: analyze.Low,
			Target: "support/Deployment/helpdesk", WasteGPUHours: 13, WasteCost: 9.1, Priced: true},
		after.Findings[2],
	}
	after.Summary.WasteGPUHours, after.Summary.WasteCost, after.Summary.Activity = 61, 201.1, 0.385
	after.Summary.EnergyKWh, before.Summary.EnergyKWh = 110, 124.1
	after.Models[0].GPUHours, after.Models[0].Cost, after.Models[0].CostPerMillionTokens = 36, 144, 11.5
	d, err := diff.Compare(before, after, diff.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestDiffText(t *testing.T) {
	var buf bytes.Buffer
	if err := DiffText(&buf, sampleDiff(t)); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	for _, want := range []string{
		"gpucost diff · 1d window ending 2026-11-12 10:00 UTC → 1d window ending 2026-11-19 10:00 UTC",
		"Recoverable waste  $672.00 → $201.10 (-$470.90) · 168.0 → 61.0 GPU-hours (-107.0)",
		"Requested GPUs     240.0 → 240.0 GPU-hours (0.0) · cost $960.00 → $960.00 ($0.00)",
		"GPU activity       31.0% → 38.5% (+7.5 points)",
		"Energy             124.1 → 110.0 kWh (-14.1)",
		"New (1)\n  LOW    GPU008 Model served nobody for hours at a time · support/Deployment/helpdesk · 13.0 GPU-hours · $9.10",
		"Resolved (1)\n  HIGH   GPU001 GPUs held but never used · research/notebook-0 · 24.0 GPU-hours · $96.00",
		"Changed (1)\n  MEDIUM GPU004 GPUs no pod requested · node/gpu-b · 144.0 → 48.0 GPU-hours (-96.0) · -$384.00 · was high",
		"1 finding unchanged.",
		"48.0 → 36.0",
		"$192.00 → $144.00",
		"$15.61 → $11.50",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("diff lacks %q\n%s", want, got)
		}
	}
	if strings.Contains(got, "Notes") {
		t.Errorf("two comparable reports have notes\n%s", got)
	}
}

func TestDiffTextWithoutPricesOrChanges(t *testing.T) {
	before, after := sampleReport(), sampleReport()
	after.Window.End = after.Window.End.Add(48 * time.Hour)
	before.Summary.PricedShare, after.Summary.PricedShare, before.Summary.OfferedCost, after.Summary.OfferedCost = 0, 0, 0, 0
	d, err := diff.Compare(before, after, diff.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := DiffText(&buf, d); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	for _, want := range []string{
		"Recoverable waste  168.0 → 168.0 GPU-hours (0.0)\n",
		"The same 3 findings in both reports, none changed.",
		"unpriced",
		"3.90 GPU-h → 3.90 GPU-h",
		"Notes\n  - the windows differ in length (1d and 3d)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("diff lacks %q\n%s", want, got)
		}
	}
	if strings.Contains(got, "$") {
		t.Errorf("an unpriced diff shows money\n%s", got)
	}
}

func TestDiffMarkdownAndJSON(t *testing.T) {
	d := sampleDiff(t)
	var md bytes.Buffer
	if err := DiffMarkdown(&md, d); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"## gpucost diff",
		"| Recoverable waste | $672.00 → $201.10 (-$470.90) · 168.0 → 61.0 GPU-hours (-107.0) |",
		"| Findings | 1 new · 1 resolved · 1 changed · 1 unchanged |",
		"### New\n\n| Severity | Rule | Finding | Target | Waste |",
		"| low | GPU008 | Model served nobody for hours at a time | `support/Deployment/helpdesk` | $9.10 (13.0 GPU-h) |",
		"### Resolved",
		"| medium | GPU004 | GPUs no pod requested | `node/gpu-b` | 144.0 → 48.0 GPU-hours (-96.0) · -$384.00 · was high |",
		"| `meta-llama/Llama-3.1-8B-Instruct` | ml/Deployment/llama | 48.0 → 36.0 | $192.00 → $144.00 | $15.61 → $11.50 |",
	} {
		if !strings.Contains(md.String(), want) {
			t.Errorf("markdown lacks %q\n%s", want, md.String())
		}
	}

	var js bytes.Buffer
	if err := DiffJSON(&js, d); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Schema        string
		New, Resolved []struct{ Rule string }
		Changed       []struct {
			Rule          string
			WasteGPUHours struct{ Delta float64 } `json:"waste_gpu_hours"`
		}
		Unchanged int
	}
	if err := json.Unmarshal(js.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Schema != DiffSchema || len(got.New) != 1 || got.New[0].Rule != "GPU008" || len(got.Resolved) != 1 ||
		len(got.Changed) != 1 || got.Changed[0].WasteGPUHours.Delta != -96 || got.Unchanged != 1 {
		t.Errorf("json = %+v\n%s", got, js.String())
	}
}

func TestSigned(t *testing.T) {
	usd := func(v float64) string { return money(v, "USD") }
	for want, got := range map[string]string{
		"+12.0": signed(12, hours), "-3.5": signed(-3.5, hours), "0.0": signed(0, hours), "0.0 ": signed(0.04, hours) + " ",
		"+$1.50": signed(1.5, usd), "-$1.50": signed(-1.5, usd), "$0.00": signed(0.001, usd),
	} {
		if got != want {
			t.Errorf("signed = %q, want %q", got, want)
		}
	}
}

// A GPU012 finding that grew, appeared or went reads in GPU-hours in use, in text and Markdown.
func TestDiffShowsGPUHoursInUse(t *testing.T) {
	busy := func(target string, hours float64) analyze.Finding {
		return analyze.Finding{Rule: "GPU012", Title: "GPUs busy that no pod requested", Target: target, Severity: analyze.Medium, BusyGPUHours: hours}
	}
	before, after := sampleReport(), sampleReport()
	before.Findings = []analyze.Finding{busy("node/a", 10), busy("node/gone", 7)}
	after.Findings = []analyze.Finding{busy("node/a", 22), busy("node/new", 5)}
	d, err := diff.Compare(before, after, diff.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var text, md bytes.Buffer
	if err := DiffText(&text, d); err != nil {
		t.Fatal(err)
	}
	if err := DiffMarkdown(&md, d); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"GPU012 GPUs busy that no pod requested · node/a · 10.0 → 22.0 GPU-hours in use (+12.0)",
		"GPU012 GPUs busy that no pod requested · node/new · 5.0 GPU-hours in use",
		"GPU012 GPUs busy that no pod requested · node/gone · 7.0 GPU-hours in use",
	} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("text lacks %q:\n%s", want, text.String())
		}
	}
	if !strings.Contains(md.String(), "10.0 → 22.0 GPU-hours in use (+12.0)") {
		t.Errorf("markdown:\n%s", md.String())
	}
}

func TestDiffListsAcceptedApart(t *testing.T) {
	before, after := sampleReport(), sampleReport()
	after.Accepted = []analyze.AcceptedFinding{{Finding: after.Findings[0], Reason: "launch headroom", Until: "2027-01-31"}}
	after.Findings = after.Findings[1:]
	d, err := diff.Compare(before, after, diff.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var text, md bytes.Buffer
	if err := DiffText(&text, d); err != nil {
		t.Fatal(err)
	}
	want := "\nAccepted since, not resolved (1)\n  HIGH   GPU004 GPUs no pod requested · node/gpu-b · 144.0 GPU-hours · $576.00 · accepted until 2027-01-31: launch headroom\n"
	if !strings.Contains(text.String(), want) || strings.Contains(text.String(), "Resolved") {
		t.Errorf("text:\n%s", text.String())
	}
	if err := DiffMarkdown(&md, d); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(md.String(), "### Accepted since, not resolved") || !strings.Contains(md.String(), "| until 2027-01-31: launch headroom |") {
		t.Errorf("markdown:\n%s", md.String())
	}
}

// With prices in one report only, the comparison is in GPU-hours and has no currency of its own. The Markdown gave a
// resolved finding its cost all the same, the euros of the earlier report as the dollars of the later.
func TestDiffWithoutPricesOnBothSidesShowsNoCost(t *testing.T) {
	before, after := sampleReport(), sampleReport()
	before.Currency = "EUR"
	after.Summary.PricedShare, after.Summary.OfferedCost = 0, 0
	after.Findings = nil
	after.Accepted = []analyze.AcceptedFinding{{Finding: before.Findings[1]}}
	d, err := diff.Compare(before, after, diff.Options{})
	if err != nil {
		t.Fatal(err)
	}
	for name, write := range map[string]func(*bytes.Buffer) error{
		"table": func(b *bytes.Buffer) error { return DiffText(b, d) }, "markdown": func(b *bytes.Buffer) error { return DiffMarkdown(b, d) },
	} {
		var buf bytes.Buffer
		if err := write(&buf); err != nil {
			t.Fatal(err)
		}
		if out := buf.String(); strings.ContainsAny(out, "$€") || strings.Contains(out, "EUR") || !strings.Contains(out, "144.0 GPU-h") {
			t.Errorf("%s: a cost, or no GPU-hours:\n%s", name, out)
		}
	}
}

// A node without a price in a fleet that has prices: the reports call its model and its waste unpriced, and the
// comparison called them free, "$0.00 → $0.00".
func TestDiffAndTrendOfWhatHasNoPrice(t *testing.T) {
	before, after := sampleReport(), sampleReport()
	after.Window.Start, after.Window.End = after.Window.Start.Add(7*24*time.Hour), after.Window.End.Add(7*24*time.Hour)
	for i, r := range []*analyze.Report{before, after} {
		r.Findings = r.Findings[:1]
		r.Findings[0].WasteGPUHours, r.Findings[0].WasteCost, r.Findings[0].Priced = 48+float64(i)*20, 0, false
		m := r.Models[0]
		m.Cost, m.Priced, m.CostPerMillionTokens = 0, false, 0
		gone := m
		gone.Model = []string{"left", "came"}[i]
		r.Models = []analyze.ModelCost{m, gone}
	}
	d, err := diff.Compare(before, after, diff.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var text, md bytes.Buffer
	DiffText(&text, d)
	DiffMarkdown(&md, d)
	for name, out := range map[string]string{"table": text.String(), "markdown": md.String()} {
		_, body, _ := strings.Cut(out, "Changed")
		if strings.Contains(body, "$") || strings.Count(body, "unpriced") != 3 || !strings.Contains(body, "48.0 → 68.0 GPU-hours (+20.0)") {
			t.Errorf("%s: want no money and three unpriced models:\n%s", name, body)
		}
	}
	tr, err := trend.Build([]*analyze.Report{before, after})
	if err != nil {
		t.Fatal(err)
	}
	var tt bytes.Buffer
	TrendText(&tt, tr)
	if _, standing, _ := strings.Cut(tt.String(), "Standing findings"); strings.Contains(standing, "$") || !strings.Contains(standing, "68.0 GPU-hours now · 116.0 in all\n") {
		t.Errorf("trend:\n%s", standing)
	}
}
