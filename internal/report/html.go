package report

import (
	"fmt"
	"html/template"
	"io"
	"math"
	"strings"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
)

// HTML writes the report as one self-contained page: no script, style, font or image is fetched, so it opens
// from a file, an artifact store or an air-gapped bastion alike. Every name in it comes from the cluster and is
// escaped by html/template.
func HTML(w io.Writer, r *analyze.Report) error {
	return htmlPage.Execute(w, newHTMLView(r))
}

// htmlView is the report as the page's template reads it: cells already formatted, the chart already laid out.
type htmlView struct {
	R        *analyze.Report
	Window   string
	Tiles    []htmlTile
	Findings []htmlFinding
	Accepted []htmlFinding
	Chart    *hourChart
	Energy   []string
	DRA      string
	Monthly  string
	Rules    []analyze.RuleWaste
}

type htmlTile struct{ Label, Value, Note string }

type htmlFinding struct {
	analyze.Finding
	Mark, Size, Why string
}

func newHTMLView(r *analyze.Report) htmlView {
	s := r.Summary
	v := htmlView{R: r, Window: fmt.Sprintf("%s window ending %s", windowText(r), r.Window.End.Format("2006-01-02 15:04 MST")),
		Chart: newHourChart(r), Energy: energyLines(r), Monthly: monthly(r), Rules: rulesWorthATable(r), DRA: draLine(r)}
	waste := htmlTile{Label: "Recoverable waste", Value: hours(s.WasteGPUHours) + " GPU-hours", Note: findingCounts(s.Findings)}
	if s.HasPrices() {
		waste.Value, waste.Note = money(s.WasteCost, r.Currency), hours(s.WasteGPUHours)+" GPU-hours · "+findingCounts(s.Findings)
	}
	v.Tiles = append(v.Tiles, waste,
		htmlTile{"Requested", hours(s.RequestedGPUHours) + " GPU-hours", share(s.RequestedGPUHours, s.OfferedGPUHours) + " of the " + hours(s.OfferedGPUHours) + " offered"})
	if s.MeasuredGPUHours > 0 {
		v.Tiles = append(v.Tiles, htmlTile{"GPU activity", pct(s.Activity), "over the " + share(s.MeasuredGPUHours, s.RequestedGPUHours) + " of requested GPU-hours DCGM measured"})
	}
	if s.HasPrices() {
		cost := "no price"
		if s.PricedShare > 0 {
			cost = money(s.Cost, r.Currency)
		}
		v.Tiles = append(v.Tiles, htmlTile{"Cost", cost, money(s.OfferedCost, r.Currency) + " for every allocatable GPU"})
	}
	if s.EnergyKWh > 0 {
		v.Tiles = append(v.Tiles, htmlTile{"Energy", hours(s.EnergyKWh) + " kWh", "power reported for " + pct(s.PoweredShare) + " of GPU-hours"})
	}
	for _, f := range r.Findings {
		hf := htmlFinding{Finding: f, Mark: severityMark(f.Severity), Size: wasteCell(f, r.Currency)}
		v.Findings = append(v.Findings, hf)
	}
	for _, af := range r.Accepted {
		v.Accepted = append(v.Accepted, htmlFinding{Finding: af.Finding, Size: wasteCell(af.Finding, r.Currency), Why: strings.TrimPrefix(acceptedWhy(af), "accepted ")})
	}
	return v
}

// severityMark is a shape for each severity, so it never rests on colour alone.
func severityMark(s analyze.Severity) string {
	switch s {
	case analyze.High:
		return "▲"
	case analyze.Medium:
		return "◆"
	case analyze.Low:
		return "●"
	}
	return "○"
}

// hourChart is the fleet by hour of day laid out as an SVG line chart: requested and active GPUs as lines, the
// GPUs offered as a thin reference line above them.
type hourChart struct {
	W, H                     float64
	Left, Right, Top, Bottom float64
	Ticks                    []chartTick
	XTicks                   []chartTick
	Offered, Requested       string
	Active, ActiveArea       string
	Labels                   []chartLabel
	Points                   []chartPoint
	Sentence                 string
}

type chartTick struct {
	Pos   float64
	Label string
}

type chartLabel struct {
	Y     float64
	Text  string
	Class string
}

// chartPoint is one hour for the hover readout and the table view.
type chartPoint struct {
	Hour                       int     `json:"hour"`
	X                          float64 `json:"x"`
	Offered, Requested, Active string
	YO                         float64 `json:"yo"`
	YR                         float64 `json:"yr"`
	YA                         float64 `json:"ya"`
	Measured                   bool    `json:"measured"`
}

func newHourChart(r *analyze.Report) *hourChart {
	lines := hourLines(r)
	if lines == nil {
		return nil
	}
	c := &hourChart{W: 760, H: 240, Left: 40, Right: 652, Top: 14, Bottom: 204}
	top := 0.0
	for _, h := range r.Hours {
		top = math.Max(top, math.Max(h.OfferedGPUs, h.RequestedGPUs))
	}
	step := niceStep(top / 5)
	steps := math.Max(1, math.Ceil(top/step-1e-9))
	max := step * steps
	x := func(hour int) float64 { return c.Left + float64(hour)/23*(c.Right-c.Left) }
	y := func(v float64) float64 { return c.Bottom - v/max*(c.Bottom-c.Top) }
	for i := 0.0; i <= steps; i++ {
		c.Ticks = append(c.Ticks, chartTick{round1(y(step * i)), trimFloat(step * i)})
	}
	for _, h := range []int{0, 6, 12, 18, 23} {
		c.XTicks = append(c.XTicks, chartTick{round1(x(h)), fmt.Sprintf("%02d:00", h)})
	}
	var offered, requested, active pathBuilder
	var area strings.Builder
	// The wash under the active line is one closed shape for each unbroken run of measured hours.
	prev, areaStart, lastActiveX := -2, 0.0, 0.0
	closeArea := func() {
		if active.open {
			fmt.Fprintf(&area, "L%.1f %.1fL%.1f %.1fZ", lastActiveX, c.Bottom, areaStart, c.Bottom)
		}
		active.open = false
	}
	for _, h := range r.Hours {
		px := x(h.Hour)
		contiguous := h.Hour == prev+1
		offered.add(px, y(h.OfferedGPUs), contiguous)
		requested.add(px, y(h.RequestedGPUs), contiguous)
		p := chartPoint{Hour: h.Hour, X: round1(px), Offered: hours(h.OfferedGPUs), Requested: hours(h.RequestedGPUs), Active: "not measured",
			YO: round1(y(h.OfferedGPUs)), YR: round1(y(h.RequestedGPUs)), Measured: h.Measured}
		if !h.Measured || !contiguous {
			closeArea()
		}
		if h.Measured {
			p.Active, p.YA = hours(h.ActiveGPUs), round1(y(h.ActiveGPUs))
			cmd := "L"
			if !active.open {
				cmd, areaStart = "M", px
			}
			fmt.Fprintf(&area, "%s%.1f %.1f", cmd, px, y(h.ActiveGPUs))
			active.add(px, y(h.ActiveGPUs), true)
			lastActiveX = px
		}
		c.Points = append(c.Points, p)
		prev = h.Hour
	}
	closeArea()
	c.Offered, c.Requested, c.Active, c.ActiveArea = offered.String(), requested.String(), active.String(), area.String()

	// Direct labels at the right end, where the lines stop. One that would sit on another is left to the legend.
	last := r.Hours[len(r.Hours)-1]
	var kept []float64
	place := func(v float64, text, class string, show bool) {
		py := y(v)
		for _, k := range kept {
			if math.Abs(k-py) < 14 {
				show = false
			}
		}
		if show {
			kept = append(kept, py)
			c.Labels = append(c.Labels, chartLabel{round1(py + 4), text, class})
		}
	}
	place(last.ActiveGPUs, "active "+hours(last.ActiveGPUs), "active", last.Measured)
	place(last.RequestedGPUs, "requested "+hours(last.RequestedGPUs), "requested", true)
	place(last.OfferedGPUs, "offered "+hours(last.OfferedGPUs), "offered", true)
	if len(lines) == 5 {
		c.Sentence = lines[4]
	}
	return c
}

// pathBuilder draws a polyline as SVG path data, lifting the pen over hours the window does not reach.
type pathBuilder struct {
	b    strings.Builder
	open bool
}

func (p *pathBuilder) add(x, y float64, contiguous bool) {
	cmd := "L"
	if !contiguous || !p.open {
		cmd = "M"
	}
	fmt.Fprintf(&p.b, "%s%.1f %.1f", cmd, x, y)
	p.open = true
}

func (p *pathBuilder) String() string { return p.b.String() }

// niceStep is the smallest of 1, 2 and 5 times a power of ten that is at least v: the distance between an axis's
// ticks, so that every tick is a short number.
func niceStep(v float64) float64 {
	if v <= 0 {
		return 1
	}
	pow := math.Pow(10, math.Floor(math.Log10(v)))
	for _, m := range []float64{1, 2, 5} {
		if m*pow >= v-1e-9 {
			return m * pow
		}
	}
	return 10 * pow
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }

var htmlPage = template.Must(template.New("report").Funcs(template.FuncMap{
	"hours": hours, "pct": pct, "share": share, "trim": trimFloat, "gpu": gpuCell, "pool": poolCell, "capacity": capacityCell,
	"money":    func(v float64, r *analyze.Report) string { return money(v, r.Currency) },
	"cost":     func(v float64, priced bool, r *analyze.Report) string { return costCell(v, priced, r.Currency) },
	"activity": activityCell, "energy": energyCell, "tokens": tokensCell,
	"perMillion": func(m analyze.ModelCost, r *analyze.Report) string { return perMillion(m, r.Currency) },
	"join":       strings.Join,
	"ruleCost":   func(rw analyze.RuleWaste, r *analyze.Report) string { return ruleCost(rw, r.Currency) },
}).Parse(htmlTemplate))

const htmlTemplate = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>GPU cost report · {{.Window}}</title>
<style>
:root {
  color-scheme: light dark;
  --page: #f9f9f9; --surface: #ffffff; --ink: #191919; --ink-2: #666666;
  --grid: #e7e7e7; --axis: #c2c2c2; --border: rgba(11,11,11,0.10);
  --series-1: #257de0; --series-2: #f47230;
}
@media (prefers-color-scheme: dark) {
  :root {
    --page: #0b0b0b; --surface: #191919; --ink: #efefef; --ink-2: #9c9c9c;
    --grid: #303030; --axis: #474747; --border: rgba(255,255,255,0.10);
    --series-1: #338ced; --series-2: #e76624;
  }
}
* { box-sizing: border-box; }
body { margin: 0; background: var(--page); color: var(--ink); font: 14px/1.5 system-ui, -apple-system, "Segoe UI", sans-serif; }
main { max-width: 1080px; margin: 0 auto; padding: 24px 16px 48px; }
h1 { font-size: 20px; margin: 0 0 2px; }
h2 { font-size: 15px; margin: 0 0 10px; }
.sub, .note, th, .legend, caption { color: var(--ink-2); }
.sub { margin: 0 0 20px; }
section, .tile { background: var(--surface); border: 1px solid var(--border); border-radius: 8px; }
section { padding: 16px; margin: 0 0 16px; overflow-x: auto; }
.tiles { display: grid; grid-template-columns: repeat(auto-fit, minmax(190px, 1fr)); gap: 12px; margin: 0 0 16px; }
.tile { padding: 12px 14px; }
.tile .label { color: var(--ink-2); font-size: 12px; }
.tile .value { font-size: 22px; font-weight: 600; line-height: 1.3; }
.tile .note { font-size: 12px; }
table { border-collapse: collapse; width: 100%; }
th, td { text-align: left; padding: 6px 12px 6px 0; border-bottom: 1px solid var(--grid); vertical-align: top; }
th { font-weight: 500; font-size: 12px; white-space: nowrap; }
td.n, th.n { text-align: right; font-variant-numeric: tabular-nums; white-space: nowrap; }
tr:last-child td { border-bottom: 0; }
code { font: 12px ui-monospace, SFMono-Regular, Menlo, monospace; overflow-wrap: anywhere; }
details { margin: 4px 0 0; }
summary { cursor: pointer; color: var(--ink-2); font-size: 12px; }
ul { margin: 6px 0; padding-left: 18px; }
.sev { white-space: nowrap; }
.chart { position: relative; max-width: 760px; }
svg { display: block; width: 100%; height: auto; }
svg text { fill: var(--ink-2); font-size: 11px; }
.grid { stroke: var(--grid); stroke-width: 1; }
.base { stroke: var(--axis); stroke-width: 1; }
.line { fill: none; stroke-width: 2; stroke-linejoin: round; stroke-linecap: round; }
.requested { stroke: var(--series-1); }
.active { stroke: var(--series-2); }
.offered { stroke: var(--axis); stroke-width: 1; fill: none; }
.area { fill: var(--series-2); opacity: 0.1; }
.dot { stroke: var(--surface); stroke-width: 2; }
.dot.requested { fill: var(--series-1); } .dot.active { fill: var(--series-2); } .dot.offered { fill: var(--axis); }
.cross { stroke: var(--axis); stroke-width: 1; }
.hover { display: none; }
.legend { display: flex; gap: 16px; flex-wrap: wrap; font-size: 12px; margin: 0 0 6px; }
.key { display: inline-block; width: 14px; height: 0; border-top: 2px solid; vertical-align: middle; margin-right: 6px; }
.key.requested { border-color: var(--series-1); } .key.active { border-color: var(--series-2); } .key.offered { border-color: var(--axis); border-top-width: 1px; }
.tip { position: absolute; top: 8px; display: none; pointer-events: none; background: var(--surface); border: 1px solid var(--border);
  border-radius: 6px; padding: 6px 10px; font-size: 12px; box-shadow: 0 2px 8px rgba(0,0,0,0.12); white-space: nowrap; }
.tip b { font-weight: 600; font-variant-numeric: tabular-nums; }
.tip .row { display: flex; align-items: center; gap: 6px; }
.tip .name { color: var(--ink-2); }
footer { color: var(--ink-2); font-size: 12px; }
</style>
</head>
<body>
<main>
<h1>GPU cost report</h1>
<p class="sub">{{.Window}} · {{.R.Source}}</p>

<div class="tiles">
{{- range .Tiles}}
<div class="tile"><div class="label">{{.Label}}</div><div class="value">{{.Value}}</div><div class="note">{{.Note}}</div></div>
{{- end}}
</div>
{{- if or .Monthly .Energy .DRA (gt .R.Summary.IdleGPUHours 0.0) .Accepted}}
<section>
<ul>
{{- if .Monthly}}<li>Waste {{.Monthly}}</li>{{end}}
{{- range .Energy}}<li>{{.}}</li>{{end}}
{{- if .DRA}}<li>{{.DRA}}</li>{{end}}
{{- if gt .R.Summary.IdleGPUHours 0.0}}<li>Idle time in serving pods: {{hours .R.Summary.IdleGPUHours}} GPU-hours (advice: only scaling to zero or sharing recovers it)</li>{{end}}
{{- if .Accepted}}<li>Accepted findings, in no total above: {{len .Accepted}}{{if gt .R.Summary.AcceptedGPUHours 0.0}} · {{hours .R.Summary.AcceptedGPUHours}} GPU-hours{{end}}</li>{{end}}
</ul>
</section>
{{- end}}

{{- with .Rules}}
<section>
<h2>Waste by rule</h2>
<table>
<thead><tr><th>Rule</th><th>What</th><th class="n">Findings</th><th class="n">GPU-hours</th><th class="n">Cost</th></tr></thead>
<tbody>
{{- range .}}
<tr><td>{{.Rule}}</td><td>{{.Title}}</td><td class="n">{{.Findings}}</td><td class="n">{{hours .WasteGPUHours}}</td><td class="n">{{ruleCost . $.R}}</td></tr>
{{- end}}
</tbody>
</table>
</section>
{{- end}}

<section>
<h2>Findings</h2>
{{- if .Findings}}
<table>
<thead><tr><th>Severity</th><th>Rule</th><th>Finding</th><th class="n">Waste</th></tr></thead>
<tbody>
{{- range .Findings}}
<tr>
<td class="sev">{{.Mark}} {{.Severity}}</td>
<td>{{.Rule}}</td>
<td>{{.Title}}<br><code>{{.Target}}</code>
<details><summary>Evidence and fix</summary><ul>{{range .Evidence}}<li>{{.}}</li>{{end}}</ul><p>{{.Recommendation}}</p></details></td>
<td class="n">{{.Size}}</td>
</tr>
{{- end}}
</tbody>
</table>
{{- else}}
<p>None. Nothing held GPUs it did not use, by the thresholds in force.</p>
{{- end}}
</section>
{{- with .Chart}}

<section>
<h2>GPUs by hour of day (UTC)</h2>
<div class="legend"><span><i class="key requested"></i>requested</span><span><i class="key active"></i>active (requested × activity)</span><span><i class="key offered"></i>offered</span></div>
<div class="chart" id="hours">
<svg viewBox="0 0 {{.W}} {{.H}}" role="img" tabindex="0" aria-label="GPUs offered, requested and active by hour of day. {{.Sentence}}">
{{- range .Ticks}}
<line class="grid" x1="{{$.Chart.Left}}" x2="{{$.Chart.Right}}" y1="{{.Pos}}" y2="{{.Pos}}"/><text x="{{$.Chart.Left}}" dx="-6" y="{{.Pos}}" dy="4" text-anchor="end">{{.Label}}</text>
{{- end}}
<line class="base" x1="{{.Left}}" x2="{{.Right}}" y1="{{.Bottom}}" y2="{{.Bottom}}"/>
{{- range .XTicks}}
<text x="{{.Pos}}" y="{{$.Chart.Bottom}}" dy="16" text-anchor="middle">{{.Label}}</text>
{{- end}}
<path class="area" d="{{.ActiveArea}}"/>
<path class="offered" d="{{.Offered}}"/>
<path class="line requested" d="{{.Requested}}"/>
<path class="line active" d="{{.Active}}"/>
{{- range .Labels}}
<text x="{{$.Chart.Right}}" dx="8" y="{{.Y}}">{{.Text}}</text>
{{- end}}
<g class="hover"><line class="cross" y1="{{.Top}}" y2="{{.Bottom}}"/><circle class="dot offered" r="4"/><circle class="dot requested" r="4"/><circle class="dot active" r="4"/></g>
</svg>
<div class="tip" role="status"></div>
</div>
<p class="note">{{.Sentence}}</p>
<details><summary>Table view</summary>
<table><thead><tr><th>Hour (UTC)</th><th class="n">Offered GPUs</th><th class="n">Requested GPUs</th><th class="n">Active GPUs</th></tr></thead>
<tbody>{{range .Points}}<tr><td>{{printf "%02d:00" .Hour}}</td><td class="n">{{.Offered}}</td><td class="n">{{.Requested}}</td><td class="n">{{.Active}}</td></tr>{{end}}</tbody></table>
</details>
<script>
(function () {
  var points = {{.Points}}, root = document.getElementById("hours"), svg = root.querySelector("svg");
  var hover = svg.querySelector(".hover"), cross = hover.querySelector("line"), tip = root.querySelector(".tip");
  var dots = { YO: hover.querySelector(".offered"), YR: hover.querySelector(".requested"), YA: hover.querySelector(".active") };
  var at = -1;
  function row(cls, value, name) {
    var r = document.createElement("div"), k = document.createElement("i"), b = document.createElement("b"), n = document.createElement("span");
    r.className = "row"; k.className = "key " + cls; b.textContent = value; n.className = "name"; n.textContent = name;
    r.appendChild(k); r.appendChild(b); r.appendChild(n); return r;
  }
  function show(i) {
    if (i < 0 || i >= points.length) { return; }
    at = i;
    var p = points[i], scale = svg.getBoundingClientRect().width / {{.W}};
    hover.style.display = "block";
    cross.setAttribute("x1", p.x); cross.setAttribute("x2", p.x);
    dots.YO.setAttribute("cx", p.x); dots.YO.setAttribute("cy", p.yo);
    dots.YR.setAttribute("cx", p.x); dots.YR.setAttribute("cy", p.yr);
    dots.YA.setAttribute("cx", p.x); dots.YA.setAttribute("cy", p.ya);
    dots.YA.style.display = p.measured ? "" : "none";
    tip.textContent = "";
    var head = document.createElement("div"); head.className = "name";
    head.textContent = ("0" + p.hour).slice(-2) + ":00 UTC"; tip.appendChild(head);
    tip.appendChild(row("offered", p.Offered, "offered"));
    tip.appendChild(row("requested", p.Requested, "requested"));
    tip.appendChild(row("active", p.Active, "active"));
    tip.style.display = "block";
    var left = p.x * scale + 12;
    if (left + tip.offsetWidth > root.clientWidth) { left = p.x * scale - tip.offsetWidth - 12; }
    tip.style.left = Math.max(0, left) + "px";
  }
  function hide() { hover.style.display = "none"; tip.style.display = "none"; at = -1; }
  svg.addEventListener("pointermove", function (e) {
    var box = svg.getBoundingClientRect(), x = (e.clientX - box.left) * {{.W}} / box.width, best = 0;
    for (var i = 1; i < points.length; i++) { if (Math.abs(points[i].x - x) < Math.abs(points[best].x - x)) { best = i; } }
    show(best);
  });
  svg.addEventListener("pointerleave", hide);
  svg.addEventListener("focus", function () { show(at < 0 ? 0 : at); });
  svg.addEventListener("blur", hide);
  svg.addEventListener("keydown", function (e) {
    if (e.key === "ArrowRight") { show(Math.min(points.length - 1, at + 1)); e.preventDefault(); }
    if (e.key === "ArrowLeft") { show(Math.max(0, at - 1)); e.preventDefault(); }
  });
})();
</script>
</section>
{{- end}}
{{- if gt (len .R.GPUModels) 1}}

<section>
<h2>GPU models</h2>
<table>
<thead><tr><th>GPU</th><th class="n">Nodes</th><th class="n">GPUs</th><th class="n">Offered</th><th class="n">Requested</th><th class="n">Activity</th><th class="n">Cost</th><th class="n">Waste GPU-hours</th></tr></thead>
<tbody>
{{- range .R.GPUModels}}
<tr><td>{{gpu .GPU}}</td><td class="n">{{.Nodes}}</td><td class="n">{{trim .GPUs}}</td><td class="n">{{hours .OfferedGPUHours}}</td><td class="n">{{hours .RequestedGPUHours}} ({{share .RequestedGPUHours .OfferedGPUHours}})</td><td class="n">{{activity .Activity .Measured}}</td><td class="n">{{cost .Cost .Priced $.R}}</td><td class="n">{{hours .WasteGPUHours}}</td></tr>
{{- end}}
</tbody>
</table>
</section>
{{- end}}
{{- if .R.Pools}}

<section>
<h2>Node pools</h2>
<table>
<thead><tr><th>Pool</th><th>Capacity</th><th>GPU</th><th class="n">Nodes</th><th class="n">GPUs</th><th class="n">Offered</th><th class="n">Requested</th><th class="n">Activity</th><th class="n">Cost</th><th class="n">Waste GPU-hours</th></tr></thead>
<tbody>
{{- range .R.Pools}}
<tr><td>{{pool .Pool}}</td><td>{{capacity .Capacity}}</td><td>{{gpu .GPU}}</td><td class="n">{{.Nodes}}</td><td class="n">{{trim .GPUs}}</td><td class="n">{{hours .OfferedGPUHours}}</td><td class="n">{{hours .RequestedGPUHours}} ({{share .RequestedGPUHours .OfferedGPUHours}})</td><td class="n">{{activity .Activity .Measured}}</td><td class="n">{{cost .Cost .Priced $.R}}</td><td class="n">{{hours .WasteGPUHours}}</td></tr>
{{- end}}
</tbody>
</table>
</section>
{{- end}}
{{- if gt (len .R.Nodes) 1}}

<section>
<h2>Nodes</h2>
<table>
<thead><tr><th>Node</th><th>GPU</th><th class="n">GPUs</th><th class="n">Pods</th><th class="n">Offered</th><th class="n">Requested</th><th class="n">Activity</th><th class="n">Cost</th><th class="n">Waste GPU-hours</th></tr></thead>
<tbody>
{{- range .R.Nodes}}
<tr><td>{{.Node}}</td><td>{{gpu .GPU}}</td><td class="n">{{trim .GPUs}}</td><td class="n">{{.Pods}}</td><td class="n">{{hours .OfferedGPUHours}}</td><td class="n">{{hours .RequestedGPUHours}} ({{share .RequestedGPUHours .OfferedGPUHours}})</td><td class="n">{{activity .Activity .Measured}}</td><td class="n">{{cost .Cost .Priced $.R}}</td><td class="n">{{hours .WasteGPUHours}}</td></tr>
{{- end}}
</tbody>
</table>
</section>
{{- end}}
{{- if .R.Models}}

<section>
<h2>Models</h2>
<table>
<thead><tr><th>Model</th><th>Workload</th><th class="n">Replicas</th><th class="n">GPU-hours</th><th class="n">Cost</th><th class="n">kWh</th><th class="n">Activity</th><th class="n">Busy</th><th class="n">Output tokens</th><th class="n">Per 1M tokens</th></tr></thead>
<tbody>
{{- range .R.Models}}
<tr><td><code>{{.Model}}</code></td><td>{{.Namespace}}/{{.Workload}}</td><td class="n">{{printf "%.1f (max %d)" .Replicas .MaxReplicas}}</td><td class="n">{{hours .GPUHours}}</td><td class="n">{{cost .Cost .Priced $.R}}</td><td class="n">{{energy .EnergyKWh}}</td><td class="n">{{activity .Activity .Measured}}</td><td class="n">{{pct .BusyShare}}</td><td class="n">{{tokens .}}</td><td class="n">{{perMillion . $.R}}</td></tr>
{{- end}}
</tbody>
</table>
</section>
{{- end}}
{{- if gt (len .R.Namespaces) 1}}

<section>
<h2>Namespaces</h2>
<table>
<thead><tr><th>Namespace</th><th class="n">Pods</th><th class="n">GPU-hours</th><th class="n">Cost</th><th class="n">kWh</th><th class="n">Activity</th><th class="n">Waste GPU-hours</th></tr></thead>
<tbody>
{{- range .R.Namespaces}}
<tr><td>{{.Namespace}}</td><td class="n">{{.Pods}}</td><td class="n">{{hours .GPUHours}}</td><td class="n">{{cost .Cost .Priced $.R}}</td><td class="n">{{energy .EnergyKWh}}</td><td class="n">{{activity .Activity .Measured}}</td><td class="n">{{hours .WasteGPUHours}}</td></tr>
{{- end}}
</tbody>
</table>
</section>
{{- end}}
{{- if .R.Workloads}}

<section>
<h2>Workloads by GPU-hours</h2>
<table>
<thead><tr><th>Workload</th><th class="n">Pods</th><th class="n">GPU-hours</th><th class="n">Cost</th><th class="n">kWh</th><th class="n">Activity</th><th class="n">Waste GPU-hours</th></tr></thead>
<tbody>
{{- range .R.Workloads}}
<tr><td>{{.Namespace}}/{{.Kind}}/{{.Name}}</td><td class="n">{{.Pods}}</td><td class="n">{{hours .GPUHours}}</td><td class="n">{{cost .Cost .Priced $.R}}</td><td class="n">{{energy .EnergyKWh}}</td><td class="n">{{activity .Activity .Measured}}</td><td class="n">{{hours .WasteGPUHours}}</td></tr>
{{- end}}
</tbody>
</table>
</section>
{{- end}}
{{- if or .Accepted .R.AcceptNotes}}

<section>
<h2>Accepted findings</h2>
{{- if .Accepted}}
<table>
<thead><tr><th>Rule</th><th>Finding</th><th class="n">Waste</th><th>Accepted</th></tr></thead>
<tbody>
{{- range .Accepted}}
<tr><td>{{.Rule}}</td><td>{{.Title}}<br><code>{{.Target}}</code></td><td class="n">{{.Size}}</td><td>{{.Why}}</td></tr>
{{- end}}
</tbody>
</table>
{{- end}}
{{- if .R.AcceptNotes}}<ul>{{range .R.AcceptNotes}}<li>{{.}}</li>{{end}}</ul>{{end}}
</section>
{{- end}}
{{- if .R.BlindSpots}}

<section>
<h2>Blind spots: what gpucost could not see</h2>
<ul>
{{- range .R.BlindSpots}}
<li><strong>{{.Code}} {{.Title}}</strong>{{if gt .GPUHours 0.0}} · {{hours .GPUHours}} GPU-hours ({{pct .Share}}){{end}}: {{.Detail}}</li>
{{- end}}
</ul>
</section>
{{- end}}

<footer>{{.R.Tool}} · generated {{.R.Generated.Format "2006-01-02 15:04 MST"}} · thresholds: idle under {{pct .R.Thresholds.IdleActivity}} activity at the 95th percentile, replicas sized to {{pct .R.Thresholds.KVTarget}} KV cache use{{if .R.SkippedRules}} · rules turned off: {{join .R.SkippedRules ", "}}{{end}}</footer>
</main>
</body>
</html>
`
