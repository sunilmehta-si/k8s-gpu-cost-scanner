package report

import (
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
)

// Prometheus writes the report's figures in the Prometheus text exposition format, for the node exporter's textfile
// collector or a Pushgateway: waste then sits beside the metrics it was computed from, where it can be graphed over
// months and alerted on. Every metric is a gauge over the scanned window, in base units: GPU-seconds, joules.
func Prometheus(w io.Writer, r *analyze.Report) error {
	p := &promWriter{}
	s := r.Summary
	cur := []string{"currency", r.Currency}

	p.family("gpucost_info", "The gpucost that wrote these metrics.")
	p.sample(1, "version", strings.TrimPrefix(r.Tool, "gpucost "))
	p.family("gpucost_window_seconds", "Length of the window the scan covered.")
	p.sample(r.Window.End.Sub(r.Window.Start).Seconds())
	p.family("gpucost_window_end_timestamp_seconds", "End of the window the scan covered, as a Unix time.")
	p.sample(float64(r.Window.End.Unix()))
	p.family("gpucost_nodes", "GPU nodes in the window.")
	p.sample(float64(s.Nodes))
	p.family("gpucost_gpu_pods", "Pods that requested GPUs in the window.")
	p.sample(float64(s.Pods))
	p.family("gpucost_offered_gpu_seconds", "GPU time the nodes made allocatable.")
	p.sample(s.OfferedGPUHours * 3600)
	p.family("gpucost_requested_gpu_seconds", "GPU time pods requested.")
	p.sample(s.RequestedGPUHours * 3600)
	p.family("gpucost_measured_gpu_seconds", "Requested GPU time the DCGM exporter measured.")
	p.sample(s.MeasuredGPUHours * 3600)
	if s.MeasuredGPUHours > 0 {
		p.family("gpucost_gpu_activity_ratio", "Average activity of the requested GPUs that were measured, 0 to 1.")
		p.sample(s.Activity)
	}
	p.family("gpucost_priced_ratio", "Share of requested GPU time a price was found for, 0 to 1; of the nodes' GPU time when no pod requested any.")
	p.sample(s.PricedShare)
	if s.PricedShare > 0 {
		p.family("gpucost_requested_cost", "Price of the requested GPU time.")
		p.sample(s.Cost, cur...)
	}
	if s.HasPrices() {
		p.family("gpucost_offered_cost", "Price of all the GPU time the nodes made allocatable.")
		p.sample(s.OfferedCost, cur...)
	}
	p.family("gpucost_waste_gpu_seconds", "GPU time the findings counted as recoverable waste.")
	p.sample(s.WasteGPUHours * 3600)
	if s.HasPrices() {
		p.family("gpucost_waste_cost", "Price of the recoverable waste.")
		p.sample(s.WasteCost, cur...)
		p.family("gpucost_waste_cost_per_month", "Price of the recoverable waste at the window's rate over 730 hours.")
		p.sample(s.WasteCostPerMonth, cur...)
	}
	p.family("gpucost_serving_idle_gpu_seconds", "GPU time serving pods held while idle between requests: advice, not counted as waste.")
	p.sample(s.IdleGPUHours * 3600)
	p.family("gpucost_accepted_gpu_seconds", "GPU time in findings accepted with --accept, in no waste total.")
	p.sample(s.AcceptedGPUHours * 3600)
	if s.EnergyKWh > 0 {
		p.family("gpucost_energy_joules", "Energy the requested GPUs drew, where the exporter reported power.")
		p.sample(s.EnergyKWh * 3.6e6)
	}
	if s.EmissionsKg > 0 {
		p.family("gpucost_emissions_co2e_grams", "Emissions of that energy at the --carbon-intensity given.")
		p.sample(s.EmissionsKg * 1000)
	}

	// Every severity is there, at zero when it has no finding, so that an alert on a count can resolve.
	p.family("gpucost_findings", "Findings by severity.")
	for _, sev := range []analyze.Severity{analyze.High, analyze.Medium, analyze.Low, analyze.Info} {
		p.sample(float64(s.Findings[sev]), "severity", fmt.Sprint(sev))
	}
	findings := append([]analyze.Finding(nil), r.Findings...)
	sort.SliceStable(findings, func(i, j int) bool {
		if findings[i].Rule != findings[j].Rule {
			return findings[i].Rule < findings[j].Rule
		}
		return findings[i].Target < findings[j].Target
	})
	labels := func(f analyze.Finding) []string {
		return []string{"rule", f.Rule, "slug", f.Slug, "severity", fmt.Sprint(f.Severity), "namespace", f.Namespace, "target", f.Target}
	}
	// A rule that judges pods one by one finds each idle pod of a Deployment apart, and the findings name the same
	// workload: they are one series, their sum. Two samples of one series make the Pushgateway refuse the push
	// and the textfile collector drop the file.
	type findingSeries struct {
		labels      []string
		hours, cost float64
		priced      bool
	}
	var series []*findingSeries
	byLabels := map[string]*findingSeries{}
	for _, f := range findings {
		l := labels(f)
		k := strings.Join(l, "\x00")
		fs := byLabels[k]
		if fs == nil {
			fs = &findingSeries{labels: l, priced: true}
			byLabels[k] = fs
			series = append(series, fs)
		}
		fs.hours += f.WasteGPUHours
		fs.cost += f.WasteCost
		fs.priced = fs.priced && f.Priced
	}
	if len(series) > 0 {
		p.family("gpucost_finding_waste_gpu_seconds", "GPU time one finding counted as waste; zero for advice.")
		for _, fs := range series {
			p.sample(fs.hours*3600, fs.labels...)
		}
		priced := false
		for _, fs := range series {
			if fs.priced && fs.cost > 0 {
				if !priced {
					p.family("gpucost_finding_waste_cost", "Price of one finding's waste.")
					priced = true
				}
				p.sample(fs.cost, append(fs.labels, cur...)...)
			}
		}
	}

	ns := append([]analyze.NamespaceCost(nil), r.Namespaces...)
	sort.Slice(ns, func(i, j int) bool { return ns[i].Namespace < ns[j].Namespace })
	if len(ns) > 0 {
		p.family("gpucost_namespace_requested_gpu_seconds", "GPU time a namespace's pods requested.")
		for _, n := range ns {
			p.sample(n.GPUHours*3600, "namespace", n.Namespace)
		}
		p.family("gpucost_namespace_waste_gpu_seconds", "GPU time of a namespace's pods the findings counted as waste.")
		for _, n := range ns {
			p.sample(n.WasteGPUHours*3600, "namespace", n.Namespace)
		}
		header := false
		for _, n := range ns {
			if n.Priced {
				if !header {
					p.family("gpucost_namespace_requested_cost", "Price of the GPU time a namespace's pods requested.")
					header = true
				}
				p.sample(n.Cost, "namespace", n.Namespace, "currency", r.Currency)
			}
		}
		header = false
		for _, n := range ns {
			if n.Measured {
				if !header {
					p.family("gpucost_namespace_gpu_activity_ratio", "Average activity of a namespace's measured GPUs, 0 to 1.")
					header = true
				}
				p.sample(n.Activity, "namespace", n.Namespace)
			}
		}
	}

	// Node pools, by name: the nodes no label named a pool for are in the fleet's totals alone.
	var pools []analyze.PoolUse
	for _, pl := range r.Pools {
		if pl.Pool != "" {
			pools = append(pools, pl)
		}
	}
	sort.Slice(pools, func(i, j int) bool { return pools[i].Pool < pools[j].Pool })
	if len(pools) > 0 {
		labels := func(pl analyze.PoolUse) []string {
			l := []string{"pool", pl.Pool}
			if pl.Capacity != "" {
				l = append(l, "capacity", pl.Capacity)
			}
			return l
		}
		p.family("gpucost_pool_nodes", "GPU nodes in a node pool.")
		for _, pl := range pools {
			p.sample(float64(pl.Nodes), labels(pl)...)
		}
		p.family("gpucost_pool_offered_gpu_seconds", "GPU time a node pool's nodes made allocatable.")
		for _, pl := range pools {
			p.sample(pl.OfferedGPUHours*3600, labels(pl)...)
		}
		p.family("gpucost_pool_requested_gpu_seconds", "GPU time pods requested on a node pool's nodes.")
		for _, pl := range pools {
			p.sample(pl.RequestedGPUHours*3600, labels(pl)...)
		}
		p.family("gpucost_pool_waste_gpu_seconds", "GPU time on a node pool's nodes the findings counted as waste.")
		for _, pl := range pools {
			p.sample(pl.WasteGPUHours*3600, labels(pl)...)
		}
	}

	models := append([]analyze.ModelCost(nil), r.Models...)
	sort.SliceStable(models, func(i, j int) bool {
		a, b := models[i], models[j]
		return a.Namespace+"\x00"+a.Workload+"\x00"+a.Model+"\x00"+a.Engine < b.Namespace+"\x00"+b.Workload+"\x00"+b.Model+"\x00"+b.Engine
	})
	if len(models) > 0 {
		// The engine is part of a model cost's key: a Deployment rolled from one model server to another inside the
		// window serves one model name from both, and without it they would be two samples of one series.
		model := func(m analyze.ModelCost) []string {
			return []string{"namespace", m.Namespace, "workload", m.Workload, "model", m.Model, "engine", m.Engine}
		}
		p.family("gpucost_model_gpu_seconds", "GPU time the pods serving a model requested.")
		for _, m := range models {
			p.sample(m.GPUHours*3600, model(m)...)
		}
		header := false
		for _, m := range models {
			if m.Priced && m.CostPerMillionTokens > 0 {
				if !header {
					p.family("gpucost_model_cost_per_million_tokens", "What a million of a model's tokens cost in GPU time.")
					header = true
				}
				p.sample(m.CostPerMillionTokens, append(model(m), cur...)...)
			}
		}
		// An embedding model, reranker or classifier generates no tokens: its cost is per million it read.
		header = false
		for _, m := range models {
			if m.Priced && m.CostPerMillionInputTokens > 0 {
				if !header {
					p.family("gpucost_model_cost_per_million_input_tokens", "What a million of the tokens a model read cost in GPU time, for a model that generates none.")
					header = true
				}
				p.sample(m.CostPerMillionInputTokens, append(model(m), cur...)...)
			}
		}
	}
	_, err := io.WriteString(w, p.b.String())
	return err
}

// promWriter writes metric families in the text exposition format.
type promWriter struct {
	b    strings.Builder
	name string
}

func (p *promWriter) family(name, help string) {
	p.name = name
	fmt.Fprintf(&p.b, "# HELP %s %s\n# TYPE %s gauge\n", name, strings.NewReplacer(`\`, `\\`, "\n", `\n`).Replace(help), name)
}

// sample writes one value of the current family; labels are name, value pairs.
func (p *promWriter) sample(v float64, labels ...string) {
	p.b.WriteString(p.name)
	open := false
	for i := 0; i+1 < len(labels); i += 2 {
		// A label with an empty value is the same as no label: a node's finding has no namespace.
		if labels[i+1] == "" {
			continue
		}
		sep := ","
		if !open {
			sep, open = "{", true
		}
		fmt.Fprintf(&p.b, `%s%s="%s"`, sep, labels[i], promEscape.Replace(labels[i+1]))
	}
	if open {
		p.b.WriteString("}")
	}
	p.b.WriteString(" " + promValue(v) + "\n")
}

// promEscape escapes a label value: backslash, double quote and line feed, as the format requires.
var promEscape = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

// promValue writes whole numbers in full, a Unix time among them, and the rest in the shortest form that reads
// back the same.
func promValue(v float64) string {
	if v == float64(int64(v)) && v > -1e15 && v < 1e15 {
		return strconv.FormatInt(int64(v), 10)
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}
