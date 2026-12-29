package trend

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
)

// rep is a report of a window of the given hours ending on the given day of December 2026.
func rep(day int, hours float64, findings ...analyze.Finding) *analyze.Report {
	end := time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC)
	r := &analyze.Report{
		Tool: "gpucost v0.4.0", Source: "http://prometheus:9090", Currency: "USD",
		Window:     snapshot.Window{Start: end.Add(-time.Duration(hours * float64(time.Hour))), End: end, Step: snapshot.Duration(5 * time.Minute)},
		Thresholds: analyze.Defaults(), Findings: findings,
	}
	r.Summary.Nodes, r.Summary.Pods = 2, 4
	r.Summary.OfferedGPUHours, r.Summary.RequestedGPUHours = 16*hours, 12*hours
	r.Summary.Cost, r.Summary.PricedShare = 12*hours*2, 1
	for _, f := range findings {
		r.Summary.WasteGPUHours += f.WasteGPUHours
		r.Summary.WasteCost += f.WasteCost
	}
	return r
}

func finding(rule, target string, gpuHours float64) analyze.Finding {
	return analyze.Finding{Rule: rule, Title: "title of " + rule, Target: target, Severity: analyze.High, WasteGPUHours: gpuHours, WasteCost: gpuHours * 2, Priced: true}
}

func TestBuild(t *testing.T) {
	// Three daily reports, given out of order. The notebook stands all along; the stranded node is fixed after
	// the first day; a crash loop appears on the last; a model nobody calls was there on days one and three only.
	d1 := rep(1, 24, finding("GPU001", "dev/Pod/notebook", 24), finding("GPU004", "node/gpu-a", 48), finding("GPU002", "ml/Deployment/old", 24))
	d2 := rep(2, 24, finding("GPU001", "dev/Pod/notebook", 24))
	d3 := rep(3, 24, finding("GPU001", "dev/Pod/notebook", 24), finding("GPU011", "ml/Deployment/crash", 12), finding("GPU002", "ml/Deployment/old", 20),
		analyze.Finding{Rule: "GPU007", Title: "advice", Target: "ml/Deployment/small"})
	got, err := Build([]*analyze.Report{d3, d1, d2})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Points) != 3 || !got.Points[0].End.Equal(d1.Window.End) || !got.Points[2].End.Equal(d3.Window.End) {
		t.Fatalf("points = %+v", got.Points)
	}
	p := got.Points[0]
	if p.WasteGPUHours != 96 || p.WasteShare != 0.25 || p.WastePerDay != 96 || p.WasteCostPerDay != 192 || p.Findings != 3 || p.Advice != 0 || !p.Priced {
		t.Errorf("first point = %+v", p)
	}
	if p := got.Points[2]; p.Findings != 3 || p.Advice != 1 || p.WasteGPUHours != 56 {
		t.Errorf("latest point = %+v", p)
	}
	if !got.Priced || got.Currency != "USD" || len(got.Notes) != 0 {
		t.Errorf("priced %v, currency %s, notes %v", got.Priced, got.Currency, got.Notes)
	}

	// Standing: the notebook for three reports and 72 GPU-hours in all; the model for one, since it was gone on
	// day two; the crash loop for one. Advice is not listed.
	if len(got.Standing) != 3 || got.StandingAllAlong != 1 {
		t.Fatalf("standing = %+v", got.Standing)
	}
	nb := got.Standing[0]
	if nb.Target != "dev/Pod/notebook" || nb.Reports != 3 || !nb.Since.Equal(d1.Window.End) || nb.TotalGPUHours != 72 || nb.TotalCost != 144 || nb.WasteGPUHours != 24 {
		t.Errorf("notebook = %+v", nb)
	}
	old := got.Standing[1]
	if old.Target != "ml/Deployment/old" || old.Reports != 1 || !old.Since.Equal(d3.Window.End) || old.TotalGPUHours != 20 {
		t.Errorf("old model = %+v", old)
	}
	if got.Standing[2].Target != "ml/Deployment/crash" {
		t.Errorf("third = %+v", got.Standing[2])
	}
	// Resolved since the first report: the stranded node, 48 GPU-hours a day.
	if got.Resolved != 1 || got.ResolvedPerDay != 48 {
		t.Errorf("resolved %d, %v a day", got.Resolved, got.ResolvedPerDay)
	}

	// By rule, the latest's largest first.
	want := []RuleTrend{
		{"GPU001", "title of GPU001", 24, 24, 1, 1},
		{"GPU002", "title of GPU002", 24, 20, 1, 1},
		{"GPU011", "title of GPU011", 0, 12, 0, 1},
		{"GPU004", "title of GPU004", 48, 0, 1, 0},
	}
	if len(got.Rules) != len(want) {
		t.Fatalf("rules = %+v", got.Rules)
	}
	for i, w := range want {
		if got.Rules[i] != w {
			t.Errorf("rule %d = %+v, want %+v", i, got.Rules[i], w)
		}
	}
}

// A week's report after two daily ones: waste compares by the day and as a share, and the trend says so.
func TestBuildScalesWindowsOfDifferentLengths(t *testing.T) {
	day := rep(1, 24, finding("GPU001", "dev/Pod/notebook", 24))
	week := rep(8, 168, finding("GPU001", "dev/Pod/notebook", 84))
	got, err := Build([]*analyze.Report{day, week})
	if err != nil {
		t.Fatal(err)
	}
	if got.Points[1].WastePerDay != 12 || math.Abs(got.Points[1].WasteShare-84.0/(16*168)) > 1e-12 || got.Points[0].WastePerDay != 24 {
		t.Errorf("points = %+v", got.Points)
	}
	if got.Rules[0].First != 24 || got.Rules[0].Latest != 12 {
		t.Errorf("rule = %+v", got.Rules[0])
	}
	if len(got.Notes) != 1 || !strings.Contains(got.Notes[0], "the windows differ in length") {
		t.Errorf("notes = %v", got.Notes)
	}
}

func TestBuildNotesWhatMakesReportsIncomparable(t *testing.T) {
	a, b := rep(1, 24), rep(2, 24)
	b.Source = "http://other:9090"
	b.Tool = "gpucost v0.5.0"
	b.Summary.PricedShare = 0
	got, err := Build([]*analyze.Report{a, b})
	if err != nil {
		t.Fatal(err)
	}
	notes := strings.Join(got.Notes, "\n")
	for _, want := range []string{"1 of the 2 reports have prices", "come from 2 sources", "different versions of gpucost"} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes lack %q:\n%s", want, notes)
		}
	}
	if got.Priced {
		t.Error("priced, with one report without prices")
	}
	// Same tool, other thresholds.
	b.Tool = a.Tool
	b.Thresholds.IdleActivity = 0.2
	got, _ = Build([]*analyze.Report{a, b})
	if !strings.Contains(strings.Join(got.Notes, "\n"), "different thresholds") {
		t.Errorf("notes = %v", got.Notes)
	}
}

func TestBuildRefusesWhatIsNoTrend(t *testing.T) {
	if _, err := Build([]*analyze.Report{rep(1, 24)}); err == nil || !strings.Contains(err.Error(), "two reports or more") {
		t.Errorf("one report: %v", err)
	}
	if _, err := Build([]*analyze.Report{rep(1, 24), rep(1, 24), rep(2, 24)}); err == nil || !strings.Contains(err.Error(), "window ending 2026-12-01 00:00 UTC") {
		t.Errorf("the same window twice: %v", err)
	}
	a, b := rep(1, 24), rep(2, 24)
	b.Currency = "EUR"
	if _, err := Build([]*analyze.Report{a, b}); err == nil || !strings.Contains(err.Error(), "2 currencies") {
		t.Errorf("two currencies: %v", err)
	}
	// A fleet with nothing offered has no share to divide by.
	z := rep(3, 24)
	z.Summary.OfferedGPUHours = 0
	got, err := Build([]*analyze.Report{rep(1, 24), z})
	if err != nil || got.Points[1].WasteShare != 0 || len(got.Standing) != 0 || got.Standing == nil || got.Rules == nil {
		t.Errorf("empty fleet: %+v, %v", got, err)
	}
}

// Two idle pods of one Deployment are two findings naming one workload: it stands once, with both pods' hours.
func TestBuildStandsAWorkloadOnceForAllItsPods(t *testing.T) {
	pod := func(hours float64) analyze.Finding { return finding("GPU001", "ml/Deployment/batch", hours) }
	got, err := Build([]*analyze.Report{rep(1, 24, pod(6), pod(6)), rep(2, 24, pod(6), pod(4))})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Standing) != 1 {
		t.Fatalf("standing = %+v", got.Standing)
	}
	if st := got.Standing[0]; st.Reports != 2 || st.WasteGPUHours != 10 || st.TotalGPUHours != 22 || st.TotalCost != 44 {
		t.Errorf("standing = %+v", st)
	}
	if got.StandingAllAlong != 1 {
		t.Errorf("standing all along = %d", got.StandingAllAlong)
	}
}

// The resolved findings' GPU-hours a day are a sum of floats, which depends on the order it is taken in down to the
// last digits. Taken over a map, it came out different from one run to the next for the same reports.
func TestResolvedIsTheSameEveryRun(t *testing.T) {
	var first []analyze.Finding
	for i := 0; i < 40; i++ {
		first = append(first, finding("GPU001", "ns/Pod/p"+strings.Repeat("x", i), 0.1+float64(i)/7))
	}
	d1 := rep(1, 24, first...)
	d2 := rep(2, 24, finding("GPU001", "ns/Pod/other", 1))
	var want float64
	for i := 0; i < 200; i++ {
		got, err := Build([]*analyze.Report{d1, d2})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			want = got.ResolvedPerDay
			continue
		}
		if math.Float64bits(got.ResolvedPerDay) != math.Float64bits(want) {
			t.Fatalf("run %d: resolved %.17g a day, run 1 %.17g", i+1, got.ResolvedPerDay, want)
		}
	}
}

// A finding the latest report lists as accepted is still there: its owners decided to keep it. It is not among the
// findings resolved since the first report, as gpucost diff has it.
func TestAcceptedIsNotResolved(t *testing.T) {
	stranded, idle := finding("GPU004", "node/gpu-a", 48), finding("GPU001", "dev/Pod/notebook", 24)
	latest := rep(8, 24)
	latest.Accepted = []analyze.AcceptedFinding{{Finding: stranded, Reason: "launch headroom", Until: "2027-01-31"}}
	got, err := Build([]*analyze.Report{rep(1, 24, stranded, idle), latest})
	if err != nil {
		t.Fatal(err)
	}
	if got.Resolved != 1 || got.ResolvedPerDay != 24 {
		t.Errorf("resolved = %d findings, %v GPU-hours a day: want the notebook alone, 24", got.Resolved, got.ResolvedPerDay)
	}
}

// A report made without prices is in the default currency, dollars, whatever the fleet pays in. As the latest of a
// trend it made dollars of the euros the earlier reports are priced in.
func TestCurrencyIsThePricedReports(t *testing.T) {
	d1, d2 := rep(1, 24, finding("GPU004", "node/gpu-a", 48)), rep(2, 24, finding("GPU004", "node/gpu-a", 48))
	d1.Currency, d2.Summary.PricedShare = "EUR", 0
	for _, rs := range [][]*analyze.Report{{d1, d2}, {d2, d1}} {
		got, err := Build(rs)
		if err != nil {
			t.Fatal(err)
		}
		if got.Currency != "EUR" || got.Priced || !got.Points[0].Priced {
			t.Errorf("currency = %s, priced %v", got.Currency, got.Priced)
		}
	}
}

// A week scanned every day is in seven reports: added up over them, an idle GPU wasted 1,176 GPU-hours in the 312 it
// was there. The sum is what the reports give, and it was given without a word on what it counts.
func TestOverlappingWindowsAreNoted(t *testing.T) {
	var daily []*analyze.Report
	for day := 10; day < 17; day++ {
		daily = append(daily, rep(day, 168, finding("GPU001", "dev/Pod/notebook", 168)))
	}
	got, err := Build(daily)
	if err != nil {
		t.Fatal(err)
	}
	if got.Standing[0].TotalGPUHours != 1176 {
		t.Errorf("total = %g", got.Standing[0].TotalGPUHours)
	}
	if len(got.Notes) != 1 || !strings.Contains(got.Notes[0], "the windows overlap") {
		t.Errorf("notes = %q", got.Notes)
	}
	// A job that starts a few minutes earlier or later than the day before is no overlap to speak of.
	a, b := rep(1, 24, finding("GPU001", "dev/Pod/notebook", 24)), rep(2, 24, finding("GPU001", "dev/Pod/notebook", 24))
	b.Window.Start, b.Window.End = b.Window.Start.Add(-5*time.Minute), b.Window.End.Add(-5*time.Minute)
	if got, err := Build([]*analyze.Report{a, b}); err != nil || len(got.Notes) != 0 {
		t.Errorf("five minutes: notes = %q, err = %v", got.Notes, err)
	}
}
