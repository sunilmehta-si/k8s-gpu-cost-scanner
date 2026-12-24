package analyze

import (
	"fmt"
	"sort"
	"strings"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/fleet"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/gpu"
)

// BlindSpot is something gpucost could not see, and how much of the fleet it affects. A report with large blind
// spots understates the waste; it does not overstate it.
type BlindSpot struct {
	Code   string `json:"code"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
	// GPUHours affected, and their share of all requested GPU-hours; zero for gaps that are not about hours, and
	// for B002 when the only nodes without a price are ones no pod ran on.
	GPUHours float64 `json:"gpu_hours,omitempty"`
	Share    float64 `json:"share,omitempty"`
}

func (a *analysis) blindSpots() []BlindSpot {
	var out []BlindSpot
	total, unmeasured, unpriced, assumedMIG := 0.0, 0.0, 0.0, 0.0
	unpricedNodes := map[string]bool{}
	for _, p := range a.pods() {
		eq, exact := a.f.GPUEquivalents(p)
		total += eq
		unmeasured += eq * (1 - p.Usage.Coverage)
		if _, ok := a.cost(p.Node, eq); !ok {
			unpriced += eq
			unpricedNodes[p.Node] = true
		}
		if !exact {
			assumedMIG += eq
		}
	}
	// A node no pod in scope ran on has unrequested GPU-hours and nothing else, and they need a price too.
	for _, n := range a.f.SortedNodes() {
		if h := a.f.OfferedGPUHours(n); h > 0 {
			if _, ok := a.cost(n.Name, h); !ok {
				unpricedNodes[n.Name] = true
			}
		}
	}
	share := func(h float64) float64 {
		if total == 0 {
			return 0
		}
		return h / total
	}
	if unmeasured > 0.005 {
		out = append(out, BlindSpot{
			Code: "B001", Title: "GPU time without activity data",
			Detail: "The DCGM exporter reported no activity for these GPU-hours, so no idle GPU among them can be " +
				"found. Run the exporter on every GPU node with its Kubernetes pod mapping on.",
			GPUHours: unmeasured, Share: share(unmeasured),
		})
	}
	if unpriced > 0.005 || len(unpricedNodes) > 0 {
		names := keys(unpricedNodes)
		out = append(out, BlindSpot{
			Code: "B002", Title: "GPU time without a price",
			Detail: fmt.Sprintf("No price for nodes %s; their GPU-hours are left out of every cost. Pass "+
				"--prices or --price, or run OpenCost.", list(names, 5)),
			GPUHours: unpriced, Share: share(unpriced),
		})
	}
	var unknown []string
	for _, n := range a.f.SortedNodes() {
		if n.Product == gpu.Unknown {
			unknown = append(unknown, n.Name)
		}
	}
	if len(unknown) > 0 {
		out = append(out, BlindSpot{
			Code: "B003", Title: "Nodes whose GPU model is unknown",
			Detail: fmt.Sprintf("Nothing named the GPU on %s, so a price by GPU model cannot apply to them. The DCGM "+
				"exporter's modelName, or the nvidia.com/gpu.product node label exported by kube-state-metrics, "+
				"would.", list(unknown, 5)),
		})
	}
	if assumedMIG > 0.005 {
		out = append(out, BlindSpot{
			Code: "B004", Title: "MIG slices on a GPU of unknown slice count",
			Detail: "These slices were counted as sevenths of a GPU, the A100 and H100 layout; their cost may be off " +
				"if the GPU divides differently.",
			GPUHours: assumedMIG, Share: share(assumedMIG),
		})
	}
	// Pods that refer to ResourceClaims on a cluster whose claims are not exported: what they hold is not known.
	if n := len(a.s.Instant["pod_resource_claims"]); n > 0 && a.s.Queries["dra_claim_devices"] == "" {
		out = append(out, BlindSpot{
			Code: "B006", Title: "ResourceClaims that could not be read",
			Detail: fmt.Sprintf("%s to ResourceClaims and kube-state-metrics exports no ResourceClaim, so a GPU handed "+
				"out through Dynamic Resource Allocation is not in this report: not as held, not as idle. Run "+
				"kube-state-metrics 2.21.0 or later with resourceclaims and resourceslices added to its --resources.",
				plural(n, "pod refers", "pods refer")),
		})
	}
	// A model server's signals are a gap only for a server the fleet runs. With none found at all, that is one
	// blind spot, not one for every signal of every server.
	running := map[string]bool{}
	for _, p := range a.f.Pods {
		if p.Engine != nil {
			running[p.Engine.Kind] = true
		}
	}
	notes := append(append([]string{}, a.f.Notes...), a.s.Notes...)
	serverless := false
	for _, n := range notes {
		if strings.Contains(n, "skipped") {
			if optionalSignal(n) {
				continue
			}
			if kind := serverOf(n); kind != "" && !running[kind] {
				serverless = serverless || len(running) == 0
				continue
			}
		}
		out = append(out, BlindSpot{Code: "B005", Title: "Collection gap", Detail: n})
	}
	if serverless {
		out = append(out, BlindSpot{
			Code: "B005", Title: "Collection gap",
			Detail: "no model server metrics: Prometheus has none from " + fleet.EngineNames() + ", so the serving " +
				"rules had nothing to read and no model is priced; fine for a fleet that serves no models",
		})
	}
	if out == nil {
		out = []BlindSpot{}
	}
	return out
}

// optionalSignal reports whether a skipped-signal note is about a source many clusters do not run, which is not
// worth a blind spot of its own: OpenCost, sleep mode or power, or ResourceClaims on a cluster that hands out no
// GPU through Dynamic Resource Allocation; or about unschedulable pods and terminated containers, whose metrics
// exist only while there is one.
func optionalSignal(note string) bool {
	for _, p := range []string{"opencost_", "vllm_awake", "gpu_power_watts", "node_labels", "pod_gpu_unschedulable", "pod_restarts", "pod_last_terminated", "dra_", "node_dra_", "pod_resource_claims"} {
		if strings.HasPrefix(note, p) {
			return true
		}
	}
	return false
}

// serverOf names the model server a signal's note is about, or "" for a signal of no model server.
func serverOf(note string) string {
	for _, e := range fleet.Engines {
		if strings.HasPrefix(note, e.Kind+"_") {
			return e.Kind
		}
	}
	return ""
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		if k == "" {
			k = "(no node)"
		}
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func list(xs []string, max int) string {
	if len(xs) <= max {
		return strings.Join(xs, ", ")
	}
	return strings.Join(xs[:max], ", ") + fmt.Sprintf(" and %d more", len(xs)-max)
}
