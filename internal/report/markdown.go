package report

import (
	"fmt"
	"io"
	"strings"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
)

// Markdown writes the report as GitHub-flavored Markdown, for a pull request comment, a wiki page or a CI job
// summary.
func Markdown(w io.Writer, r *analyze.Report) error {
	b := &errWriter{w: w}
	s := r.Summary
	b.printf("## GPU cost report\n\n")
	b.printf("%s window ending %s, from `%s`.\n\n", windowText(r), r.Window.End.Format("2006-01-02 15:04 MST"), cell(r.Source))

	b.printf("| | |\n|---|---|\n")
	b.printf("| GPU-hours offered / requested | %s / %s (%s) |\n", hours(s.OfferedGPUHours), hours(s.RequestedGPUHours), share(s.RequestedGPUHours, s.OfferedGPUHours))
	if line := draLine(r); line != "" {
		b.printf("| Dynamic Resource Allocation | %s |\n", plainCell(strings.TrimPrefix(line, "Dynamic Resource Allocation: ")))
	}
	if s.MeasuredGPUHours > 0 {
		b.printf("| GPU activity | %s |\n", pct(s.Activity))
	}
	if s.PricedShare > 0 {
		b.printf("| Cost of requested GPUs | %s (%s priced) |\n", money(s.Cost, r.Currency), pct(s.PricedShare))
	} else if s.HasPrices() {
		b.printf("| Cost of requested GPUs | no price |\n")
	}
	if s.HasPrices() {
		b.printf("| **Recoverable waste** | **%s** · %s GPU-hours |\n", money(s.WasteCost, r.Currency), hours(s.WasteGPUHours))
	} else {
		b.printf("| **Recoverable waste** | **%s GPU-hours** (no prices) |\n", hours(s.WasteGPUHours))
	}
	if line := monthly(r); line != "" {
		b.printf("| | %s |\n", line)
	}
	if s.EnergyKWh > 0 {
		b.printf("| Energy drawn by requested GPUs | %s kWh (power reported for %s of GPU-hours) |\n", hours(s.EnergyKWh), pct(s.PoweredShare))
		for _, line := range energyLines(r) {
			b.printf("| | %s |\n", line)
		}
	}
	if s.IdleGPUHours > 0 {
		b.printf("| Idle time in serving pods | %s GPU-hours (advice) |\n", hours(s.IdleGPUHours))
	}
	if len(r.Accepted) > 0 {
		b.printf("| Accepted, in no total above | %s |\n", acceptedTotal(r))
	}
	b.printf("| Findings | %s |\n\n", findingCounts(s.Findings))

	if rules := rulesWorthATable(r); len(rules) > 0 {
		b.printf("### Waste by rule\n\n| Rule | What | Findings | GPU-hours | Cost |\n|---|---|---|---|---|\n")
		for _, rw := range rules {
			b.printf("| %s | %s | %d | %s | %s |\n", rw.Rule, plainCell(rw.Title), rw.Findings, hours(rw.WasteGPUHours), ruleCost(rw, r.Currency))
		}
		b.printf("\n")
	}

	if len(r.Findings) > 0 {
		b.printf("### Findings\n\n")
		b.printf("| Severity | Rule | Finding | Target | Waste |\n|---|---|---|---|---|\n")
		for _, f := range r.Findings {
			b.printf("| %s | %s | %s | `%s` | %s |\n", f.Severity, f.Rule, plainCell(f.Title), cell(f.Target), wasteCell(f, r.Currency))
		}
		b.printf("\n")
		for _, f := range r.Findings {
			b.printf("<details><summary>%s %s: <code>%s</code></summary>\n\n", f.Rule, html(f.Title), html(f.Target))
			for _, e := range f.Evidence {
				b.printf("- %s\n", plain(e))
			}
			b.printf("\n**Fix:** %s\n\n</details>\n\n", plain(f.Recommendation))
		}
	}

	if len(r.Models) > 0 {
		b.printf("### Models\n\n")
		b.printf("| Model | Workload | Replicas | GPU-hours | Cost | kWh | Activity | Busy | Output tokens | Per 1M tokens |\n")
		b.printf("|---|---|---|---|---|---|---|---|---|---|\n")
		for _, m := range r.Models {
			b.printf("| `%s` | %s/%s | %.1f (max %d) | %s | %s | %s | %s | %s | %s | %s |\n", cell(m.Model), plainCell(m.Namespace), plainCell(m.Workload),
				m.Replicas, m.MaxReplicas, hours(m.GPUHours), costCell(m.Cost, m.Priced, r.Currency), energyCell(m.EnergyKWh),
				activityCell(m.Activity, m.Measured), pct(m.BusyShare), tokensCell(m), perMillion(m, r.Currency))
		}
		b.printf("\n")
	}

	if len(r.Namespaces) > 1 {
		b.printf("### Namespaces\n\n| Namespace | Pods | GPU-hours | Cost | kWh | Activity | Waste |\n|---|---|---|---|---|---|---|\n")
		for _, ns := range r.Namespaces {
			b.printf("| %s | %d | %s | %s | %s | %s | %s GPU-h |\n", plainCell(ns.Namespace), ns.Pods, hours(ns.GPUHours),
				costCell(ns.Cost, ns.Priced, r.Currency), energyCell(ns.EnergyKWh), activityCell(ns.Activity, ns.Measured), hours(ns.WasteGPUHours))
		}
		b.printf("\n")
	}

	if len(r.GPUModels) > 1 {
		b.printf("### GPU models\n\n| GPU | Nodes | GPUs | Offered | Requested | Activity | Cost | Waste |\n|---|---|---|---|---|---|---|---|\n")
		for _, m := range r.GPUModels {
			b.printf("| %s | %d | %s | %s | %s (%s) | %s | %s | %s GPU-h |\n", plainCell(gpuCell(m.GPU)), m.Nodes, trimFloat(m.GPUs),
				hours(m.OfferedGPUHours), hours(m.RequestedGPUHours), share(m.RequestedGPUHours, m.OfferedGPUHours),
				activityCell(m.Activity, m.Measured), costCell(m.Cost, m.Priced, r.Currency), hours(m.WasteGPUHours))
		}
		b.printf("\n")
	}

	if len(r.Pools) > 0 {
		b.printf("### Node pools\n\n| Pool | Capacity | GPU | Nodes | GPUs | Offered | Requested | Activity | Cost | Waste |\n|---|---|---|---|---|---|---|---|---|---|\n")
		for _, p := range r.Pools {
			b.printf("| %s | %s | %s | %d | %s | %s | %s (%s) | %s | %s | %s GPU-h |\n", plainCell(poolCell(p.Pool)), plainCell(capacityCell(p.Capacity)), plainCell(gpuCell(p.GPU)), p.Nodes,
				trimFloat(p.GPUs), hours(p.OfferedGPUHours), hours(p.RequestedGPUHours), share(p.RequestedGPUHours, p.OfferedGPUHours),
				activityCell(p.Activity, p.Measured), costCell(p.Cost, p.Priced, r.Currency), hours(p.WasteGPUHours))
		}
		b.printf("\n")
	}

	if len(r.Nodes) > 1 {
		b.printf("### Nodes\n\n| Node | GPU | GPUs | Pods | Offered | Requested | Activity | Cost | Waste |\n|---|---|---|---|---|---|---|---|---|\n")
		for _, n := range r.Nodes {
			b.printf("| %s | %s | %s | %d | %s | %s (%s) | %s | %s | %s GPU-h |\n", plainCell(n.Node), plainCell(gpuCell(n.GPU)), trimFloat(n.GPUs), n.Pods,
				hours(n.OfferedGPUHours), hours(n.RequestedGPUHours), share(n.RequestedGPUHours, n.OfferedGPUHours),
				activityCell(n.Activity, n.Measured), costCell(n.Cost, n.Priced, r.Currency), hours(n.WasteGPUHours))
		}
		b.printf("\n")
	}

	if lines := hourLines(r); len(lines) > 0 {
		b.printf("### GPUs by hour of day (UTC)\n\n```text\n%s\n```\n\n", strings.Join(lines, "\n"))
	}

	if len(r.BlindSpots) > 0 {
		b.printf("### Blind spots\n\n")
		for _, bs := range r.BlindSpots {
			b.printf("- **%s %s**", bs.Code, bs.Title)
			if bs.GPUHours > 0 {
				b.printf(" (%s GPU-hours, %s)", hours(bs.GPUHours), pct(bs.Share))
			}
			b.printf(": %s\n", plain(bs.Detail))
		}
		b.printf("\n")
	}
	if len(r.Accepted) > 0 || len(r.AcceptNotes) > 0 {
		b.printf("### Accepted findings\n\n")
		if len(r.Accepted) > 0 {
			b.printf("| Rule | Finding | Target | Waste | Accepted |\n|---|---|---|---|---|\n")
			for _, af := range r.Accepted {
				b.printf("| %s | %s | `%s` | %s | %s |\n", af.Rule, plainCell(af.Title), cell(af.Target), wasteCell(af.Finding, r.Currency),
					plainCell(strings.TrimPrefix(acceptedWhy(af), "accepted ")))
			}
			b.printf("\n")
		}
		for _, n := range r.AcceptNotes {
			b.printf("- %s\n", plain(n))
		}
		if len(r.AcceptNotes) > 0 {
			b.printf("\n")
		}
	}
	if len(r.SkippedRules) > 0 {
		b.printf("Rules turned off: %s\n\n", strings.Join(r.SkippedRules, ", "))
	}
	b.printf("<sub>%s · thresholds: idle under %s activity at the 95th percentile, replicas sized to %s KV cache use</sub>\n",
		plainCell(r.Tool), pct(r.Thresholds.IdleActivity), pct(r.Thresholds.KVTarget))
	return b.err
}

func wasteCell(f analyze.Finding, currency string) string {
	switch {
	case f.WasteGPUHours > 0 && f.Priced:
		return fmt.Sprintf("%s (%s GPU-h)", money(f.WasteCost, currency), hours(f.WasteGPUHours))
	case f.WasteGPUHours > 0:
		return hours(f.WasteGPUHours) + " GPU-h"
	case f.IdleGPUHours > 0:
		return hours(f.IdleGPUHours) + " idle GPU-h"
	case f.BusyGPUHours > 0:
		return hours(f.BusyGPUHours) + " GPU-h in use, not waste"
	}
	return "advice"
}

// plain makes text that is not gpucost's own, a model's name or a server's error, read as text where Markdown would
// take it for HTML, a link, an image or emphasis. It is not for a code span, which shows its text as it is.
func plain(s string) string {
	s = markdownEscape.Replace(html(s))
	// An underscore inside a word, as in a metric's name, is no emphasis and stays as it is; one at a word's edge may be.
	wordAt := func(i int) bool {
		return i >= 0 && i < len(s) && (s[i] >= '0' && s[i] <= '9' || s[i] >= 'a' && s[i] <= 'z' || s[i] >= 'A' && s[i] <= 'Z' || s[i] >= 0x80)
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '_' && !(wordAt(i-1) && wordAt(i+1)) {
			b.WriteByte('\\')
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

var markdownEscape = strings.NewReplacer(`\`, `\\`, "[", `\[`, "*", `\*`, "`", "\\`", "\n", " ")

// plainCell is plain for a table cell.
func plainCell(s string) string { return cell(plain(s)) }

// cell makes text safe inside a code span of a Markdown table cell.
func cell(s string) string {
	return strings.NewReplacer("|", `\|`, "\n", " ", "`", "'").Replace(s)
}

// html escapes text for HTML, such as the summary line of a details block.
func html(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}
