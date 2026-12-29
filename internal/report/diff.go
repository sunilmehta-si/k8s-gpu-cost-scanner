package report

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/diff"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
)

// DiffSchema names the JSON comparison's format, kept apart from the report's own.
const DiffSchema = "gpucost.diff/v1"

// DiffJSON writes the comparison as indented JSON.
func DiffJSON(w io.Writer, d *diff.Result) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(struct {
		Schema string `json:"schema"`
		*diff.Result
	}{DiffSchema, d})
}

// DiffText writes the comparison for a terminal.
func DiffText(w io.Writer, d *diff.Result) error {
	b := &errWriter{w: w}
	b.printf("gpucost diff · %s → %s\n\n", sideText(d.Before.Window), sideText(d.After.Window))
	for _, row := range diffSummary(d) {
		b.printf("  %-18s %s\n", row[0], row[1])
	}

	section := func(title string, fs []analyze.Finding) {
		if len(fs) == 0 {
			return
		}
		b.printf("\n%s (%d)\n", title, len(fs))
		for _, f := range fs {
			b.printf("  %-6s %s %s · %s%s\n", strings.ToUpper(string(f.Severity)), f.Rule, f.Title, f.Target, findingSize(f, d))
		}
	}
	section("New", d.New)
	section("Resolved", d.Resolved)
	if len(d.Accepted) > 0 {
		b.printf("\nAccepted since, not resolved (%d)\n", len(d.Accepted))
		for _, af := range d.Accepted {
			b.printf("  %-6s %s %s · %s%s · %s\n", strings.ToUpper(string(af.Severity)), af.Rule, af.Title, af.Target, findingSize(af.Finding, d), acceptedWhy(af))
		}
	}
	if len(d.Changed) > 0 {
		b.printf("\nChanged (%d)\n", len(d.Changed))
		for _, c := range d.Changed {
			b.printf("  %-6s %s %s · %s · %s\n", strings.ToUpper(string(c.Severity)), c.Rule, c.Title, c.Target, changeSize(c, d))
		}
	}
	switch {
	case len(d.New)+len(d.Resolved)+len(d.Changed)+len(d.Accepted) == 0 && d.Unchanged == 0:
		b.printf("\nNeither report has a finding.\n")
	case len(d.New)+len(d.Resolved)+len(d.Changed)+len(d.Accepted) == 0:
		b.printf("\nThe same %s in both reports, none changed.\n", plural(d.Unchanged, "finding"))
	case d.Unchanged > 0:
		b.printf("\n%s unchanged.\n", plural(d.Unchanged, "finding"))
	}

	if len(d.Models) > 0 {
		b.printf("\nModels\n")
		tw := tabwriter.NewWriter(b, 0, 4, 2, ' ', 0)
		fmt.Fprintf(tw, "  MODEL\tWORKLOAD\tGPU-HOURS\tCOST\tPER 1M TOKENS\n")
		for _, m := range d.Models {
			fmt.Fprintf(tw, "  %s\t%s/%s\t%s\t%s\t%s\n", truncate(m.Model, 40), m.Namespace, truncate(m.Workload, 36),
				modelHours(m), modelCost(m, d), modelPerMillion(m, d))
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	if len(d.Notes) > 0 {
		b.printf("\nNotes\n")
		for _, n := range d.Notes {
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

// DiffMarkdown writes the comparison as GitHub-flavoured Markdown, for a pull request comment or a job summary.
func DiffMarkdown(w io.Writer, d *diff.Result) error {
	b := &errWriter{w: w}
	b.printf("## gpucost diff\n\n%s → %s\n\n", sideText(d.Before.Window), sideText(d.After.Window))
	b.printf("| | Before → after |\n|---|---|\n")
	for _, row := range diffSummary(d) {
		b.printf("| %s | %s |\n", row[0], row[1])
	}
	b.printf("| Findings | %d new · %d resolved · %d changed · %d unchanged |\n\n", len(d.New), len(d.Resolved), len(d.Changed), d.Unchanged)

	section := func(title string, fs []analyze.Finding) {
		if len(fs) == 0 {
			return
		}
		b.printf("### %s\n\n| Severity | Rule | Finding | Target | Waste |\n|---|---|---|---|---|\n", title)
		for _, f := range fs {
			b.printf("| %s | %s | %s | `%s` | %s |\n", f.Severity, f.Rule, plainCell(f.Title), cell(f.Target), diffWasteCell(f, d))
		}
		b.printf("\n")
	}
	section("New", d.New)
	section("Resolved", d.Resolved)
	if len(d.Accepted) > 0 {
		b.printf("### Accepted since, not resolved\n\n| Severity | Rule | Finding | Target | Waste | Accepted |\n|---|---|---|---|---|---|\n")
		for _, af := range d.Accepted {
			b.printf("| %s | %s | %s | `%s` | %s | %s |\n", af.Severity, af.Rule, plainCell(af.Title), cell(af.Target), diffWasteCell(af.Finding, d),
				plainCell(strings.TrimPrefix(acceptedWhy(af), "accepted ")))
		}
		b.printf("\n")
	}
	if len(d.Changed) > 0 {
		b.printf("### Changed\n\n| Severity | Rule | Finding | Target | Before → after |\n|---|---|---|---|---|\n")
		for _, c := range d.Changed {
			b.printf("| %s | %s | %s | `%s` | %s |\n", c.Severity, c.Rule, plainCell(c.Title), cell(c.Target), changeSize(c, d))
		}
		b.printf("\n")
	}
	if len(d.Models) > 0 {
		b.printf("### Models\n\n| Model | Workload | GPU-hours | Cost | Per 1M tokens |\n|---|---|---|---|---|\n")
		for _, m := range d.Models {
			b.printf("| `%s` | %s/%s | %s | %s | %s |\n", cell(m.Model), plainCell(m.Namespace), plainCell(m.Workload), modelHours(m), modelCost(m, d), modelPerMillion(m, d))
		}
		b.printf("\n")
	}
	for _, n := range d.Notes {
		b.printf("> %s\n\n", plain(n))
	}
	return b.err
}

// sideText names one report by its window.
func sideText(w snapshot.Window) string {
	return fmt.Sprintf("%s window ending %s", w.LengthText(), w.End.Format("2006-01-02 15:04 MST"))
}

// diffSummary is the fleet-wide rows both formats print: a label and its before and after.
func diffSummary(d *diff.Result) [][2]string {
	waste := fmt.Sprintf("%s → %s GPU-hours (%s)", hours(d.WasteGPUHours.Before), hours(d.WasteGPUHours.After), signed(d.WasteGPUHours.Delta, hours))
	requested := fmt.Sprintf("%s → %s GPU-hours (%s)", hours(d.RequestedGPUHours.Before), hours(d.RequestedGPUHours.After), signed(d.RequestedGPUHours.Delta, hours))
	if d.Priced {
		m := func(v float64) string { return money(v, d.Currency) }
		waste = fmt.Sprintf("%s → %s (%s) · %s", m(d.WasteCost.Before), m(d.WasteCost.After), signed(d.WasteCost.Delta, m), waste)
		requested += fmt.Sprintf(" · cost %s → %s (%s)", m(d.Cost.Before), m(d.Cost.After), signed(d.Cost.Delta, m))
	}
	rows := [][2]string{{"Recoverable waste", waste}, {"Requested GPUs", requested}}
	if d.Activity.Before > 0 || d.Activity.After > 0 {
		rows = append(rows, [2]string{"GPU activity", fmt.Sprintf("%s → %s (%s points)", pct(d.Activity.Before), pct(d.Activity.After),
			signed(d.Activity.Delta*100, func(v float64) string { return grouped(v, 1) }))})
	}
	if d.EnergyKWh.Before > 0 && d.EnergyKWh.After > 0 {
		rows = append(rows, [2]string{"Energy", fmt.Sprintf("%s → %s kWh (%s)", hours(d.EnergyKWh.Before), hours(d.EnergyKWh.After), signed(d.EnergyKWh.Delta, hours))})
	}
	return rows
}

// signed formats a change with its sign: +12.0, -3.5, and 0.0 without one.
func signed(v float64, format func(float64) string) string {
	s := format(v)
	if v > 0 && strings.Trim(s, "0.,$ ") != "" && !strings.HasPrefix(s, "-") {
		return "+" + s
	}
	return s
}

// findingSize is a new or resolved finding's waste, as a suffix to its line.
func findingSize(f analyze.Finding, d *diff.Result) string {
	switch {
	case f.WasteGPUHours > 0 && f.Priced && d.Priced:
		return fmt.Sprintf(" · %s GPU-hours · %s", hours(f.WasteGPUHours), money(f.WasteCost, d.Currency))
	case f.WasteGPUHours > 0:
		return fmt.Sprintf(" · %s GPU-hours", hours(f.WasteGPUHours))
	case f.IdleGPUHours > 0:
		return fmt.Sprintf(" · %s idle GPU-hours", hours(f.IdleGPUHours))
	case f.BusyGPUHours > 0:
		return fmt.Sprintf(" · %s GPU-hours in use", hours(f.BusyGPUHours))
	}
	return ""
}

// diffWasteCell is wasteCell for a comparison, which has costs only when both reports do.
func diffWasteCell(f analyze.Finding, d *diff.Result) string {
	f.Priced = f.Priced && d.Priced
	return wasteCell(f, d.Currency)
}

// changeSize is how a finding both reports have moved.
func changeSize(c diff.FindingChange, d *diff.Result) string {
	var parts []string
	switch {
	case c.WasteGPUHours.Before > 0 || c.WasteGPUHours.After > 0:
		parts = append(parts, fmt.Sprintf("%s → %s GPU-hours (%s)", hours(c.WasteGPUHours.Before), hours(c.WasteGPUHours.After), signed(c.WasteGPUHours.Delta, hours)))
		if d.Priced && c.Priced {
			parts = append(parts, signed(c.WasteCost.Delta, func(v float64) string { return money(v, d.Currency) }))
		}
	case c.IdleGPUHours.Before > 0 || c.IdleGPUHours.After > 0:
		parts = append(parts, fmt.Sprintf("%s → %s idle GPU-hours (%s)", hours(c.IdleGPUHours.Before), hours(c.IdleGPUHours.After), signed(c.IdleGPUHours.Delta, hours)))
	case c.BusyGPUHours.Before > 0 || c.BusyGPUHours.After > 0:
		parts = append(parts, fmt.Sprintf("%s → %s GPU-hours in use (%s)", hours(c.BusyGPUHours.Before), hours(c.BusyGPUHours.After), signed(c.BusyGPUHours.Delta, hours)))
	}
	if c.Was != "" {
		parts = append(parts, "was "+string(c.Was))
	}
	return strings.Join(parts, " · ")
}

func modelHours(m diff.ModelChange) string {
	switch m.Status {
	case "new":
		return hours(m.GPUHours.After) + " (new)"
	case "gone":
		return hours(m.GPUHours.Before) + " (gone)"
	}
	return fmt.Sprintf("%s → %s", hours(m.GPUHours.Before), hours(m.GPUHours.After))
}

func modelCost(m diff.ModelChange, d *diff.Result) string {
	if !d.Priced || !m.Priced {
		return "unpriced"
	}
	switch m.Status {
	case "new":
		return money(m.Cost.After, d.Currency)
	case "gone":
		return money(m.Cost.Before, d.Currency)
	}
	return fmt.Sprintf("%s → %s", money(m.Cost.Before, d.Currency), money(m.Cost.After, d.Currency))
}

// modelPerMillion is a model's per-million-token figure in both reports, in the unit the comparison chose.
func modelPerMillion(m diff.ModelChange, d *diff.Result) string {
	if m.Unit == "" {
		return "n/a"
	}
	format := func(v float64) string { return money(v, d.Currency) }
	if strings.HasPrefix(m.Unit, "GPU-hours") {
		format = func(v float64) string { return fmt.Sprintf("%.2f GPU-h", v) }
	}
	out := fmt.Sprintf("%s → %s", format(m.PerMillion.Before), format(m.PerMillion.After))
	if strings.Contains(m.Unit, "input") {
		out += " input"
	}
	return out
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}
