package report

import (
	"encoding/csv"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/trend"
)

// sampleTrend is three daily reports: waste of 96, 24 and 48 GPU-hours on 384 offered, one finding standing all
// along, one since the latest report, and one of the first report resolved.
func sampleTrend() *trend.Result {
	day := func(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }
	point := func(d int, waste float64, findings int) trend.Point {
		return trend.Point{
			End: day(d), WindowHours: 24, Nodes: 2, Pods: 4, OfferedGPUHours: 384, RequestedGPUHours: 288, Activity: 0.5, ActivityMeasured: true,
			Cost: 576, WasteGPUHours: waste, WasteCost: waste * 2, Priced: true, CostPriced: true, WasteShare: waste / 384,
			WastePerDay: waste, WasteCostPerDay: waste * 2, Findings: findings,
		}
	}
	return &trend.Result{
		Source: "http://prometheus:9090", Currency: "USD", Priced: true,
		Points: []trend.Point{point(1, 96, 2), point(2, 24, 1), point(3, 48, 2)},
		Standing: []trend.Standing{
			{Rule: "GPU001", Title: "GPUs held but never used", Target: "dev/Pod/notebook|x", Severity: analyze.High, Since: day(1), Reports: 3,
				WasteGPUHours: 24, WasteCost: 48, TotalGPUHours: 72, TotalCost: 144, Priced: true},
			{Rule: "GPU011", Title: "Pod kept restarting while holding GPUs", Target: "ml/Deployment/crash", Severity: analyze.Medium, Since: day(3), Reports: 1,
				WasteGPUHours: 24, WasteCost: 48, TotalGPUHours: 24, TotalCost: 48, Priced: true},
		},
		StandingAllAlong: 1,
		Rules: []trend.RuleTrend{
			{Rule: "GPU001", Title: "GPUs held but never used", First: 24, Latest: 24, FirstFindings: 1, LatestFindings: 1},
			{Rule: "GPU011", Title: "Pod kept restarting while holding GPUs", Latest: 24, LatestFindings: 1},
			{Rule: "GPU004", Title: "GPUs no pod requested", First: 72, FirstFindings: 1},
		},
		Resolved: 1, ResolvedPerDay: 72,
		Notes: []string{"the reports were made with different thresholds: waste may have moved because of that alone"},
	}
}

func TestTrendText(t *testing.T) {
	var b strings.Builder
	if err := TrendText(&b, sampleTrend()); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{
		"gpucost trend · 3 reports · 2026-12-01 to 2026-12-03 · http://prometheus:9090\n",
		// 96, 24 and 48 of a tallest 96: full, a quarter, a half.
		"  Waste a day   █▂▄  96.0 → 48.0 GPU-hours (-48.0) · $192.00 → $96.00 (-$96.00)\n",
		"  Wasted        25.0% → 12.5% of the GPU-hours offered\n",
		"  2026-12-02 00:00  1d      288.0      50.0%     $576.00  24.0             $48.00   6.2%    1\n",
		"  GPU011  Pod kept restarting while holding GPUs  0.0    24.0    +24.0\n",
		"  GPU004  GPUs no pod requested                   72.0   0.0     -72.0\n",
		"Standing findings (2 in the latest report, 1 of them in every report)\n",
		"  HIGH   GPU001 GPUs held but never used · dev/Pod/notebook|x\n         3 reports, since 2026-12-01 · 24.0 GPU-hours now · 72.0 in all ($144.00)\n",
		"  MEDIUM GPU011 Pod kept restarting while holding GPUs · ml/Deployment/crash\n         1 report, since 2026-12-03 · 24.0 GPU-hours now ($48.00)\n",
		"Resolved since the first report: 1 finding, 72.0 GPU-hours a day then.\n",
		"Notes\n  - the reports were made with different thresholds",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("text lacks %q:\n%s", want, out)
		}
	}
}

func TestTrendTextWithoutPricesOrFindings(t *testing.T) {
	tr := sampleTrend()
	tr.Priced = false
	for i := range tr.Points {
		tr.Points[i].Priced, tr.Points[i].CostPriced = false, false
	}
	tr.Standing, tr.Rules, tr.Resolved, tr.Notes = nil, nil, 0, nil
	var b strings.Builder
	if err := TrendText(&b, tr); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	if strings.Contains(out, "$") || strings.Contains(out, "Waste by rule") || strings.Contains(out, "Resolved") || strings.Contains(out, "Notes") {
		t.Errorf("a trend without prices, rules or notes shows them:\n%s", out)
	}
	for _, want := range []string{
		"  Waste a day   █▂▄  96.0 → 48.0 GPU-hours (-48.0)\n",
		"  2026-12-01 00:00  1d      288.0      50.0%     -     96.0             -      25.0%   2\n",
		"The latest report has no finding with waste.\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("text lacks %q:\n%s", want, out)
		}
	}
}

func TestTrendMarkdownJSONAndCSV(t *testing.T) {
	var md, js, cs strings.Builder
	tr := sampleTrend()
	if err := TrendMarkdown(&md, tr); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"## gpucost trend\n\n3 reports · 2026-12-01 to 2026-12-03, from `http://prometheus:9090`.\n",
		"| Waste a day | 96.0 → 48.0 GPU-hours (-48.0) · $192.00 → $96.00 (-$96.00) |\n",
		"| 2026-12-03 00:00 | 1d | 288.0 | 50.0% | $576.00 | 48.0 | $96.00 | 12.5% | 2 |\n",
		"| GPU004 | GPUs no pod requested | 72.0 | 0.0 | -72.0 |\n",
		// A pipe in a name does not break the table.
		"| high | GPU001 | GPUs held but never used | `dev/Pod/notebook\\|x` | 3 reports, since 2026-12-01 · 24.0 GPU-hours now · 72.0 in all ($144.00) |\n",
		"\n> the reports were made with different thresholds",
	} {
		if !strings.Contains(md.String(), want) {
			t.Errorf("markdown lacks %q:\n%s", want, md.String())
		}
	}

	if err := TrendJSON(&js, tr); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Schema string `json:"schema"`
		Points []struct {
			End         time.Time `json:"end"`
			WastePerDay float64   `json:"waste_gpu_hours_per_day"`
		} `json:"points"`
		Standing []struct {
			Reports int `json:"reports"`
		} `json:"standing"`
		Resolved int `json:"resolved"`
	}
	if err := json.Unmarshal([]byte(js.String()), &got); err != nil {
		t.Fatal(err)
	}
	if got.Schema != "gpucost.trend/v1" || len(got.Points) != 3 || got.Points[2].WastePerDay != 48 || got.Standing[0].Reports != 3 || got.Resolved != 1 {
		t.Errorf("json = %+v", got)
	}

	if err := TrendCSV(&cs, tr); err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(strings.NewReader(cs.String())).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 || len(rows[0]) != 17 || rows[0][0] != "window_end" || rows[1][0] != "2026-12-01T00:00:00Z" || rows[1][8] != "96.0000" || rows[3][12] != "0.1250" || rows[2][15] != "1" {
		t.Errorf("csv = %v", rows)
	}
}

func TestHoursText(t *testing.T) {
	for h, want := range map[float64]string{24: "1d", 168: "7d", 6: "6h", 36: "36h", 1.5: "1.5h"} {
		if got := hoursText(h); got != want {
			t.Errorf("hoursText(%v) = %q, want %q", h, got, want)
		}
	}
}
