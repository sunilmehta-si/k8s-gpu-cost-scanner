package diff

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
)

// week returns a report of the 24 hours ending on the given day of November 2026.
func week(day int, findings ...analyze.Finding) *analyze.Report {
	end := time.Date(2026, 11, day, 0, 0, 0, 0, time.UTC)
	r := &analyze.Report{
		Tool: "gpucost 0.2.0", Source: "http://prometheus:9090", Currency: "USD", Thresholds: analyze.Defaults(),
		Window:   snapshot.Window{Start: end.Add(-24 * time.Hour), End: end, Step: snapshot.Duration(5 * time.Minute)},
		Summary:  analyze.Summary{PricedShare: 1, Findings: map[analyze.Severity]int{}},
		Findings: findings,
	}
	for _, f := range findings {
		r.Summary.WasteGPUHours += f.WasteGPUHours
		r.Summary.WasteCost += f.WasteCost
		r.Summary.Findings[f.Severity]++
	}
	return r
}

func finding(rule, target string, sev analyze.Severity, hours float64) analyze.Finding {
	return analyze.Finding{Rule: rule, Title: rule + " title", Target: target, Severity: sev, WasteGPUHours: hours, WasteCost: hours * 4, Priced: true}
}

func TestCompareSortsFindingsIntoNewResolvedAndChanged(t *testing.T) {
	before := week(1,
		finding("GPU001", "research/notebook-0", analyze.High, 24),
		finding("GPU004", "node/gpu-b", analyze.High, 96),
		finding("GPU005", "ml/Deployment/llama", analyze.Medium, 20),
		finding("GPU002", "ml/Deployment/legacy", analyze.Medium, 24),
	)
	after := week(8,
		finding("GPU004", "node/gpu-b", analyze.Medium, 40),             // smaller, and a lower severity
		finding("GPU005", "ml/Deployment/llama", analyze.Medium, 20.04), // the same
		finding("GPU002", "ml/Deployment/legacy", analyze.Medium, 24),
		finding("GPU001", "research/notebook-7", analyze.High, 24), // the same rule on another pod is another finding
		finding("GPU008", "support/Deployment/helpdesk", analyze.Low, 13),
	)
	r, err := Compare(before, after, Options{})
	if err != nil {
		t.Fatal(err)
	}
	names := func(fs []analyze.Finding) string {
		var out []string
		for _, f := range fs {
			out = append(out, f.Rule+" "+f.Target)
		}
		return strings.Join(out, ", ")
	}
	if got := names(r.New); got != "GPU001 research/notebook-7, GPU008 support/Deployment/helpdesk" {
		t.Errorf("new = %s", got)
	}
	if got := names(r.Resolved); got != "GPU001 research/notebook-0" {
		t.Errorf("resolved = %s", got)
	}
	if len(r.Changed) != 1 || r.Changed[0].Rule != "GPU004" || r.Changed[0].WasteGPUHours.Delta != -56 ||
		r.Changed[0].Was != analyze.High || r.Changed[0].Severity != analyze.Medium || r.Changed[0].WasteCost.Delta != -224 {
		t.Errorf("changed = %+v", r.Changed)
	}
	if r.Unchanged != 2 {
		t.Errorf("unchanged = %d", r.Unchanged)
	}
	if r.WasteGPUHours.Before != 164 || math.Abs(r.WasteGPUHours.After-121.04) > 1e-9 || math.Abs(r.WasteGPUHours.Delta+42.96) > 1e-9 || !r.Priced {
		t.Errorf("waste = %+v, priced %v", r.WasteGPUHours, r.Priced)
	}
	if len(r.Notes) != 0 {
		t.Errorf("notes = %q", r.Notes)
	}
}

func TestCompareOrdersChangesByHowMuchMoved(t *testing.T) {
	before := week(1, finding("GPU001", "a", analyze.Low, 10), finding("GPU001", "b", analyze.Low, 10), finding("GPU006", "c", analyze.Info, 0))
	after := week(8, finding("GPU001", "a", analyze.Low, 11), finding("GPU001", "b", analyze.Low, 2), finding("GPU006", "c", analyze.Info, 0))
	before.Findings[2].IdleGPUHours, after.Findings[2].IdleGPUHours = 5, 9
	r, err := Compare(before, after, Options{})
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, c := range r.Changed {
		order = append(order, c.Target)
	}
	if got := strings.Join(order, " "); got != "b c a" {
		t.Errorf("order = %s", got)
	}
	// A larger threshold leaves the one-hour change out.
	r, _ = Compare(before, after, Options{MinDelta: 2})
	if len(r.Changed) != 2 || r.Unchanged != 1 {
		t.Errorf("with MinDelta 2: %d changed, %d unchanged", len(r.Changed), r.Unchanged)
	}
}

func TestCompareSaysWhatMakesReportsHardToCompare(t *testing.T) {
	before, after := week(1), week(8)
	after.Window.Start = after.Window.End.Add(-7 * 24 * time.Hour)
	after.Tool = "gpucost 0.3.0"
	after.Summary.PricedShare = 0
	r, err := Compare(before, after, Options{})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(r.Notes, "\n")
	for _, want := range []string{"differ in length (24h0m0s and 168h0m0s)", "gpucost 0.2.0 and gpucost 0.3.0", "only one of the reports has prices"} {
		if !strings.Contains(joined, want) {
			t.Errorf("notes lack %q:\n%s", want, joined)
		}
	}
	if r.Priced {
		t.Error("priced, though one report has no prices")
	}

	// The same tool with other thresholds, and the reports the wrong way round.
	before, after = week(8), week(1)
	after.Thresholds.MinHours = 4
	r, _ = Compare(before, after, Options{})
	joined = strings.Join(r.Notes, "\n")
	if !strings.Contains(joined, "different thresholds") || !strings.Contains(joined, "give the earlier report first") {
		t.Errorf("notes = %s", joined)
	}

	// Two currencies cannot be compared at all.
	before, after = week(1), week(8)
	after.Currency = "EUR"
	if _, err := Compare(before, after, Options{}); err == nil || !strings.Contains(err.Error(), "USD and EUR") {
		t.Errorf("err = %v", err)
	}
}

func TestCompareModels(t *testing.T) {
	before, after := week(1), week(8)
	before.Models = []analyze.ModelCost{
		{Namespace: "ml", Workload: "Deployment/llama", Model: "llama", GPUHours: 288, Cost: 1152, Priced: true, CostPerMillionTokens: 32, GPUHoursPerMillionTokens: 8},
		{Namespace: "ml", Workload: "Deployment/legacy", Model: "mistral", GPUHours: 24, Cost: 17, Priced: true},
		{Namespace: "search", Workload: "Deployment/embed", Model: "(unnamed)", GPUHours: 24, Cost: 17, Priced: true, CostPerMillionInputTokens: 1.08, GPUHoursPerMillionInputTokens: 1.5},
		{Namespace: "ml", Workload: "Deployment/unpriced", Model: "qwen", GPUHours: 24, GPUHoursPerMillionTokens: 3},
	}
	after.Models = []analyze.ModelCost{
		{Namespace: "ml", Workload: "Deployment/llama", Model: "llama", GPUHours: 192, Cost: 768, Priced: true, CostPerMillionTokens: 21, GPUHoursPerMillionTokens: 5.25},
		{Namespace: "search", Workload: "Deployment/embed", Model: "(unnamed)", GPUHours: 24, Cost: 17, Priced: true, CostPerMillionInputTokens: 0.9, GPUHoursPerMillionInputTokens: 1.25},
		{Namespace: "ml", Workload: "Deployment/unpriced", Model: "qwen", GPUHours: 24, GPUHoursPerMillionTokens: 2},
		{Namespace: "ml", Workload: "Deployment/phi", Model: "phi-4", GPUHours: 24, Cost: 17, Priced: true, CostPerMillionTokens: 7.8},
	}
	r, err := Compare(before, after, Options{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]ModelChange{}
	for _, m := range r.Models {
		got[m.Model] = m
	}
	if m := got["llama"]; m.Status != "" || m.GPUHours.Delta != -96 || m.PerMillion.Delta != -11 || m.Unit != "cost per 1M output tokens" {
		t.Errorf("llama = %+v", m)
	}
	if m := got["(unnamed)"]; m.Unit != "cost per 1M input tokens" || m.PerMillion.Before != 1.08 || m.PerMillion.After != 0.9 {
		t.Errorf("embedder = %+v", m)
	}
	if m := got["qwen"]; m.Unit != "GPU-hours per 1M output tokens" || m.PerMillion.Delta != -1 {
		t.Errorf("unpriced = %+v", m)
	}
	if m := got["phi-4"]; m.Status != "new" || m.GPUHours.Before != 0 || m.GPUHours.After != 24 || m.Unit != "" {
		t.Errorf("new model = %+v", m)
	}
	if m := got["mistral"]; m.Status != "gone" || m.GPUHours.Delta != -24 || m.Cost.After != 0 {
		t.Errorf("gone model = %+v", m)
	}
	if len(r.Models) != 5 || r.Models[4].Model != "mistral" {
		t.Errorf("models = %+v", r.Models)
	}
}

// A Deployment rolled from vLLM to SGLang inside a window serves one model name from two engines, and the report
// has a row for each. They are two models to compare: the SGLang one is new, and neither takes the other's figures.
func TestCompareModelsOfOneNameOnTwoEngines(t *testing.T) {
	vllm := func(hours float64) analyze.ModelCost {
		return analyze.ModelCost{Namespace: "ml", Workload: "Deployment/llm", Model: "llama", Engine: "vllm", GPUHours: hours, Cost: hours * 4, Priced: true}
	}
	sglang := func(hours float64) analyze.ModelCost {
		return analyze.ModelCost{Namespace: "ml", Workload: "Deployment/llm", Model: "llama", Engine: "sglang", GPUHours: hours, Cost: hours * 4, Priced: true}
	}
	rows := func(before, after []analyze.ModelCost) map[string]ModelChange {
		b, a := week(1), week(8)
		b.Models, a.Models = before, after
		r, err := Compare(b, a, Options{})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]ModelChange{}
		for _, m := range r.Models {
			if _, twice := out[m.Engine]; twice {
				t.Errorf("two rows for %s: %+v", m.Engine, r.Models)
			}
			out[m.Engine] = m
		}
		return out
	}
	// The week of the move: vLLM's hours fall, SGLang's are new.
	got := rows([]analyze.ModelCost{vllm(168)}, []analyze.ModelCost{vllm(100), sglang(68)})
	if m := got["vllm"]; m.Status != "" || m.GPUHours != change(168, 100) {
		t.Errorf("vLLM = %+v", m)
	}
	if m := got["sglang"]; m.Status != "new" || m.GPUHours != change(0, 68) {
		t.Errorf("SGLang = %+v", m)
	}
	// The week after: vLLM is gone, with the hours it had.
	got = rows([]analyze.ModelCost{vllm(100), sglang(68)}, []analyze.ModelCost{sglang(168)})
	if m := got["vllm"]; m.Status != "gone" || m.GPUHours != change(100, 0) {
		t.Errorf("vLLM = %+v", m)
	}
	if m := got["sglang"]; m.Status != "" || m.GPUHours != change(68, 168) {
		t.Errorf("SGLang = %+v", m)
	}
}

// GPU012 reports GPU-hours in use, not waste: a move in them is a change, and orders with the rest.
func TestCompareFollowsGPUHoursInUse(t *testing.T) {
	busy := func(hours float64) analyze.Finding {
		return analyze.Finding{Rule: "GPU012", Title: "GPUs busy that no pod requested", Target: "node/a", Severity: analyze.Medium, BusyGPUHours: hours}
	}
	d, err := Compare(
		week(1, busy(10), finding("GPU001", "ml/a", analyze.Low, 3)),
		week(8, busy(22), finding("GPU001", "ml/a", analyze.Low, 5)),
		Options{MinDelta: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Changed) != 2 || d.Changed[0].Rule != "GPU012" || d.Changed[0].BusyGPUHours != (Change{Before: 10, After: 22, Delta: 12}) {
		t.Fatalf("changed = %+v", d.Changed)
	}
	same, _ := Compare(week(1, busy(10)), week(8, busy(10.4)), Options{MinDelta: 1})
	if len(same.Changed) != 0 || same.Unchanged != 1 {
		t.Errorf("a move under the minimum is a change: %+v", same)
	}
}

// A finding the later report accepts is still there: it is listed as accepted, not as resolved.
func TestCompareKeepsAcceptedApartFromResolved(t *testing.T) {
	stranded := finding("GPU004", "node/a", analyze.High, 40)
	idle := finding("GPU001", "ml/a", analyze.Medium, 12)
	after := week(8)
	after.Accepted = []analyze.AcceptedFinding{{Finding: stranded, Reason: "launch headroom", Until: "2027-01-31"}}
	d, err := Compare(week(1, stranded, idle), after, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Accepted) != 1 || d.Accepted[0].Target != "node/a" || d.Accepted[0].Reason != "launch headroom" {
		t.Errorf("accepted = %+v", d.Accepted)
	}
	if len(d.Resolved) != 1 || d.Resolved[0].Target != "ml/a" {
		t.Errorf("resolved = %+v", d.Resolved)
	}
	// Once the acceptance runs out the finding is among the later report's again, and is unchanged.
	back, _ := Compare(after, week(15, stranded), Options{})
	if len(back.New) != 1 || len(back.Accepted) != 0 {
		t.Errorf("after the acceptance ran out: %+v", back)
	}
}

// Two idle pods of one Deployment are two findings naming one workload; a week on one of them is gone. That is
// one finding that shrank, not one unchanged and one forgotten.
func TestCompareAddsUpTheFindingsOfOneTarget(t *testing.T) {
	pod := func(name string, hours float64) analyze.Finding {
		f := finding("GPU001", "ml/Deployment/batch", analyze.Medium, hours)
		f.Pods = []string{name}
		return f
	}
	r, err := Compare(week(1, pod("batch-0", 6), pod("batch-1", 6)), week(8, pod("batch-1", 6)), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.New) != 0 || len(r.Resolved) != 0 || r.Unchanged != 0 || len(r.Changed) != 1 {
		t.Fatalf("new %d, resolved %d, unchanged %d, changed %+v", len(r.New), len(r.Resolved), r.Unchanged, r.Changed)
	}
	if c := r.Changed[0]; c.WasteGPUHours.Before != 12 || c.WasteGPUHours.After != 6 {
		t.Errorf("change = %+v", c.WasteGPUHours)
	}
}

// Two idle pods of one Deployment, both accepted a week on by one line of the acceptances file: the later report
// lists them as two accepted findings of one target. They are one accepted finding of 12 GPU-hours, as they were
// one finding of 12 before, not the 6 of whichever pod came last.
func TestCompareAddsUpTheAcceptedFindingsOfOneTarget(t *testing.T) {
	pod := func(name string, hours float64) analyze.Finding {
		f := finding("GPU001", "ml/Deployment/batch", analyze.Medium, hours)
		f.Pods = []string{name}
		return f
	}
	after := week(8)
	after.Accepted = []analyze.AcceptedFinding{
		{Finding: pod("batch-0", 6), Reason: "kept warm", Until: "2027-01-31"},
		{Finding: pod("batch-1", 6), Reason: "kept warm", Until: "2027-01-31"},
	}
	d, err := Compare(week(1, pod("batch-0", 6), pod("batch-1", 6)), after, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Accepted) != 1 || len(d.Resolved) != 0 {
		t.Fatalf("accepted %+v, resolved %+v", d.Accepted, d.Resolved)
	}
	a := d.Accepted[0]
	if a.WasteGPUHours != 12 || a.WasteCost != 48 || strings.Join(a.Pods, ",") != "batch-0,batch-1" || a.Reason != "kept warm" || a.Until != "2027-01-31" {
		t.Errorf("accepted = %+v", a)
	}
}
