package report

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/trend"
)

// TrendSchema names the JSON trend's format, kept apart from the report's own.
const TrendSchema = "gpucost.trend/v1"

// TrendJSON writes the trend as indented JSON.
func TrendJSON(w io.Writer, t *trend.Result) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(struct {
		Schema string `json:"schema"`
		*trend.Result
	}{TrendSchema, t})
}

// TrendCSV writes one row for each report, for a spreadsheet or a chart.
func TrendCSV(w io.Writer, t *trend.Result) error {
	cw := csv.NewWriter(w)
	if err := cw.Write([]string{"window_end", "window_hours", "nodes", "pods", "offered_gpu_hours", "requested_gpu_hours", "activity",
		"cost", "waste_gpu_hours", "waste_cost", "currency", "priced", "waste_share", "waste_gpu_hours_per_day", "waste_cost_per_day", "findings", "advice"}); err != nil {
		return err
	}
	for _, p := range t.Points {
		// An empty cell is left out of a chart; a 0 is drawn.
		activity := ""
		if p.ActivityMeasured {
			activity = num(p.Activity)
		}
		cost := num(p.Cost)
		if p.Priced && !p.CostPriced {
			cost = ""
		}
		if err := cw.Write([]string{
			p.End.UTC().Format("2006-01-02T15:04:05Z"), num(p.WindowHours), strconv.Itoa(p.Nodes), strconv.Itoa(p.Pods),
			num(p.OfferedGPUHours), num(p.RequestedGPUHours), activity, cost, num(p.WasteGPUHours), num(p.WasteCost),
			t.Currency, strconv.FormatBool(p.Priced), num(p.WasteShare), num(p.WastePerDay), num(p.WasteCostPerDay),
			strconv.Itoa(p.Findings), strconv.Itoa(p.Advice),
		}); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// trendSpan is the reports' count and the days their windows end on.
func trendSpan(t *trend.Result) string {
	first, last := t.Points[0], t.Points[len(t.Points)-1]
	return fmt.Sprintf("%d reports · %s to %s", len(t.Points), first.End.UTC().Format("2006-01-02"), last.End.UTC().Format("2006-01-02"))
}

// trendSpark draws the waste a day of each report as a column, the tallest the largest.
func trendSpark(t *trend.Result) string {
	top := 0.0
	for _, p := range t.Points {
		top = math.Max(top, p.WastePerDay)
	}
	var b strings.Builder
	for _, p := range t.Points {
		level := 0
		if top > 0 {
			level = int(math.Ceil(p.WastePerDay / top * 8))
		}
		b.WriteRune(bars[min(level, 8)])
	}
	return b.String()
}

// trendHeadline is how the waste moved from the first report to the latest: by the day, and as a share of the
// GPU-hours offered.
func trendHeadline(t *trend.Result) (perDay, share string) {
	first, last := t.Points[0], t.Points[len(t.Points)-1]
	perDay = fmt.Sprintf("%s → %s GPU-hours (%s)", hours(first.WastePerDay), hours(last.WastePerDay), signed(last.WastePerDay-first.WastePerDay, hours))
	if t.Priced {
		m := func(v float64) string { return money(v, t.Currency) }
		perDay += fmt.Sprintf(" · %s → %s (%s)", m(first.WasteCostPerDay), m(last.WasteCostPerDay), signed(last.WasteCostPerDay-first.WasteCostPerDay, m))
	}
	share = fmt.Sprintf("%s → %s of the GPU-hours offered", wastedShare(first), wastedShare(last))
	return perDay, share
}

// wastedShare is a report's waste as a share of the GPU-hours offered, or n/a for one that has none to compare with.
func wastedShare(p trend.Point) string { return share(p.WasteGPUHours, p.OfferedGPUHours) }

// trendActivity is a report's GPU activity, or n/a for one that measured none.
func trendActivity(p trend.Point) string {
	if !p.ActivityMeasured {
		return "n/a"
	}
	return pct(p.Activity)
}

// standingText is how long a finding has stood and what it has wasted in that time.
func standingText(s trend.Standing, t *trend.Result) string {
	priced := t.Priced && s.Priced
	out := fmt.Sprintf("%s, since %s · %s GPU-hours now", plural(s.Reports, "report"), s.Since.UTC().Format("2006-01-02"), hours(s.WasteGPUHours))
	if s.Reports > 1 {
		out += fmt.Sprintf(" · %s in all", hours(s.TotalGPUHours))
		if priced {
			out += " (" + money(s.TotalCost, t.Currency) + ")"
		}
	} else if priced {
		out += " (" + money(s.WasteCost, t.Currency) + ")"
	}
	return out
}

// TrendText writes the trend for a terminal.
func TrendText(w io.Writer, t *trend.Result) error {
	b := &errWriter{w: w}
	b.printf("gpucost trend · %s · %s\n\n", trendSpan(t), t.Source)
	perDay, share := trendHeadline(t)
	b.printf("  Waste a day   %s  %s\n", trendSpark(t), perDay)
	b.printf("  Wasted        %s\n", share)

	b.printf("\nReports\n")
	tw := tabwriter.NewWriter(b, 0, 4, 2, ' ', 0)
	fmt.Fprintf(tw, "  WINDOW ENDING\tLENGTH\tREQUESTED\tACTIVITY\tCOST\tWASTE GPU-HOURS\tWASTE\tWASTED\tFINDINGS\n")
	for _, p := range t.Points {
		cost, waste := "-", "-"
		if p.Priced {
			waste = money(p.WasteCost, t.Currency)
		}
		if p.CostPriced {
			cost = money(p.Cost, t.Currency)
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%d\n", p.End.UTC().Format("2006-01-02 15:04"), hoursText(p.WindowHours),
			hours(p.RequestedGPUHours), trendActivity(p), cost, hours(p.WasteGPUHours), waste, wastedShare(p), p.Findings)
	}
	if err := tw.Flush(); err != nil {
		return err
	}

	if len(t.Rules) > 0 {
		b.printf("\nWaste by rule, GPU-hours a day\n")
		tw = tabwriter.NewWriter(b, 0, 4, 2, ' ', 0)
		fmt.Fprintf(tw, "  RULE\tWHAT\tFIRST\tLATEST\tCHANGE\n")
		for _, r := range t.Rules {
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\n", r.Rule, r.Title, hours(r.First), hours(r.Latest), signed(r.Latest-r.First, hours))
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}

	if len(t.Standing) > 0 {
		b.printf("\nStanding findings (%d in the latest report, %d of them in every report)\n", len(t.Standing), t.StandingAllAlong)
		for _, s := range t.Standing {
			b.printf("  %-6s %s %s · %s\n         %s\n", strings.ToUpper(string(s.Severity)), s.Rule, s.Title, s.Target, standingText(s, t))
		}
	} else {
		b.printf("\nThe latest report has no finding with waste.\n")
	}
	if t.Resolved > 0 {
		b.printf("\nResolved since the first report: %s, %s GPU-hours a day then.\n", plural(t.Resolved, "finding"), hours(t.ResolvedPerDay))
	}
	if len(t.Notes) > 0 {
		b.printf("\nNotes\n")
		for _, n := range t.Notes {
			for i, line := range wrap(n, 96) {
				lead := "  - "
				if i > 0 {
					lead = "    "
				}
				b.printf("%s%s\n", lead, line)
			}
		}
	}
	return b.err
}

// TrendMarkdown writes the trend as GitHub-flavoured Markdown, for a job summary or an issue.
func TrendMarkdown(w io.Writer, t *trend.Result) error {
	b := &errWriter{w: w}
	perDay, share := trendHeadline(t)
	b.printf("## gpucost trend\n\n%s, from `%s`.\n\n", trendSpan(t), cell(t.Source))
	b.printf("| | First → latest |\n|---|---|\n| Waste a day | %s |\n| Wasted | %s |\n\n", perDay, share)

	b.printf("| Window ending | Length | Requested GPU-hours | Activity | Cost | Waste GPU-hours | Waste | Wasted | Findings |\n|---|---|---|---|---|---|---|---|---|\n")
	for _, p := range t.Points {
		cost, waste := "-", "-"
		if p.Priced {
			waste = money(p.WasteCost, t.Currency)
		}
		if p.CostPriced {
			cost = money(p.Cost, t.Currency)
		}
		b.printf("| %s | %s | %s | %s | %s | %s | %s | %s | %d |\n", p.End.UTC().Format("2006-01-02 15:04"), hoursText(p.WindowHours),
			hours(p.RequestedGPUHours), trendActivity(p), cost, hours(p.WasteGPUHours), waste, wastedShare(p), p.Findings)
	}
	if len(t.Rules) > 0 {
		b.printf("\n### Waste by rule, GPU-hours a day\n\n| Rule | What | First | Latest | Change |\n|---|---|---|---|---|\n")
		for _, r := range t.Rules {
			b.printf("| %s | %s | %s | %s | %s |\n", r.Rule, plainCell(r.Title), hours(r.First), hours(r.Latest), signed(r.Latest-r.First, hours))
		}
	}
	if len(t.Standing) > 0 {
		b.printf("\n### Standing findings\n\n%d in the latest report, %d of them in every report.\n\n| Severity | Rule | Finding | Target | Standing |\n|---|---|---|---|---|\n",
			len(t.Standing), t.StandingAllAlong)
		for _, s := range t.Standing {
			b.printf("| %s | %s | %s | `%s` | %s |\n", s.Severity, s.Rule, plainCell(s.Title), cell(s.Target), standingText(s, t))
		}
	}
	if t.Resolved > 0 {
		b.printf("\nResolved since the first report: %s, %s GPU-hours a day then.\n", plural(t.Resolved, "finding"), hours(t.ResolvedPerDay))
	}
	for _, n := range t.Notes {
		b.printf("\n> %s\n", plain(n))
	}
	return b.err
}

// hoursText is a window's length in days or hours.
func hoursText(h float64) string {
	if h >= 24 && math.Mod(h, 24) == 0 {
		return fmt.Sprintf("%dd", int(h/24))
	}
	if math.Mod(h, 1) == 0 {
		return fmt.Sprintf("%dh", int(h))
	}
	return fmt.Sprintf("%.1fh", h)
}
