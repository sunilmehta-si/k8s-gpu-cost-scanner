// Package analyze turns a fleet into a report: what the GPUs cost, which of them were wasted and why, and what
// gpucost could not see.
//
// Every wasted GPU-hour is counted once. Rules run in a fixed order, from the most specific cause to the most
// general, and a pod's hours claimed by one rule are not counted again by a later one.
package analyze

import (
	"fmt"
	"sort"
	"time"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/fleet"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/price"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
)

// Severity ranks a finding by the GPU-hours at stake, not by price, so it means the same with or without prices.
type Severity string

// Severities, from most to least.
const (
	High   Severity = "high"
	Medium Severity = "medium"
	Low    Severity = "low"
	Info   Severity = "info"
)

// AtLeast reports whether the severity is min or worse.
func (s Severity) AtLeast(min Severity) bool { return s.rank() <= min.rank() }

func (s Severity) rank() int {
	switch s {
	case High:
		return 0
	case Medium:
		return 1
	case Low:
		return 2
	}
	return 3
}

// Thresholds tune the rules. Defaults returns the values the documentation explains.
type Thresholds struct {
	// IdleActivity: a GPU whose 95th-percentile activity stays below this did nothing useful.
	IdleActivity float64 `json:"idle_activity"`
	// MinHours: a pod must hold its GPUs at least this long in the window to be judged at all.
	MinHours float64 `json:"min_hours"`
	// MinCoverage: the share of a pod's GPU time the DCGM exporter must have measured to judge its activity.
	MinCoverage float64 `json:"min_coverage"`
	// LowDuty: a serving pod busy for less than this share of its time is mostly idle.
	LowDuty float64 `json:"low_duty"`
	// KVTarget: the KV cache share one replica may fill at peak; replicas are sized to keep each below it.
	KVTarget float64 `json:"kv_target"`
	// Oversized: a pod whose 95th-percentile GPU activity and peak KV use are both below this could use a smaller GPU or a slice.
	Oversized float64 `json:"oversized"`
	// MinStrandedHours: a node's unrequested GPU-hours below this are not reported.
	MinStrandedHours float64 `json:"min_stranded_hours"`
	// IdleStretch: a serving workload with no request running on any replica for this many hours in a row could
	// have been scaled to zero. StretchGrace is the part of each stretch, in hours, not counted as waste.
	IdleStretch  float64 `json:"idle_stretch_hours"`
	StretchGrace float64 `json:"stretch_grace_hours"`
	// RestartLoop: a pod whose containers restarted at least this many times in the window is in a restart loop;
	// 0 turns the rule off.
	RestartLoop float64 `json:"restart_loop"`
	// HighHours and MediumHours set the severity of a finding by its wasted GPU-hours.
	HighHours   float64 `json:"high_hours"`
	MediumHours float64 `json:"medium_hours"`
}

// HoursPerMonth is the month waste is projected over: a twelfth of a year of 365 days.
const HoursPerMonth = 730.0

// Defaults are the thresholds gpucost uses unless told otherwise.
func Defaults() Thresholds {
	return Thresholds{
		IdleActivity: 0.05, MinHours: 1, MinCoverage: 0.5, LowDuty: 0.25, KVTarget: 0.8, Oversized: 0.3,
		MinStrandedHours: 1, IdleStretch: 2, StretchGrace: 0.5, RestartLoop: 5, HighHours: 24, MediumHours: 4,
	}
}

// Finding is one problem, with the evidence for it and what it wastes.
type Finding struct {
	Rule     string   `json:"rule"`
	Slug     string   `json:"slug"`
	Title    string   `json:"title"`
	Severity Severity `json:"severity"`
	// Target is what the finding is about: a pod, a workload or a node.
	Target    string   `json:"target"`
	Namespace string   `json:"namespace,omitempty"`
	Pods      []string `json:"pods,omitempty"`
	Node      string   `json:"node,omitempty"`
	Evidence  []string `json:"evidence"`
	// Claims names the ResourceClaims the finding's pods hold their GPUs through, on a cluster that hands GPUs out
	// by Dynamic Resource Allocation; the claims are in the pods' namespace.
	Claims []string `json:"resource_claims,omitempty"`
	// WasteGPUHours are recoverable GPU-hours, counted once across all findings. Zero for findings that are
	// advice, such as a GPU that may be bigger than needed.
	WasteGPUHours float64 `json:"waste_gpu_hours"`
	// WasteCost is WasteGPUHours priced; Priced is false when part of it had no price.
	WasteCost float64 `json:"waste_cost"`
	Priced    bool    `json:"priced"`
	// IdleGPUHours, on advice findings, are GPU-hours spent idle that only scaling to zero or sharing the GPU
	// would recover. They are not part of WasteGPUHours.
	IdleGPUHours float64 `json:"idle_gpu_hours,omitempty"`
	// BusyGPUHours, on GPU012, are GPU-hours of work on GPUs no pod requested, and BusyCost their price: not
	// waste, but work no workload is charged for.
	BusyGPUHours   float64 `json:"busy_gpu_hours,omitempty"`
	BusyCost       float64 `json:"busy_cost,omitempty"`
	Recommendation string  `json:"recommendation"`

	// claims are the GPU-hours the finding took from each pod, so that accepting it can give them back.
	claims map[fleet.PodKey]float64
}

// Report is the result of a scan.
type Report struct {
	Tool       string          `json:"tool"`
	Source     string          `json:"source"`
	Window     snapshot.Window `json:"window"`
	Generated  time.Time       `json:"generated"`
	Currency   string          `json:"currency"`
	Thresholds Thresholds      `json:"thresholds"`
	Summary    Summary         `json:"summary"`
	Models     []ModelCost     `json:"models"`
	Workloads  []WorkloadCost  `json:"workloads"`
	Namespaces []NamespaceCost `json:"namespaces"`
	// WasteByRule is the findings' waste added up by rule.
	WasteByRule []RuleWaste `json:"waste_by_rule"`
	// Nodes is the fleet node by node.
	Nodes []NodeUse `json:"nodes"`
	// GPUModels is the fleet by GPU product.
	GPUModels []GPUModelUse `json:"gpu_models"`
	// Pools is the fleet by node pool, when node labels name the pools.
	Pools []PoolUse `json:"pools,omitempty"`
	// Hours is the fleet by hour of the day: when its GPUs are requested, and when they work.
	Hours      []HourUse         `json:"hours"`
	Findings   []Finding         `json:"findings"`
	BlindSpots []BlindSpot       `json:"blind_spots"`
	Queries    map[string]string `json:"queries,omitempty"`
	// SkippedRules are the rules turned off for this report, by ID.
	SkippedRules []string `json:"skipped_rules,omitempty"`
	// Accepted are the findings an acceptance covers, and AcceptNotes what is stale in the acceptances.
	Accepted    []AcceptedFinding `json:"accepted,omitempty"`
	AcceptNotes []string          `json:"accept_notes,omitempty"`
}

// Summary is the fleet in a few numbers.
type Summary struct {
	Nodes int `json:"nodes"`
	Pods  int `json:"pods"`
	// OfferedGPUHours are the GPU-hours nodes made allocatable; RequestedGPUHours those pods requested. Both
	// count MIG slices as their share of a GPU.
	OfferedGPUHours   float64 `json:"offered_gpu_hours"`
	RequestedGPUHours float64 `json:"requested_gpu_hours"`
	// MeasuredGPUHours are the requested GPU-hours the DCGM exporter measured activity for.
	MeasuredGPUHours float64 `json:"measured_gpu_hours"`
	// Activity is the measured GPUs' average activity, weighted by GPU-hours.
	Activity float64 `json:"activity"`
	// Cost is what the requested GPU-hours cost, over the priced share PricedShare of them. When nothing was
	// requested, PricedShare is the priced share of the offered GPU-hours, so a fleet with prices never reads
	// as one without.
	Cost        float64 `json:"cost"`
	PricedShare float64 `json:"priced_share"`
	// OfferedCost is what every allocatable GPU-hour cost, requested or not.
	OfferedCost float64 `json:"offered_cost"`
	// EnergyKWh is the energy the requested GPUs drew, over the share PoweredShare of their GPU-hours the DCGM
	// exporter reported power for. GPUs no pod requested draw power too; it is not counted here.
	EnergyKWh    float64 `json:"energy_kwh"`
	PoweredShare float64 `json:"powered_share"`
	// EmissionsKg is EnergyKWh at CarbonIntensity (grams of CO2e per kWh), in kilograms of CO2e, and EnergyCost
	// is EnergyKWh at EnergyPrice per kWh; each is there only when the scan was given the figure it needs.
	EmissionsKg     float64 `json:"emissions_kg_co2e,omitempty"`
	CarbonIntensity float64 `json:"carbon_intensity_g_per_kwh,omitempty"`
	EnergyCost      float64 `json:"energy_cost,omitempty"`
	EnergyPrice     float64 `json:"energy_price_per_kwh,omitempty"`
	// ClaimPods are the pods that held GPUs through ResourceClaims and ClaimGPUHours their GPU-hours; DRANodes
	// are the nodes that offered GPUs through ResourceSlices and advertised none. All zero on a cluster that
	// hands out no GPU through Dynamic Resource Allocation.
	ClaimPods     int     `json:"claim_pods,omitempty"`
	ClaimGPUHours float64 `json:"claim_gpu_hours,omitempty"`
	DRANodes      int     `json:"dra_nodes,omitempty"`
	// WasteGPUHours and WasteCost add up every finding's recoverable waste.
	WasteGPUHours float64 `json:"waste_gpu_hours"`
	WasteCost     float64 `json:"waste_cost"`
	// IdleGPUHours add up advice findings' idle GPU-hours, kept apart from waste.
	IdleGPUHours float64 `json:"idle_gpu_hours"`
	// WasteGPUHoursPerMonth and WasteCostPerMonth are the waste at the window's rate over a month of 730 hours:
	// what the findings cost if the window is a typical one and nothing changes.
	WasteGPUHoursPerMonth float64 `json:"waste_gpu_hours_per_month"`
	WasteCostPerMonth     float64 `json:"waste_cost_per_month"`
	// AcceptedGPUHours and AcceptedCost are the waste of accepted findings, which is not in WasteGPUHours.
	AcceptedGPUHours float64 `json:"accepted_gpu_hours,omitempty"`
	AcceptedCost     float64 `json:"accepted_cost,omitempty"`
	// Findings counts findings by severity.
	Findings map[Severity]int `json:"findings"`
}

// HasPrices reports whether any GPU-hour of the report has a price: a pod's or, when no pod in scope is on a node with
// one, a node's, whose unrequested GPUs cost money all the same.
func (s Summary) HasPrices() bool { return s.PricedShare > 0 || s.OfferedCost > 0 }

// Options configure an analysis.
type Options struct {
	Thresholds Thresholds
	Currency   string
	Now        time.Time
	// Namespaces, when set, limits pod-level findings and costs to these namespaces. Nodes are still judged on
	// every pod, since a node's GPUs are shared.
	Namespaces map[string]bool
	// ExcludeNamespaces leaves these namespaces' pods out of pod-level findings and costs, in the same way.
	ExcludeNamespaces map[string]bool
	// SkipRules turns rules off, by ID such as GPU007. A skipped rule claims no waste, so a later, more general
	// rule may report what it would have.
	SkipRules map[string]bool
	// CarbonIntensity is the grid's carbon intensity where the GPUs run, in grams of CO2e per kilowatt-hour, and
	// EnergyPrice what a kilowatt-hour costs there, in the report's currency. Both are the caller's to know:
	// Prometheus has neither. Zero leaves the figure they give out of the report.
	CarbonIntensity float64
	EnergyPrice     float64
	// Accept lists the findings to take out of the report's findings, totals and gates: see Acceptance.
	Accept []Acceptance
}

type analysis struct {
	f      *fleet.Fleet
	s      *snapshot.Snapshot
	prices *price.Book
	t      Thresholds
	opts   Options
	// claimed holds, per pod, the GPU-hours a rule already counted as waste.
	claimed map[fleet.PodKey]float64
	// counted holds, per pod and step, the share of the pod's GPUs a rule counted as waste, for the rules that
	// take some of a pod's hours: see countSteps.
	counted map[fleet.PodKey]map[int64]float64
	// stretched holds, per pod, the GPU-hours the idle-stretch rule counted, so the low-duty advice does not
	// report the same idle hours again.
	stretched map[fleet.PodKey]float64
	// offBooksHours holds, per node, the GPU-hours of work on GPUs no pod requested, which the stranded rule
	// must not count as waste.
	offBooksHours map[string]float64
	// looping marks the pods the restart-loop rule reported, which the not-ready rule leaves to it.
	looping  map[fleet.PodKey]bool
	findings []Finding
}

// Run analyses the fleet built from the snapshot.
func Run(f *fleet.Fleet, s *snapshot.Snapshot, prices *price.Book, opts Options) *Report {
	if opts.Thresholds == (Thresholds{}) {
		opts.Thresholds = Defaults()
	}
	if opts.Currency == "" {
		opts.Currency = "USD"
	}
	if opts.Now.IsZero() {
		opts.Now = time.Now().UTC()
	}
	a := &analysis{f: f, s: s, prices: prices, t: opts.Thresholds, opts: opts, claimed: map[fleet.PodKey]float64{}, counted: map[fleet.PodKey]map[int64]float64{}, stretched: map[fleet.PodKey]float64{}, offBooksHours: map[string]float64{}, looping: map[fleet.PodKey]bool{}}
	var skipped []string
	for i, rule := range rules {
		if id := Rules[i].Rule; opts.SkipRules[id] {
			skipped = append(skipped, id)
			continue
		}
		rule(a)
	}
	sort.Strings(skipped)
	sort.SliceStable(a.findings, func(i, j int) bool {
		fi, fj := a.findings[i], a.findings[j]
		if fi.Severity != fj.Severity {
			return fi.Severity.rank() < fj.Severity.rank()
		}
		if fi.WasteGPUHours != fj.WasteGPUHours {
			return fi.WasteGPUHours > fj.WasteGPUHours
		}
		return fi.Target < fj.Target
	})
	var accepted []AcceptedFinding
	var acceptNotes []string
	if len(opts.Accept) > 0 {
		a.findings, accepted, acceptNotes = accept(a.findings, opts.Accept, opts.Now, a.judges)
		// An accepted finding's hours are waste in no table either: its pods get them back.
		for _, af := range accepted {
			for key, hours := range af.claims {
				a.claimed[key] -= hours
				// What the rounding leaves of a pod whose findings are all accepted is no waste.
				if a.claimed[key] <= rounding {
					delete(a.claimed, key)
				}
			}
		}
	}
	r := &Report{
		Accepted: accepted, AcceptNotes: acceptNotes,
		Tool: s.Tool, Source: s.Source, Window: s.Window, Generated: opts.Now, Currency: opts.Currency,
		Thresholds: opts.Thresholds, Findings: a.findings, Queries: s.Queries, SkippedRules: skipped,
	}
	if r.Findings == nil {
		r.Findings = []Finding{}
	}
	r.Summary = a.summary()
	if h := s.Window.Hours(); h > 0 {
		r.Summary.WasteGPUHoursPerMonth = r.Summary.WasteGPUHours * HoursPerMonth / h
		r.Summary.WasteCostPerMonth = r.Summary.WasteCost * HoursPerMonth / h
	}
	if opts.CarbonIntensity > 0 && r.Summary.EnergyKWh > 0 {
		r.Summary.CarbonIntensity = opts.CarbonIntensity
		r.Summary.EmissionsKg = r.Summary.EnergyKWh * opts.CarbonIntensity / 1000
	}
	if opts.EnergyPrice > 0 && r.Summary.EnergyKWh > 0 {
		r.Summary.EnergyPrice = opts.EnergyPrice
		r.Summary.EnergyCost = r.Summary.EnergyKWh * opts.EnergyPrice
	}
	for _, af := range accepted {
		r.Summary.AcceptedGPUHours += af.WasteGPUHours
		r.Summary.AcceptedCost += af.WasteCost
	}
	r.WasteByRule = wasteByRule(r.Findings)
	r.Models, r.Workloads = a.costs()
	r.Namespaces = a.namespaces()
	r.Nodes = a.nodes()
	r.GPUModels = gpuModels(r.Nodes)
	r.Pools = pools(r.Nodes)
	r.Hours = a.hours()
	r.BlindSpots = a.blindSpots()
	return r
}

// rules run in this order, most specific cause first; see the package comment. Rules documents them in the same
// order, which is how a rule is found by its ID.
var rules = []func(*analysis){
	(*analysis).restartLoop,
	(*analysis).notReady,
	(*analysis).asleep,
	(*analysis).noTraffic,
	(*analysis).idleStretch,
	(*analysis).idle,
	(*analysis).partlyIdle,
	(*analysis).overprovisioned,
	(*analysis).offBooks,
	(*analysis).stranded,
	(*analysis).poolSpare,
	(*analysis).unschedulable,
	(*analysis).lowDuty,
	(*analysis).oversized,
}

// pods returns the pods in scope, in a stable order.
func (a *analysis) pods() []*fleet.Pod {
	var out []*fleet.Pod
	for _, p := range a.f.SortedPods() {
		if a.inScope(p.Key.Namespace) {
			out = append(out, p)
		}
	}
	return out
}

// inScope reports whether the scan covers a namespace's pods.
func (a *analysis) inScope(namespace string) bool {
	if a.opts.ExcludeNamespaces[namespace] {
		return false
	}
	return a.opts.Namespaces == nil || a.opts.Namespaces[namespace]
}

// unclaimed is the pod's GPU-hours no earlier rule counted as waste. What the rounding of the rules' shares leaves of
// a pod they took whole is none.
func (a *analysis) unclaimed(p *fleet.Pod) float64 {
	eq, _ := a.f.GPUEquivalents(p)
	if left := eq - a.claimed[p.Key]; left > rounding {
		return left
	}
	return 0
}

// cost prices GPU-hours on a node. The second result is false when the node has no price.
func (a *analysis) cost(node string, hours float64) (float64, bool) {
	if a.prices == nil {
		return 0, false
	}
	p, ok := a.prices.For(node)
	if !ok {
		return 0, false
	}
	return hours * p.PerGPUHour, true
}

// rounding is what adding GPU-hours up step by step may lose: 288 steps of five minutes come to 23.99999999999993,
// and a threshold of 24 has to hold at the 24.0 the report prints.
const rounding = 1e-9

// under reports whether hours fall short of a threshold by more than the rounding of their sum.
func under(hours, threshold float64) bool { return hours < threshold-rounding }

func (a *analysis) severity(hours float64) Severity {
	switch {
	case !under(hours, a.t.HighHours):
		return High
	case !under(hours, a.t.MediumHours):
		return Medium
	case hours > 0:
		return Low
	}
	return Info
}

// claimPod records a finding about one pod that wastes the given GPU-hours of it, and returns those no earlier
// rule had counted, which are the ones the finding gets.
func (a *analysis) claimPod(p *fleet.Pod, fd Finding, hours float64) float64 {
	if left := a.unclaimed(p); hours > left {
		hours = left
	}
	a.claimed[p.Key] += hours
	fd.claims = map[fleet.PodKey]float64{p.Key: hours}
	fd.Target = p.Workload.String()
	fd.Namespace = p.Key.Namespace
	fd.Pods = []string{p.Key.Name}
	fd.Node = p.Node
	fd.WasteGPUHours = hours
	fd.WasteCost, fd.Priced = a.cost(p.Node, hours)
	if fd.Severity == "" {
		fd.Severity = a.severity(hours)
	}
	fd.throughClaims(p)
	a.findings = append(a.findings, fd)
	return hours
}

// throughClaims says, on a finding about pods that hold their GPUs through ResourceClaims, which claims: the GPUs
// are released by what releases the claim, and no nvidia.com/gpu request on the pod names them.
func (fd *Finding) throughClaims(pods ...*fleet.Pod) {
	seen := map[string]bool{}
	for _, p := range pods {
		for _, c := range p.Claims {
			if !seen[c] {
				seen[c] = true
				fd.Claims = append(fd.Claims, c)
			}
		}
	}
	switch {
	case len(fd.Claims) == 0:
	case len(fd.Claims) == 1 && len(pods) == 1:
		fd.Evidence = append(fd.Evidence, "it holds its GPUs through ResourceClaim "+fd.Claims[0]+" (Dynamic Resource Allocation)")
	case len(fd.Claims) == 1:
		fd.Evidence = append(fd.Evidence, "its pods share the GPUs of ResourceClaim "+fd.Claims[0]+" (Dynamic Resource Allocation)")
	default:
		sort.Strings(fd.Claims)
		fd.Evidence = append(fd.Evidence, fmt.Sprintf("its pods hold their GPUs through %d ResourceClaims (Dynamic Resource Allocation): %s", len(fd.Claims), list(fd.Claims, 3)))
	}
}

// claimWorkload records a finding about a workload that wastes the given GPU-hours, spread over its pods' hours
// no earlier rule claimed.
func (a *analysis) claimWorkload(w string, ns string, pods []*fleet.Pod, fd Finding, hours float64) {
	fd.Target, fd.Namespace = w, ns
	fd.Priced = true
	fd.claims = map[fleet.PodKey]float64{}
	left := hours
	for _, p := range pods {
		fd.Pods = append(fd.Pods, p.Key.Name)
		take := a.unclaimed(p)
		if take > left {
			take = left
		}
		if take <= 0 {
			continue
		}
		left -= take
		a.claimed[p.Key] += take
		fd.claims[p.Key] = take
		fd.WasteGPUHours += take
		c, ok := a.cost(p.Node, take)
		fd.WasteCost += c
		fd.Priced = fd.Priced && ok
	}
	if fd.Severity == "" {
		fd.Severity = a.severity(fd.WasteGPUHours)
	}
	fd.throughClaims(pods...)
	a.findings = append(a.findings, fd)
}

func pct(v float64) string { return fmt.Sprintf("%.1f%%", v*100) }

func hrs(v float64) string { return fmt.Sprintf("%.1f GPU-hours", v) }
