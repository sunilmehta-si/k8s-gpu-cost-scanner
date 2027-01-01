// Package diff compares two gpucost reports of the same fleet: what waste is new, what was fixed, and how each
// model's cost moved.
package diff

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
)

// Change is a number in the earlier report and in the later one.
type Change struct {
	Before float64 `json:"before"`
	After  float64 `json:"after"`
	Delta  float64 `json:"delta"`
}

func change(before, after float64) Change {
	return Change{Before: before, After: after, Delta: after - before}
}

// Side says which report one side of the comparison is.
type Side struct {
	Tool   string          `json:"tool"`
	Source string          `json:"source"`
	Window snapshot.Window `json:"window"`
}

// FindingChange is a finding both reports have, whose GPU-hours moved.
type FindingChange struct {
	Rule     string           `json:"rule"`
	Title    string           `json:"title"`
	Target   string           `json:"target"`
	Severity analyze.Severity `json:"severity"`
	// Was is the finding's severity in the earlier report, when it differs.
	Was           analyze.Severity `json:"was,omitempty"`
	WasteGPUHours Change           `json:"waste_gpu_hours"`
	WasteCost     Change           `json:"waste_cost"`
	// Priced is false when either report had no price for part of the waste: WasteCost then says less than it seems.
	Priced       bool   `json:"priced"`
	IdleGPUHours Change `json:"idle_gpu_hours"`
	// BusyGPUHours is, for GPU012, the GPU-hours of work on GPUs no pod requested.
	BusyGPUHours Change `json:"busy_gpu_hours"`
}

// moved is how far the finding's GPU-hours went, whichever kind it reports.
func (c FindingChange) moved() float64 {
	return math.Abs(c.WasteGPUHours.Delta) + math.Abs(c.IdleGPUHours.Delta) + math.Abs(c.BusyGPUHours.Delta)
}

// ModelChange is one model's cost in both reports. Status is "new" for a model only the later report has, "gone"
// for one only the earlier has, and "" otherwise.
type ModelChange struct {
	Namespace string `json:"namespace"`
	Workload  string `json:"workload"`
	Model     string `json:"model"`
	// Engine is the model server, as in the reports: one workload can serve one model name from two.
	Engine   string `json:"engine,omitempty"`
	Status   string `json:"status,omitempty"`
	GPUHours Change `json:"gpu_hours"`
	Cost     Change `json:"cost"`
	// Priced is false when a report that has the model had no price for part of its GPU-hours.
	Priced bool `json:"priced"`
	// PerMillion is the cost per million tokens, in currency when both reports priced the model and otherwise in
	// GPU-hours; Unit says which, and whether the tokens are output or input. Unit is "" when either report has
	// no such figure for the model.
	PerMillion Change `json:"per_million_tokens"`
	Unit       string `json:"unit,omitempty"`
}

// Result is what changed from one report to a later one.
type Result struct {
	Before   Side   `json:"before"`
	After    Side   `json:"after"`
	Currency string `json:"currency"`
	// Priced is true when both reports have prices, so costs can be compared.
	Priced bool `json:"priced"`
	// CostPriced is false when either report had no price for a requested GPU-hour: its Cost of 0 is then no cost,
	// though the GPUs no pod requested may have one.
	CostPriced bool `json:"cost_priced"`
	// Notes say what makes the two reports hard to compare.
	Notes []string `json:"notes,omitempty"`

	RequestedGPUHours Change `json:"requested_gpu_hours"`
	Cost              Change `json:"cost"`
	Activity          Change `json:"activity"`
	// ActivityMeasured is false when either report measured no GPU activity: its 0 is then no activity to compare.
	ActivityMeasured bool   `json:"activity_measured"`
	EnergyKWh        Change `json:"energy_kwh"`
	WasteGPUHours    Change `json:"waste_gpu_hours"`
	WasteCost        Change `json:"waste_cost"`

	// New are findings only the later report has; Resolved, only the earlier; Changed, both, with GPU-hours that
	// moved by MinDelta or more or a severity that changed. Unchanged counts the rest.
	New      []analyze.Finding `json:"new"`
	Resolved []analyze.Finding `json:"resolved"`
	// Accepted are findings of the earlier report that the later one lists as accepted: still there, no longer
	// counted, and so not resolved.
	Accepted  []analyze.AcceptedFinding `json:"accepted,omitempty"`
	Changed   []FindingChange           `json:"changed"`
	Unchanged int                       `json:"unchanged"`
	Models    []ModelChange             `json:"models"`
}

// Options tune the comparison.
type Options struct {
	// MinDelta is the change in a finding's GPU-hours below which it counts as unchanged. Zero means 0.1.
	MinDelta float64
}

// Compare says what changed from before to after. A finding is the same finding when its rule and target are.
func Compare(before, after *analyze.Report, o Options) (*Result, error) {
	if o.MinDelta <= 0 {
		o.MinDelta = 0.1
	}
	bp, ap := before.Summary.HasPrices(), after.Summary.HasPrices()
	if bp && ap && !strings.EqualFold(before.Currency, after.Currency) {
		return nil, fmt.Errorf("the reports are priced in %s and %s", before.Currency, after.Currency)
	}
	bm, am := before.Summary.MeasuredGPUHours > 0, after.Summary.MeasuredGPUHours > 0
	r := &Result{
		Before:   Side{before.Tool, before.Source, before.Window},
		After:    Side{after.Tool, after.Source, after.Window},
		Currency: after.Currency, Priced: bp && ap, CostPriced: before.Summary.PricedShare > 0 && after.Summary.PricedShare > 0,
		RequestedGPUHours: change(before.Summary.RequestedGPUHours, after.Summary.RequestedGPUHours),
		Cost:              change(before.Summary.Cost, after.Summary.Cost),
		Activity:          change(before.Summary.Activity, after.Summary.Activity),
		ActivityMeasured:  bm && am,
		EnergyKWh:         change(before.Summary.EnergyKWh, after.Summary.EnergyKWh),
		WasteGPUHours:     change(before.Summary.WasteGPUHours, after.Summary.WasteGPUHours),
		WasteCost:         change(before.Summary.WasteCost, after.Summary.WasteCost),
		New:               []analyze.Finding{}, Resolved: []analyze.Finding{}, Changed: []FindingChange{}, Models: []ModelChange{},
	}
	if before.Window.Length() != after.Window.Length() {
		r.Notes = append(r.Notes, fmt.Sprintf("the windows differ in length (%s and %s): GPU-hours and costs are compared as they are, not per day",
			before.Window.LengthText(), after.Window.LengthText()))
	}
	if after.Window.End.Before(before.Window.End) {
		r.Notes = append(r.Notes, "the second report's window ends before the first's: give the earlier report first")
	}
	if bp != ap {
		r.Notes = append(r.Notes, "only one of the reports has prices: costs are not compared")
	}
	if bm != am {
		r.Notes = append(r.Notes, "only one of the reports has GPU activity: it is not compared, and a finding that needs it may be new or resolved because of that alone")
	}
	switch {
	case before.Tool != after.Tool:
		r.Notes = append(r.Notes, fmt.Sprintf("the reports were made by %s and %s: a finding of a rule only one of them has is new or resolved because of that alone", before.Tool, after.Tool))
	case before.Thresholds != after.Thresholds:
		r.Notes = append(r.Notes, "the reports were made with different thresholds: a finding may be new or resolved because of that alone")
	}
	if off := analyze.SkippedInSome(before, after); off != "" {
		r.Notes = append(r.Notes, off+" turned off for only one of the reports: a finding may be new or resolved because of that alone")
	}

	key := func(f analyze.Finding) string { return f.Rule + "\x00" + f.Target }
	// A rule that judges pods one by one names a workload once for each of its pods: compared by rule and target,
	// they are one finding.
	beforeFindings, afterFindings := analyze.ByTarget(before.Findings), analyze.ByTarget(after.Findings)
	old := map[string]analyze.Finding{}
	for _, f := range beforeFindings {
		old[key(f)] = f
	}
	seen := map[string]bool{}
	for _, f := range afterFindings {
		b, ok := old[key(f)]
		if !ok {
			r.New = append(r.New, f)
			continue
		}
		seen[key(f)] = true
		c := FindingChange{
			Rule: f.Rule, Title: f.Title, Target: f.Target, Severity: f.Severity,
			WasteGPUHours: change(b.WasteGPUHours, f.WasteGPUHours), WasteCost: change(b.WasteCost, f.WasteCost),
			Priced:       b.Priced && f.Priced,
			IdleGPUHours: change(b.IdleGPUHours, f.IdleGPUHours), BusyGPUHours: change(b.BusyGPUHours, f.BusyGPUHours),
		}
		if b.Severity != f.Severity {
			c.Was = b.Severity
		}
		if c.Was == "" && math.Abs(c.WasteGPUHours.Delta) < o.MinDelta && math.Abs(c.IdleGPUHours.Delta) < o.MinDelta &&
			math.Abs(c.BusyGPUHours.Delta) < o.MinDelta {
			r.Unchanged++
			continue
		}
		r.Changed = append(r.Changed, c)
	}
	// An acceptance covers a rule and a target, so a workload's per-pod findings are accepted together: they are
	// one accepted finding, their sum, as they were one finding before.
	accepted := map[string]analyze.AcceptedFinding{}
	parts := make([]analyze.Finding, 0, len(after.Accepted))
	for _, af := range after.Accepted {
		parts = append(parts, af.Finding)
		if _, ok := accepted[key(af.Finding)]; !ok {
			accepted[key(af.Finding)] = af
		}
	}
	for _, f := range analyze.ByTarget(parts) {
		af := accepted[key(f)]
		af.Finding = f
		accepted[key(f)] = af
	}
	for _, f := range beforeFindings {
		if seen[key(f)] {
			continue
		}
		if af, ok := accepted[key(f)]; ok {
			r.Accepted = append(r.Accepted, af)
			continue
		}
		r.Resolved = append(r.Resolved, f)
	}
	// The biggest movement first, whichever way it went.
	sort.SliceStable(r.Changed, func(i, j int) bool { return r.Changed[i].moved() > r.Changed[j].moved() })
	r.Models = models(before, after, r.Priced)
	return r, nil
}

// models pairs the two reports' models by namespace, workload, model name and engine: what a report has one row
// for.
func models(before, after *analyze.Report, priced bool) []ModelChange {
	key := func(m analyze.ModelCost) string {
		return m.Namespace + "\x00" + m.Workload + "\x00" + m.Model + "\x00" + m.Engine
	}
	old := map[string]analyze.ModelCost{}
	for _, m := range before.Models {
		old[key(m)] = m
	}
	out := []ModelChange{}
	seen := map[string]bool{}
	for _, m := range after.Models {
		c := ModelChange{Namespace: m.Namespace, Workload: m.Workload, Model: m.Model, Engine: m.Engine}
		b, ok := old[key(m)]
		if !ok {
			c.Status = "new"
		}
		seen[key(m)] = true
		c.GPUHours, c.Cost, c.Priced = change(b.GPUHours, m.GPUHours), change(b.Cost, m.Cost), m.Priced && (!ok || b.Priced)
		if ok {
			c.PerMillion, c.Unit = perMillion(b, m, priced)
		}
		out = append(out, c)
	}
	for _, m := range before.Models {
		if !seen[key(m)] {
			out = append(out, ModelChange{
				Namespace: m.Namespace, Workload: m.Workload, Model: m.Model, Engine: m.Engine, Status: "gone",
				GPUHours: change(m.GPUHours, 0), Cost: change(m.Cost, 0), Priced: m.Priced,
			})
		}
	}
	return out
}

// perMillion picks the per-million-token figure both reports have for a model: per output token before per input
// token, and in currency before GPU-hours.
func perMillion(b, a analyze.ModelCost, priced bool) (Change, string) {
	priced = priced && b.Priced && a.Priced
	switch {
	case priced && b.CostPerMillionTokens > 0 && a.CostPerMillionTokens > 0:
		return change(b.CostPerMillionTokens, a.CostPerMillionTokens), "cost per 1M output tokens"
	case b.GPUHoursPerMillionTokens > 0 && a.GPUHoursPerMillionTokens > 0:
		return change(b.GPUHoursPerMillionTokens, a.GPUHoursPerMillionTokens), "GPU-hours per 1M output tokens"
	case priced && b.CostPerMillionInputTokens > 0 && a.CostPerMillionInputTokens > 0:
		return change(b.CostPerMillionInputTokens, a.CostPerMillionInputTokens), "cost per 1M input tokens"
	case b.GPUHoursPerMillionInputTokens > 0 && a.GPUHoursPerMillionInputTokens > 0:
		return change(b.GPUHoursPerMillionInputTokens, a.GPUHoursPerMillionInputTokens), "GPU-hours per 1M input tokens"
	}
	return Change{}, ""
}
