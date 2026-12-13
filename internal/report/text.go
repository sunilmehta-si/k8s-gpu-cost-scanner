package report

import (
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
)

// TextOptions tune the terminal report.
type TextOptions struct {
	// Width is the line width evidence and advice wrap at. Zero means 100.
	Width int
	// MaxWorkloads caps the workloads table. Zero means 10.
	MaxWorkloads int
	// Verbose adds every finding's evidence, the advice findings and the PromQL used.
	Verbose bool
}

// Text writes the report for a terminal.
func Text(w io.Writer, r *analyze.Report, o TextOptions) error {
	if o.Width == 0 {
		o.Width = 100
	}
	if o.MaxWorkloads == 0 {
		o.MaxWorkloads = 10
	}
	b := &errWriter{w: w}
	s := r.Summary
	b.printf("gpucost · %s window ending %s · %s\n\n", windowText(r), r.Window.End.Format("2006-01-02 15:04 MST"), r.Source)

	b.printf("GPU fleet\n")
	b.printf("  %s · %s · %s GPU-hours offered · %s requested (%s)\n",
		plural(s.Nodes, "node"), plural(s.Pods, "GPU pod"), hours(s.OfferedGPUHours), hours(s.RequestedGPUHours), share(s.RequestedGPUHours, s.OfferedGPUHours))
	for i, part := range draParts(r) {
		if i == 0 {
			b.printf("  Dynamic Resource Allocation: %s\n", part)
		} else {
			b.printf("  %s%s\n", strings.Repeat(" ", len("Dynamic Resource Allocation: ")), part)
		}
	}
	if s.MeasuredGPUHours > 0 {
		b.printf("  GPU activity %s, over the %s of requested GPU-hours DCGM measured\n", pct(s.Activity), share(s.MeasuredGPUHours, s.RequestedGPUHours))
	}
	if s.PricedShare > 0 {
		b.printf("  Cost %s for requested GPUs · %s for every allocatable GPU (%s of GPU-hours priced)\n",
			money(s.Cost, r.Currency), money(s.OfferedCost, r.Currency), pct(s.PricedShare))
	} else {
		b.printf("  No prices: costs are in GPU-hours. Pass --prices or --price, or run OpenCost.\n")
	}
	if s.EnergyKWh > 0 {
		b.printf("  Energy %s kWh drawn by requested GPUs (power reported for %s of their GPU-hours)\n", hours(s.EnergyKWh), pct(s.PoweredShare))
		for _, line := range energyLines(r) {
			b.printf("         %s\n", line)
		}
	}
	waste := hours(s.WasteGPUHours) + " GPU-hours"
	if s.PricedShare > 0 {
		waste = money(s.WasteCost, r.Currency) + " · " + waste
	}
	b.printf("  Recoverable waste %s · %s\n", waste, findingCounts(s.Findings))
	if line := monthly(r); line != "" {
		b.printf("         %s\n", line)
	}
	if s.IdleGPUHours > 0 {
		b.printf("  Idle time in serving pods %s GPU-hours (advice: only scaling to zero or sharing recovers it)\n", hours(s.IdleGPUHours))
	}
	if len(r.Accepted) > 0 {
		b.printf("  Accepted, and in no total above: %s\n", acceptedTotal(r))
	}

	if rules := rulesWorthATable(r); len(rules) > 0 {
		b.printf("\nWaste by rule\n")
		tw := tabwriter.NewWriter(b, 0, 0, 2, ' ', 0)
		fmt.Fprintf(tw, "  RULE\tWHAT\tFINDINGS\tGPU-HOURS\tCOST\n")
		for _, rw := range rules {
			fmt.Fprintf(tw, "  %s\t%s\t%d\t%s\t%s\n", rw.Rule, rw.Title, rw.Findings, hours(rw.WasteGPUHours), ruleCost(rw, r.Currency))
		}
		tw.Flush()
	}

	b.printf("\nFindings\n")
	shown := 0
	for _, f := range r.Findings {
		if f.Severity == analyze.Info && !o.Verbose {
			continue
		}
		shown++
		b.printf("  %-6s %s %s · %s", strings.ToUpper(string(f.Severity)), f.Rule, f.Title, f.Target)
		switch {
		case f.WasteGPUHours > 0 && f.Priced:
			b.printf(" · %s GPU-hours · %s\n", hours(f.WasteGPUHours), money(f.WasteCost, r.Currency))
		case f.WasteGPUHours > 0:
			b.printf(" · %s GPU-hours\n", hours(f.WasteGPUHours))
		case f.IdleGPUHours > 0:
			b.printf(" · %s idle GPU-hours\n", hours(f.IdleGPUHours))
		case f.BusyGPUHours > 0 && f.Priced:
			b.printf(" · %s GPU-hours in use · %s charged to nobody\n", hours(f.BusyGPUHours), money(f.BusyCost, r.Currency))
		case f.BusyGPUHours > 0:
			b.printf(" · %s GPU-hours in use\n", hours(f.BusyGPUHours))
		default:
			b.printf("\n")
		}
		for _, e := range f.Evidence {
			for i, line := range wrap(e, o.Width-11) {
				lead := "         - "
				if i > 0 {
					lead = "           "
				}
				b.printf("%s%s\n", lead, line)
			}
		}
		for i, line := range wrap(f.Recommendation, o.Width-11) {
			lead := "         → "
			if i > 0 {
				lead = "           "
			}
			b.printf("%s%s\n", lead, line)
		}
	}
	if shown == 0 {
		b.printf("  None. Nothing held GPUs it did not use, by the thresholds in force.\n")
	}
	if hidden := len(r.Findings) - shown; hidden > 0 {
		noun, them := "findings", "them"
		if hidden == 1 {
			noun, them = "finding", "it"
		}
		b.printf("  (%d more %s of severity info; --verbose shows %s)\n", hidden, noun, them)
	}

	if len(r.Models) > 0 {
		b.printf("\nModels\n")
		tw := tabwriter.NewWriter(b, 0, 0, 2, ' ', 0)
		fmt.Fprintf(tw, "  MODEL\tWORKLOAD\tREPLICAS\tGPU-HOURS\tCOST\tKWH\tACTIVITY\tBUSY\tOUTPUT TOKENS\tPER 1M TOKENS\n")
		for _, m := range r.Models {
			fmt.Fprintf(tw, "  %s\t%s/%s\t%.1f (max %d)\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
				truncate(m.Model, 40), m.Namespace, truncate(m.Workload, 36), m.Replicas, m.MaxReplicas, hours(m.GPUHours),
				costCell(m.Cost, m.Priced, r.Currency), energyCell(m.EnergyKWh), activityCell(m.Activity, m.Measured), pct(m.BusyShare),
				tokensCell(m), perMillion(m, r.Currency))
		}
		tw.Flush()
	}

	if len(r.Namespaces) > 1 {
		b.printf("\nNamespaces\n")
		tw := tabwriter.NewWriter(b, 0, 0, 2, ' ', 0)
		fmt.Fprintf(tw, "  NAMESPACE\tPODS\tGPU-HOURS\tCOST\tKWH\tACTIVITY\tWASTE\n")
		for _, ns := range r.Namespaces {
			waste := hours(ns.WasteGPUHours) + " GPU-h"
			if ns.Priced && ns.WasteGPUHours > 0 {
				waste = money(ns.WasteCost, r.Currency) + " (" + waste + ")"
			}
			fmt.Fprintf(tw, "  %s\t%d\t%s\t%s\t%s\t%s\t%s\n", ns.Namespace, ns.Pods, hours(ns.GPUHours),
				costCell(ns.Cost, ns.Priced, r.Currency), energyCell(ns.EnergyKWh), activityCell(ns.Activity, ns.Measured), waste)
		}
		tw.Flush()
	}

	if len(r.GPUModels) > 1 {
		b.printf("\nGPU models\n")
		tw := tabwriter.NewWriter(b, 0, 0, 2, ' ', 0)
		fmt.Fprintf(tw, "  GPU\tNODES\tGPUS\tOFFERED\tREQUESTED\tACTIVITY\tCOST\tWASTE GPU-HOURS\n")
		for _, m := range r.GPUModels {
			fmt.Fprintf(tw, "  %s\t%d\t%s\t%s\t%s (%s)\t%s\t%s\t%s\n", gpuCell(m.GPU), m.Nodes, trimFloat(m.GPUs),
				hours(m.OfferedGPUHours), hours(m.RequestedGPUHours), share(m.RequestedGPUHours, m.OfferedGPUHours),
				activityCell(m.Activity, m.Measured), costCell(m.Cost, m.Priced, r.Currency), hours(m.WasteGPUHours))
		}
		tw.Flush()
	}
	if len(r.Pools) > 0 {
		b.printf("\nNode pools\n")
		tw := tabwriter.NewWriter(b, 0, 0, 2, ' ', 0)
		fmt.Fprintf(tw, "  POOL\tCAPACITY\tGPU\tNODES\tGPUS\tOFFERED\tREQUESTED\tACTIVITY\tCOST\tWASTE GPU-HOURS\n")
		for _, p := range r.Pools {
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%d\t%s\t%s\t%s (%s)\t%s\t%s\t%s\n", truncate(poolCell(p.Pool), 40), capacityCell(p.Capacity), gpuCell(p.GPU), p.Nodes,
				trimFloat(p.GPUs), hours(p.OfferedGPUHours), hours(p.RequestedGPUHours), share(p.RequestedGPUHours, p.OfferedGPUHours),
				activityCell(p.Activity, p.Measured), costCell(p.Cost, p.Priced, r.Currency), hours(p.WasteGPUHours))
		}
		tw.Flush()
	}
	if len(r.Nodes) > 1 {
		b.printf("\nNodes\n")
		tw := tabwriter.NewWriter(b, 0, 0, 2, ' ', 0)
		fmt.Fprintf(tw, "  NODE\tGPU\tGPUS\tPODS\tOFFERED\tREQUESTED\tACTIVITY\tCOST\tWASTE GPU-HOURS\n")
		for i, n := range r.Nodes {
			if i == o.MaxWorkloads {
				fmt.Fprintf(tw, "  … %d more\t\t\t\t\t\t\t\t\n", len(r.Nodes)-i)
				break
			}
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%d\t%s\t%s (%s)\t%s\t%s\t%s\n", truncate(n.Node, 40), gpuCell(n.GPU), trimFloat(n.GPUs), n.Pods,
				hours(n.OfferedGPUHours), hours(n.RequestedGPUHours), share(n.RequestedGPUHours, n.OfferedGPUHours),
				activityCell(n.Activity, n.Measured), costCell(n.Cost, n.Priced, r.Currency), hours(n.WasteGPUHours))
		}
		tw.Flush()
	}

	if len(r.Workloads) > 0 {
		b.printf("\nWorkloads by GPU-hours\n")
		tw := tabwriter.NewWriter(b, 0, 0, 2, ' ', 0)
		fmt.Fprintf(tw, "  WORKLOAD\tPODS\tGPU-HOURS\tCOST\tKWH\tACTIVITY\tWASTE GPU-HOURS\n")
		for i, wl := range r.Workloads {
			if i == o.MaxWorkloads {
				fmt.Fprintf(tw, "  … %d more\t\t\t\t\t\t\n", len(r.Workloads)-i)
				break
			}
			fmt.Fprintf(tw, "  %s/%s/%s\t%d\t%s\t%s\t%s\t%s\t%s\n", wl.Namespace, wl.Kind, truncate(wl.Name, 40), wl.Pods,
				hours(wl.GPUHours), costCell(wl.Cost, wl.Priced, r.Currency), energyCell(wl.EnergyKWh), activityCell(wl.Activity, wl.Measured), hours(wl.WasteGPUHours))
		}
		tw.Flush()
	}

	if lines := hourLines(r); len(lines) > 0 {
		b.printf("\nGPUs by hour of day (UTC)\n")
		for _, line := range lines {
			b.printf("  %s\n", line)
		}
	}

	if len(r.BlindSpots) > 0 {
		b.printf("\nBlind spots: what gpucost could not see\n")
		for _, bs := range r.BlindSpots {
			b.printf("  %s %s", bs.Code, bs.Title)
			if bs.GPUHours > 0 {
				b.printf(" · %s GPU-hours (%s)", hours(bs.GPUHours), pct(bs.Share))
			}
			b.printf("\n")
			for _, line := range wrap(bs.Detail, o.Width-7) {
				b.printf("       %s\n", line)
			}
		}
	}

	if len(r.Accepted) > 0 || len(r.AcceptNotes) > 0 {
		b.printf("\nAccepted findings\n")
		for _, af := range r.Accepted {
			b.printf("  %s %s · %s%s\n", af.Rule, af.Title, af.Target, acceptedSize(af, r.Currency))
			for _, line := range wrap(acceptedWhy(af), o.Width-9) {
				b.printf("         %s\n", line)
			}
		}
		for _, n := range r.AcceptNotes {
			for i, line := range wrap(n, o.Width-4) {
				lead := "  ! "
				if i > 0 {
					lead = "    "
				}
				b.printf("%s%s\n", lead, line)
			}
		}
	}

	if len(r.SkippedRules) > 0 {
		b.printf("\nRules turned off: %s\n", strings.Join(r.SkippedRules, ", "))
	}

	if o.Verbose && len(r.Queries) > 0 {
		b.printf("\nQueries\n")
		for _, name := range sortedKeys(r.Queries) {
			b.printf("  %s\n    %s\n", name, r.Queries[name])
		}
	}
	return b.err
}

func windowText(r *analyze.Report) string { return lengthText(r.Window) }

// lengthText is a window's length in days or hours when it is a whole number of them.
func lengthText(w snapshot.Window) string {
	d := w.Length()
	if d%(24*3600e9) == 0 {
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
	if d%3600e9 == 0 {
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return d.String()
}

func share(part, whole float64) string {
	if whole <= 0 {
		return "n/a"
	}
	return pct(part / whole)
}

func findingCounts(m map[analyze.Severity]int) string {
	var parts []string
	total := 0
	for _, s := range []analyze.Severity{analyze.High, analyze.Medium, analyze.Low, analyze.Info} {
		if n := m[s]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, s))
			total += n
		}
	}
	if total == 0 {
		return "no findings"
	}
	noun := "findings"
	if total == 1 {
		noun = "finding"
	}
	return fmt.Sprintf("%d %s (%s)", total, noun, strings.Join(parts, ", "))
}

func costCell(v float64, priced bool, currency string) string {
	if !priced {
		return "unpriced"
	}
	return money(v, currency)
}

// energyCell is an energy in kilowatt-hours, or n/a when the exporter reported no power.
func energyCell(kwh float64) string {
	if kwh <= 0 {
		return "n/a"
	}
	return hours(kwh)
}

func activityCell(v float64, measured bool) string {
	if !measured {
		return "n/a"
	}
	return pct(v)
}

// tokensCell is the model's output tokens, or its input tokens for a model that generates none.
// tokensCell is a model's output tokens; its input tokens when it generates none; and its requests when its
// server counts no tokens at all, as Triton does not.
func tokensCell(m analyze.ModelCost) string {
	switch {
	case m.GenerationTokens <= 0 && m.PromptTokens > 0:
		return count(m.PromptTokens) + " input"
	case m.GenerationTokens <= 0 && m.Requests > 0:
		return count(m.Requests) + " requests"
	}
	return count(m.GenerationTokens)
}

func perMillion(m analyze.ModelCost, currency string) string {
	switch {
	case m.GenerationTokens <= 0 && m.CostPerMillionInputTokens > 0:
		return money(m.CostPerMillionInputTokens, currency) + " input"
	case m.GenerationTokens <= 0 && m.GPUHoursPerMillionInputTokens > 0:
		return grouped(m.GPUHoursPerMillionInputTokens, 2) + " GPU-h input"
	case m.GenerationTokens <= 0 && m.Requests > 0:
		return "no token counts"
	case m.GenerationTokens <= 0:
		return "no output"
	case m.CostPerMillionTokens > 0:
		return money(m.CostPerMillionTokens, currency)
	default:
		return grouped(m.GPUHoursPerMillionTokens, 2) + " GPU-h"
	}
}

type errWriter struct {
	w   io.Writer
	err error
}

func (e *errWriter) Write(p []byte) (int, error) {
	if e.err != nil {
		return 0, e.err
	}
	n, err := e.w.Write(p)
	e.err = err
	return n, err
}

func (e *errWriter) printf(format string, args ...any) { fmt.Fprintf(e, format, args...) }

// acceptedTotal is what the accepted findings add up to: "2 findings · $112.00 · 28.0 GPU-hours".
func acceptedTotal(r *analyze.Report) string {
	out := plural(len(r.Accepted), "finding")
	if r.Summary.AcceptedGPUHours <= 0 {
		return out
	}
	if r.Summary.PricedShare > 0 {
		out += " · " + money(r.Summary.AcceptedCost, r.Currency)
	}
	return out + " · " + hours(r.Summary.AcceptedGPUHours) + " GPU-hours"
}

// acceptedSize is an accepted finding's waste, as a suffix to its line.
func acceptedSize(af analyze.AcceptedFinding, currency string) string {
	switch {
	case af.WasteGPUHours > 0 && af.Priced:
		return fmt.Sprintf(" · %s GPU-hours · %s", hours(af.WasteGPUHours), money(af.WasteCost, currency))
	case af.WasteGPUHours > 0:
		return fmt.Sprintf(" · %s GPU-hours", hours(af.WasteGPUHours))
	}
	return ""
}

// acceptedWhy says for how long and why a finding is accepted.
func acceptedWhy(af analyze.AcceptedFinding) string {
	out := "accepted with no end date"
	if af.Until != "" {
		out = "accepted until " + af.Until
	}
	if af.Reason != "" {
		out += ": " + af.Reason
	}
	return out
}

// energyLines turn the energy into emissions and into money, for a scan that was given the grid's carbon intensity
// or the price of a kilowatt-hour.
func energyLines(r *analyze.Report) []string {
	s := r.Summary
	var out []string
	if s.EmissionsKg > 0 {
		out = append(out, fmt.Sprintf("%s kg CO2e at %s g CO2e/kWh", grouped(s.EmissionsKg, 1), grouped(s.CarbonIntensity, 0)))
	}
	if s.EnergyCost > 0 {
		out = append(out, fmt.Sprintf("%s of electricity at %s/kWh", money(s.EnergyCost, r.Currency), money(s.EnergyPrice, r.Currency)))
	}
	return out
}

// gpuCell is a node's GPU product, or a dash when no source named it.
func gpuCell(product string) string {
	if product == "" || product == "unknown" {
		return "-"
	}
	return product
}

// trimFloat is a count that is usually whole: "8", and "2.5" for a node of shared GPUs.
func trimFloat(v float64) string { return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64) }

// monthly is the waste at the window's rate over a month. Nothing for a window of a month or more, which needs no
// projecting, and for a fleet that wastes nothing.
func monthly(r *analyze.Report) string {
	s := r.Summary
	if s.WasteGPUHoursPerMonth <= 0 || r.Window.Hours() >= analyze.HoursPerMonth {
		return ""
	}
	if s.PricedShare > 0 && s.WasteCostPerMonth > 0 {
		return fmt.Sprintf("at this rate %s a month (%s GPU-hours over 730 hours)", money(s.WasteCostPerMonth, r.Currency), grouped(s.WasteGPUHoursPerMonth, 0))
	}
	return fmt.Sprintf("at this rate %s GPU-hours a month (730 hours)", grouped(s.WasteGPUHoursPerMonth, 0))
}

// rulesWorthATable is the waste by rule when it says more than the findings do: when some rule has several
// findings. With one finding to a rule the table would be the list of findings over again.
func rulesWorthATable(r *analyze.Report) []analyze.RuleWaste {
	for _, rw := range r.WasteByRule {
		if rw.Findings > 1 {
			return r.WasteByRule
		}
	}
	return nil
}

// ruleCost is a rule's waste in money: at least so much, when some of its findings have no price.
func ruleCost(rw analyze.RuleWaste, currency string) string {
	switch {
	case rw.Priced:
		return money(rw.WasteCost, currency)
	case rw.WasteCost > 0:
		return "at least " + money(rw.WasteCost, currency)
	}
	return "unpriced"
}

// draParts says how much of the fleet hands out its GPUs through Dynamic Resource Allocation: a part for the pods
// and a part for the nodes, and none on a fleet that does not use it.
func draParts(r *analyze.Report) []string {
	s := r.Summary
	var parts []string
	if s.ClaimPods > 0 {
		parts = append(parts, fmt.Sprintf("%d of %s held GPUs through ResourceClaims (%s of the requested GPU-hours)",
			s.ClaimPods, plural(s.Pods, "GPU pod"), share(s.ClaimGPUHours, s.RequestedGPUHours)))
	}
	if s.DRANodes > 0 {
		parts = append(parts, fmt.Sprintf("%d of %s offered GPUs through ResourceSlices alone", s.DRANodes, plural(s.Nodes, "node")))
	}
	return parts
}

// draLine is draParts on one line, or "".
func draLine(r *analyze.Report) string {
	parts := draParts(r)
	if len(parts) == 0 {
		return ""
	}
	return "Dynamic Resource Allocation: " + strings.Join(parts, " · ")
}

// poolCell names a pool, and the nodes no label named a pool for.
func poolCell(pool string) string {
	if pool == "" {
		return "(no pool label)"
	}
	return pool
}

// capacityCell is how a pool is bought, or a dash when no label said.
func capacityCell(capacity string) string {
	if capacity == "" {
		return "-"
	}
	return capacity
}
