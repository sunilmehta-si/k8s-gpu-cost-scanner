package report

import (
	"regexp"
	"strings"
	"testing"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
)

func renderHTML(t *testing.T, r *analyze.Report) string {
	t.Helper()
	var b strings.Builder
	if err := HTML(&b, r); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// dayOfHours is a fleet of 8 GPUs with 6 requested, busier in the afternoon.
func dayOfHours() []analyze.HourUse {
	var out []analyze.HourUse
	for h := 0; h < 24; h++ {
		out = append(out, analyze.HourUse{Hour: h, OfferedGPUs: 8, RequestedGPUs: 6, ActiveGPUs: 1 + float64(h)/8, Measured: true})
	}
	return out
}

func TestHTMLHasEveryPartOfTheReport(t *testing.T) {
	r := sampleReport()
	r.Hours = dayOfHours()
	r.Nodes = []analyze.NodeUse{{Node: "gpu-a", GPU: "l4", GPUs: 4, OfferedGPUHours: 96, RequestedGPUHours: 96}, {Node: "gpu-b", GPU: "l4", GPUs: 4, OfferedGPUHours: 96}}
	r.Accepted = []analyze.AcceptedFinding{{Finding: analyze.Finding{Rule: "GPU001", Title: "GPUs held but never used", Target: "research/notebook-1", WasteGPUHours: 24, WasteCost: 96, Priced: true},
		Reason: "thesis deadline", Until: "2027-01-31"}}
	r.Summary.AcceptedGPUHours = 24
	out := renderHTML(t, r)
	for _, want := range []string{
		"<title>GPU cost report · 1d window ending 2026-11-12 10:00 UTC</title>",
		`<div class="label">Recoverable waste</div><div class="value">$672.00</div><div class="note">168.0 GPU-hours · 3 findings (2 high, 1 info)</div>`,
		`<div class="label">GPU activity</div><div class="value">31.0%</div>`,
		`<td class="sev">▲ high</td>`, "<td>GPU004</td>", "<code>node/gpu-b</code>", "<li>75.0% of the node&#39;s GPU time no pod requested</li>",
		"<p>Let the cluster autoscaler remove the node.</p>", `<td class="n">$576.00 (144.0 GPU-h)</td>`,
		`<td class="sev">○ info</td>`, `<td class="n">advice</td>`,
		"<h2>GPUs by hour of day (UTC)</h2>", `<path class="line requested" d="M40.0 `, "<td>23:00</td>",
		"<h2>Nodes</h2>", "<td>gpu-b</td><td>l4</td>",
		"<h2>Models</h2>", "<code>meta-llama/Llama-3.1-8B-Instruct</code>", "$15.61",
		"<h2>Workloads by GPU-hours</h2>", "<td>research/Pod/notebook-0</td>",
		"<h2>Accepted findings</h2>", "<code>research/notebook-1</code>", "until 2027-01-31: thesis deadline",
		"<h2>Blind spots: what gpucost could not see</h2>", "<strong>B001 GPU time without activity data</strong> · 12.0 GPU-hours (5.0%): Run the exporter.",
		"<footer>gpucost test · generated 2026-11-12 10:00 UTC",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

// The page must open from a file on a machine with no network: nothing in it is fetched.
func TestHTMLFetchesNothing(t *testing.T) {
	r := sampleReport()
	r.Hours = dayOfHours()
	out := renderHTML(t, r)
	for _, bad := range []string{"<link", "<img", "<iframe", " src=", " href=", "url(", "@import", "fetch(", "XMLHttpRequest"} {
		if strings.Contains(out, bad) {
			t.Errorf("page has %q", bad)
		}
	}
	// The only address in it is the Prometheus the report names, as text.
	urls := regexp.MustCompile(`https?://[^\s<"']+`).FindAllString(out, -1)
	if len(urls) != 1 || urls[0] != "http://prometheus.monitoring:9090" {
		t.Errorf("addresses in the page: %q", urls)
	}
}

// Names come from the cluster: a namespace or model name is never markup.
func TestHTMLEscapesNamesFromTheCluster(t *testing.T) {
	r := sampleReport()
	r.Hours = dayOfHours()
	evil := `<script>alert(1)</script>`
	r.Findings[1].Target = "research/" + evil
	r.Findings[1].Evidence = []string{evil}
	r.Models[0].Model = `"><img src=x onerror=alert(1)>`
	r.Workloads[0].Name = evil
	r.Source = `http://prom/"onmouseover="x`
	out := renderHTML(t, r)
	if strings.Contains(out, evil) || strings.Contains(out, "<img") || strings.Contains(out, `"onmouseover="`) {
		t.Errorf("a name reached the page unescaped")
	}
	if !strings.Contains(out, "research/&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Errorf("the escaped name is missing")
	}
	// One script: the chart's own.
	if n := strings.Count(out, "<script"); n != 1 {
		t.Errorf("%d script elements", n)
	}
}

func TestHTMLWithoutHoursHasNoChartAndNoScript(t *testing.T) {
	out := renderHTML(t, sampleReport())
	if strings.Contains(out, "<svg") || strings.Contains(out, "<script") || strings.Contains(out, "by hour") {
		t.Errorf("a chart without hours")
	}
	clean := sampleReport()
	clean.Findings, clean.Summary.Findings = nil, nil
	if out := renderHTML(t, clean); !strings.Contains(out, "<p>None. Nothing held GPUs it did not use, by the thresholds in force.</p>") {
		t.Errorf("a clean fleet's page says nothing about findings")
	}
}

func TestHourChart(t *testing.T) {
	r := sampleReport()
	r.Hours = dayOfHours()
	c := newHourChart(r)
	// 8 GPUs at most: ticks every 2 up to 8, the top one at the top of the plot.
	var ticks []string
	for _, tk := range c.Ticks {
		ticks = append(ticks, tk.Label)
	}
	if got := strings.Join(ticks, " "); got != "0 2 4 6 8" || c.Ticks[0].Pos != c.Bottom || c.Ticks[4].Pos != c.Top {
		t.Errorf("ticks = %q (%+v)", got, c.Ticks)
	}
	if len(c.Points) != 24 || c.Points[0].X != c.Left || c.Points[23].X != c.Right || strings.Count(c.Requested, "M") != 1 {
		t.Errorf("points = %+v\nrequested = %s", c.Points, c.Requested)
	}
	// Requested 6 of 8: three quarters of the way up.
	if want := c.Bottom - 0.75*(c.Bottom-c.Top); c.Points[5].YR != want {
		t.Errorf("requested y = %v, want %v", c.Points[5].YR, want)
	}
	// Labels at the right end: active 3.9, requested 6.0, offered 8.0, each clear of the others.
	if len(c.Labels) != 3 || c.Labels[0].Text != "active 3.9" || c.Labels[2].Text != "offered 8.0" {
		t.Errorf("labels = %+v", c.Labels)
	}

	// A window that misses some hours lifts the pen; an hour the exporter did not measure breaks only the active line.
	gap := append([]analyze.HourUse{}, r.Hours[:6]...)
	gap = append(gap, r.Hours[12:]...)
	gap[2].Measured = false
	r.Hours = gap
	c = newHourChart(r)
	if strings.Count(c.Requested, "M") != 2 || strings.Count(c.Active, "M") != 3 || strings.Count(c.ActiveArea, "Z") != 3 {
		t.Errorf("requested = %s\nactive = %s\narea = %s", c.Requested, c.Active, c.ActiveArea)
	}
	if c.Points[2].Active != "not measured" || c.Points[2].Measured {
		t.Errorf("unmeasured point = %+v", c.Points[2])
	}
	// Offered and requested equal at the end: one label, the other left to the legend.
	for i := range r.Hours {
		r.Hours[i].OfferedGPUs = 6
	}
	c = newHourChart(r)
	if len(c.Labels) != 2 || c.Labels[1].Text != "requested 6.0" {
		t.Errorf("labels on coincident lines = %+v", c.Labels)
	}
}

func TestNiceStep(t *testing.T) {
	for _, c := range []struct{ in, want float64 }{{0, 1}, {0.3, 0.5}, {1, 1}, {1.6, 2}, {4.2, 5}, {5, 5}, {7, 10}, {12, 20}, {210, 500}} {
		if got := niceStep(c.in); got != c.want {
			t.Errorf("niceStep(%v) = %v, want %v", c.in, got, c.want)
		}
	}
}
