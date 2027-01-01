// Package trend lines up several gpucost reports of the same fleet in time: how its waste moved from one report to
// the next, and which findings have stood the longest.
package trend

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
)

// Point is one report, as a point on the trend.
type Point struct {
	// End is the end of the report's window and WindowHours its length.
	End         time.Time `json:"end"`
	WindowHours float64   `json:"window_hours"`
	Nodes       int       `json:"nodes"`
	Pods        int       `json:"pods"`
	// GPU-hours and cost as the report gave them, for its own window.
	OfferedGPUHours   float64 `json:"offered_gpu_hours"`
	RequestedGPUHours float64 `json:"requested_gpu_hours"`
	Activity          float64 `json:"activity"`
	// ActivityMeasured is false for a report that measured no GPU activity: its Activity of 0 is then no figure.
	ActivityMeasured bool    `json:"activity_measured"`
	Cost             float64 `json:"cost"`
	WasteGPUHours    float64 `json:"waste_gpu_hours"`
	WasteCost        float64 `json:"waste_cost"`
	// Priced is false for a report made without prices. CostPriced is false for one that had no price for a requested
	// GPU-hour: its Cost of 0 is then no cost, though the GPUs no pod requested may have one.
	Priced     bool `json:"priced"`
	CostPriced bool `json:"cost_priced"`
	// WasteShare is the waste as a share of the GPU-hours the nodes offered: it compares windows of any length.
	WasteShare float64 `json:"waste_share"`
	// WastePerDay and WasteCostPerDay are the waste scaled to 24 hours.
	WastePerDay     float64 `json:"waste_gpu_hours_per_day"`
	WasteCostPerDay float64 `json:"waste_cost_per_day"`
	// Findings counts the report's findings that carry waste, and Advice those that do not.
	Findings int `json:"findings"`
	Advice   int `json:"advice"`
}

// Standing is a finding of the latest report and how long it has been there: the unbroken run of reports, back
// from the latest, that have it.
type Standing struct {
	Rule     string           `json:"rule"`
	Title    string           `json:"title"`
	Target   string           `json:"target"`
	Severity analyze.Severity `json:"severity"`
	// Since is the end of the window of the earliest report in the run, and Reports the run's length.
	Since   time.Time `json:"since"`
	Reports int       `json:"reports"`
	// WasteGPUHours and WasteCost are the latest report's; TotalGPUHours and TotalCost add up the run's.
	WasteGPUHours float64 `json:"waste_gpu_hours"`
	WasteCost     float64 `json:"waste_cost"`
	TotalGPUHours float64 `json:"total_gpu_hours"`
	TotalCost     float64 `json:"total_cost"`
	// Priced is false when a report of the run had no price for part of the waste: the costs are then less than it was.
	Priced bool `json:"priced"`
}

// RuleTrend is one rule's waste in the first report and in the latest.
type RuleTrend struct {
	Rule  string `json:"rule"`
	Title string `json:"title"`
	// First and Latest are GPU-hours a day, so reports of different lengths compare.
	First  float64 `json:"first_gpu_hours_per_day"`
	Latest float64 `json:"latest_gpu_hours_per_day"`
	// FirstFindings and LatestFindings count the rule's findings.
	FirstFindings  int `json:"first_findings"`
	LatestFindings int `json:"latest_findings"`
}

// Result is the trend across the reports, oldest first.
type Result struct {
	Source   string  `json:"source"`
	Currency string  `json:"currency"`
	Priced   bool    `json:"priced"`
	Points   []Point `json:"points"`
	// Standing lists the latest report's findings with waste, the longest-standing first, and StandingAllAlong
	// counts those that every report has.
	Standing         []Standing `json:"standing"`
	StandingAllAlong int        `json:"standing_all_along"`
	// Rules is the waste by rule, first report against latest.
	Rules []RuleTrend `json:"rules"`
	// Resolved counts the findings with waste in the first report that the latest no longer has, neither among
	// its findings nor among those it lists as accepted, and ResolvedPerDay their GPU-hours a day then.
	Resolved       int      `json:"resolved"`
	ResolvedPerDay float64  `json:"resolved_gpu_hours_per_day"`
	Notes          []string `json:"notes,omitempty"`
}

// Build lines the reports up by the end of their windows. It wants at least two, of different windows.
func Build(reports []*analyze.Report) (*Result, error) {
	if len(reports) < 2 {
		return nil, fmt.Errorf("a trend needs two reports or more, got %d", len(reports))
	}
	rs := append([]*analyze.Report(nil), reports...)
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].Window.End.Before(rs[j].Window.End) })
	for i := 1; i < len(rs); i++ {
		if rs[i].Window.End.Equal(rs[i-1].Window.End) {
			return nil, fmt.Errorf("two reports have a window ending %s: a trend wants one report for each window",
				rs[i].Window.End.UTC().Format("2006-01-02 15:04 MST"))
		}
	}
	latest := rs[len(rs)-1]
	out := &Result{Source: latest.Source, Currency: latest.Currency, Priced: true, Standing: []Standing{}, Rules: []RuleTrend{}}
	sources, tools, thresholds, lengths := map[string]bool{}, map[string]bool{}, map[analyze.Thresholds]bool{}, map[float64]bool{}
	currencies := map[string]bool{}
	for _, r := range rs {
		s := r.Summary
		p := Point{
			End: r.Window.End, WindowHours: r.Window.Hours(), Nodes: s.Nodes, Pods: s.Pods,
			OfferedGPUHours: s.OfferedGPUHours, RequestedGPUHours: s.RequestedGPUHours, Activity: s.Activity, ActivityMeasured: s.MeasuredGPUHours > 0,
			Cost: s.Cost, WasteGPUHours: s.WasteGPUHours, WasteCost: s.WasteCost, Priced: s.HasPrices(), CostPriced: s.PricedShare > 0,
		}
		if s.OfferedGPUHours > 0 {
			p.WasteShare = s.WasteGPUHours / s.OfferedGPUHours
		}
		p.WastePerDay, p.WasteCostPerDay = perDay(s.WasteGPUHours, p.WindowHours), perDay(s.WasteCost, p.WindowHours)
		for _, f := range r.Findings {
			if f.WasteGPUHours > 0 {
				p.Findings++
			} else {
				p.Advice++
			}
		}
		out.Points = append(out.Points, p)
		out.Priced = out.Priced && p.Priced
		if p.Priced {
			// An unpriced report's currency is a default and says nothing.
			currencies[strings.ToUpper(r.Currency)] = true
			out.Currency = r.Currency
		}
		sources[r.Source], tools[r.Tool], thresholds[r.Thresholds], lengths[p.WindowHours] = true, true, true, true
	}
	if len(currencies) > 1 {
		return nil, fmt.Errorf("the reports are priced in %d currencies: a trend wants one", len(currencies))
	}
	if !out.Priced {
		priced := 0
		for _, p := range out.Points {
			if p.Priced {
				priced++
			}
		}
		if priced > 0 {
			out.Notes = append(out.Notes, fmt.Sprintf("%d of the %d reports have prices: the trend is in GPU-hours", priced, len(rs)))
		}
	}
	if len(sources) > 1 {
		out.Notes = append(out.Notes, fmt.Sprintf("the reports come from %d sources: a trend is of one fleet", len(sources)))
	}
	if len(lengths) > 1 {
		out.Notes = append(out.Notes, "the windows differ in length: waste is compared by the day and as a share of the GPU-hours offered")
	}
	for i := 1; i < len(rs); i++ {
		// A tenth of a window leaves room for a job that does not start at the same minute every time.
		if shared := rs[i-1].Window.End.Sub(rs[i].Window.Start); shared > rs[i].Window.Length()/10 {
			out.Notes = append(out.Notes, "the windows overlap: the hours two reports share are counted in both, so what a finding wasted in all is less than the sum given")
			break
		}
	}
	switch {
	case len(tools) > 1:
		out.Notes = append(out.Notes, "the reports were made by different versions of gpucost: a rule only the later ones have finds waste the earlier could not")
	case len(thresholds) > 1:
		out.Notes = append(out.Notes, "the reports were made with different thresholds: waste may have moved because of that alone")
	}
	if off := analyze.SkippedInSome(rs...); off != "" {
		out.Notes = append(out.Notes, off+" turned off for some of the reports and not for others: waste may have moved because of that alone")
	}

	// How long each finding of the latest report has stood.
	// A rule that judges pods one by one names a workload once for each of its pods: by rule and target, they are
	// one finding, their sum.
	key := func(f analyze.Finding) string { return f.Rule + "\x00" + f.Target }
	has := make([]map[string]analyze.Finding, len(rs))
	for i, r := range rs {
		has[i] = map[string]analyze.Finding{}
		for _, f := range analyze.ByTarget(r.Findings) {
			has[i][key(f)] = f
		}
	}
	for _, f := range analyze.ByTarget(latest.Findings) {
		if f.WasteGPUHours <= 0 {
			continue
		}
		st := Standing{Rule: f.Rule, Title: f.Title, Target: f.Target, Severity: f.Severity, WasteGPUHours: f.WasteGPUHours, WasteCost: f.WasteCost, Priced: true}
		for i := len(rs) - 1; i >= 0; i-- {
			was, ok := has[i][key(f)]
			if !ok {
				break
			}
			st.Reports++
			st.Since = rs[i].Window.End
			st.TotalGPUHours += was.WasteGPUHours
			st.TotalCost += was.WasteCost
			st.Priced = st.Priced && was.Priced
		}
		if st.Reports == len(rs) {
			out.StandingAllAlong++
		}
		out.Standing = append(out.Standing, st)
	}
	sort.SliceStable(out.Standing, func(i, j int) bool {
		a, b := out.Standing[i], out.Standing[j]
		if a.Reports != b.Reports {
			return a.Reports > b.Reports
		}
		if a.TotalGPUHours != b.TotalGPUHours {
			return a.TotalGPUHours > b.TotalGPUHours
		}
		return a.Rule+a.Target < b.Rule+b.Target
	})
	first := rs[0]
	// A finding the latest report lists as accepted is still there, by its owners' decision: not resolved.
	accepted := map[string]bool{}
	for _, af := range latest.Accepted {
		accepted[key(af.Finding)] = true
	}
	// In the first report's order, not the map's: a sum of floats differs in its last digits with the order.
	for _, f := range analyze.ByTarget(first.Findings) {
		if _, still := has[len(rs)-1][key(f)]; !still && !accepted[key(f)] && f.WasteGPUHours > 0 {
			out.Resolved++
			out.ResolvedPerDay += perDay(f.WasteGPUHours, first.Window.Hours())
		}
	}

	// Waste by rule, first against latest.
	rules := map[string]*RuleTrend{}
	add := func(r *analyze.Report, latest bool) {
		for _, f := range r.Findings {
			if f.WasteGPUHours <= 0 {
				continue
			}
			rt := rules[f.Rule]
			if rt == nil {
				rt = &RuleTrend{Rule: f.Rule, Title: f.Title}
				rules[f.Rule] = rt
			}
			if latest {
				rt.Latest += perDay(f.WasteGPUHours, r.Window.Hours())
				rt.LatestFindings++
				rt.Title = f.Title
			} else {
				rt.First += perDay(f.WasteGPUHours, r.Window.Hours())
				rt.FirstFindings++
			}
		}
	}
	add(first, false)
	add(latest, true)
	for _, rt := range rules {
		out.Rules = append(out.Rules, *rt)
	}
	sort.Slice(out.Rules, func(i, j int) bool {
		a, b := out.Rules[i], out.Rules[j]
		if a.Latest != b.Latest {
			return a.Latest > b.Latest
		}
		if a.First != b.First {
			return a.First > b.First
		}
		return a.Rule < b.Rule
	})
	return out, nil
}

// perDay scales a window's figure to 24 hours.
func perDay(v, windowHours float64) float64 {
	if windowHours <= 0 {
		return 0
	}
	return v * 24 / windowHours
}
