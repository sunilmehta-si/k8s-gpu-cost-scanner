package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
	"io"
	"strings"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/fleet"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/gpu"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
)

// check is one line of the doctor's report.
type check struct {
	status string // ok, warn, fail or skip
	text   string
	fix    string
}

func runDoctor(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var conn connFlags
	conn.register(fs)
	snapPath := fs.String("snapshot", "", "check a recorded snapshot instead of querying Prometheus")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return usageError{err}
	}
	if fs.NArg() > 0 {
		return usagef("unexpected argument %q", fs.Arg(0))
	}
	var snap *snapshot.Snapshot
	var err error
	if *snapPath != "" {
		if err := checkOffline(fs); err != nil {
			return err
		}
		snap, err = snapshot.Read(*snapPath)
	} else {
		snap, err = conn.collectSnapshot(ctx, stderr, false)
	}
	if err != nil {
		return err
	}
	checks := diagnose(snap, fleet.Build(snap))
	fmt.Fprintf(stdout, "gpucost doctor · %s · %s window\n\n", snap.Source, snap.Window.LengthText())
	failed := 0
	for _, c := range checks {
		mark := map[string]string{"ok": "✓", "warn": "!", "fail": "✗", "skip": "-"}[c.status]
		fmt.Fprintf(stdout, "  %s %s\n", mark, c.text)
		if c.fix != "" {
			for _, line := range wrapText(c.fix, 92) {
				fmt.Fprintf(stdout, "      %s\n", line)
			}
		}
		if c.status == "fail" {
			failed++
		}
	}
	if failed > 0 {
		fmt.Fprintf(stdout, "\n%d required source missing or incomplete: gpucost scan would miss waste.\n", failed)
		return exitErr{fmt.Errorf("%d checks failed", failed), exitError}
	}
	fmt.Fprintf(stdout, "\nReady: gpucost scan has what it needs.\n")
	return nil
}

// askAgain goes with a query that failed; the server's own error is among the notes at the end.
const askAgain = "Its error is below. A query over too many samples passes with a shorter --window or a longer --step."

// diagnose says, source by source, what the snapshot has and what is missing, and how to fix it.
func diagnose(s *snapshot.Snapshot, f *fleet.Fleet) []check {
	var out []check
	add := func(status, text, fix string) { out = append(out, check{status, text, fix}) }

	// kube-state-metrics.
	switch {
	case failedQuery(s, "pod_gpu_requests"):
		add("fail", "kube-state-metrics: the pods' GPU requests could not be read: the query failed", askAgain)
	case len(f.Pods) > 0:
		add("ok", fmt.Sprintf("kube-state-metrics: GPU requests for %s on %s", count(len(f.Pods), "pod"), count(len(f.Nodes), "node")), "")
	case s.Has("kube_pod_container_resource_requests"):
		add("warn", "kube-state-metrics: running, but no pod requested nvidia.com/gpu in the window",
			"If GPU pods ran, check their resource name: gpucost counts nvidia.com/gpu and nvidia.com/mig-* requests.")
	default:
		add("fail", "kube-state-metrics: no kube_pod_container_resource_requests",
			"Install kube-state-metrics (it comes with kube-prometheus-stack) and scrape it. Without it gpucost cannot tell which pods held GPUs.")
	}
	if len(f.Pods) > 0 {
		owned := 0
		for _, p := range f.Pods {
			if p.Workload.Kind != "Pod" {
				owned++
			}
		}
		if owned == 0 {
			add("warn", "kube-state-metrics: no pod owners, so findings name pods instead of Deployments",
				"Scrape kube_pod_owner and kube_replicaset_owner; both are on by default in kube-state-metrics.")
		} else {
			add("ok", "kube-state-metrics: workload found for "+podsOf(owned, len(f.Pods)), "")
		}
	}
	if len(s.Range["node_gpu_allocatable"]) == 0 && len(s.Range["node_dra_devices"]) == 0 {
		add("warn", "kube-state-metrics: no allocatable GPUs per node, so GPUs no pod requested cannot be found",
			"Scrape kube_node_status_allocatable; it is on by default.")
	}
	poolChecks := diagnosePools(f)
	for _, c := range poolChecks {
		if c.status == "ok" {
			out = append(out, c)
		}
	}
	if len(f.Pods) > 0 {
		if failedQuery(s, "pod_restarts") {
			add("warn", "kube-state-metrics: container restarts could not be read: the query failed", askAgain)
		} else if _, ok := s.Queries["pod_restarts"]; ok {
			looping := 0
			for _, p := range f.Pods {
				if p.Restarts >= analyze.Defaults().RestartLoop {
					looping++
				}
			}
			if looping > 0 {
				add("ok", fmt.Sprintf("kube-state-metrics: container restarts counted; %s restarted %.0f times or more in the window", pods(looping), analyze.Defaults().RestartLoop), "")
			} else {
				add("ok", "kube-state-metrics: container restarts counted; no GPU pod is in a restart loop", "")
			}
		} else {
			add("skip", "kube-state-metrics: no container restart counts, so pods that crash-loop on their GPUs (GPU011) are reported as idle instead",
				"Scrape kube_pod_container_status_restarts_total; it is on by default in kube-state-metrics.")
		}
	}

	if len(f.Pods) > 0 {
		if failedQuery(s, "pod_ready") {
			add("warn", "kube-state-metrics: pod readiness could not be read: the query failed", askAgain)
		} else if _, ok := s.Queries["pod_ready"]; ok {
			waiting := 0
			for _, p := range f.Pods {
				if r := p.Readiness; r != nil && r.NotReadyHours >= analyze.Defaults().MinHours && r.NotReadyHours > 0 {
					waiting++
				}
			}
			if waiting > 0 {
				add("ok", fmt.Sprintf("kube-state-metrics: pod readiness reported; %s held GPUs while not Ready for %g hour or more", pods(waiting), analyze.Defaults().MinHours), "")
			} else {
				add("ok", "kube-state-metrics: pod readiness reported; no GPU pod stayed not Ready", "")
			}
		} else {
			add("skip", "kube-state-metrics: no pod readiness, so pods that hold GPUs while not Ready (GPU013) are reported as idle instead",
				"Scrape kube_pod_status_ready; it is on by default in kube-state-metrics.")
		}
	}

	out = append(out, diagnoseDRA(s, f)...)

	// DCGM exporter.
	activity := s.Queries["gpu_activity"]
	hasActivity := len(s.Range["gpu_activity"]) > 0
	switch {
	case failedQuery(s, "gpu_activity"):
		add("fail", "DCGM exporter: its GPU activity could not be read: the query failed", askAgain)
	case !hasActivity && activity != "":
		add("fail", "DCGM exporter: no GPU activity in the window, though its metrics exist",
			"Check that dcgm-exporter ran and was scraped over the window. Without its activity no idle GPU can be found.")
	case !hasActivity:
		add("fail", "DCGM exporter: no GPU activity metrics",
			"Install NVIDIA's dcgm-exporter (the GPU Operator runs it) and scrape it. Without it no idle GPU can be found.")
	case strings.Contains(activity, "UTIL_RATIO") && strings.Contains(activity, "GR_ENGINE"):
		add("ok", "DCGM exporter 4.9 or later: graphics-engine activity (DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO)", "")
	case strings.Contains(activity, "GR_ENGINE"):
		add("ok", "DCGM exporter before 4.9: graphics-engine activity (DCGM_FI_PROF_GR_ENGINE_ACTIVE)", "")
	case activity == "":
		add("ok", "DCGM exporter: GPU activity found", "")
	default:
		add("warn", "DCGM exporter: only the coarse GPU utilization field, which counts any running kernel as busy",
			"Enable the profiling field DCGM_FI_PROF_GR_ENGINE_ACTIVE (DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO from 4.9) in the exporter's metrics list for a truer activity.")
	}
	if hasActivity && len(f.Pods) > 0 {
		total, measured := 0.0, 0.0
		pods := 0
		for _, p := range f.Pods {
			eq, _ := f.GPUEquivalents(p)
			total += eq
			measured += eq * p.Usage.Coverage
			if p.Usage.Activity.Measured() {
				pods++
			}
		}
		share := 0.0
		if total > 0 {
			share = measured / total
		}
		switch {
		case pods == 0:
			add("fail", "DCGM exporter: no GPU tied to a pod",
				"Turn on the exporter's Kubernetes pod mapping (--kubernetes, or kubernetes labels in the 4.9 Helm chart). If its pod labels arrive as exported_pod, gpucost reads them.")
		case share < 0.9:
			add("warn", fmt.Sprintf("DCGM exporter: activity for %s, %.1f%% of GPU-hours", podsOf(pods, len(f.Pods)), share*100),
				"Run the exporter on every GPU node; pods on nodes without it cannot be judged.")
		default:
			add("ok", fmt.Sprintf("DCGM exporter: activity for %s, %.1f%% of GPU-hours", podsOf(pods, len(f.Pods)), share*100), "")
		}
	}

	if hasActivity && len(f.Pods) > 0 {
		powered := 0
		for _, p := range f.Pods {
			if p.Usage.PowerWatts > 0 {
				powered++
			}
		}
		switch {
		case powered > 0:
			add("ok", fmt.Sprintf("DCGM exporter: power draw for %s, so the report gives energy in kWh", podsOf(powered, len(f.Pods))), "")
		default:
			add("skip", "DCGM exporter: no power draw (DCGM_FI_DEV_POWER_USAGE), so the report leaves energy out", "")
		}
	}

	// Serving engines.
	serving := map[string]int{}
	for _, p := range f.Pods {
		if p.Engine != nil {
			serving[p.Engine.Kind]++
		}
	}
	var absent []string
	for _, e := range fleet.Engines {
		switch {
		case serving[e.Kind] > 0:
			add("ok", fmt.Sprintf("%s: serving metrics for %s", e.Name, pods(serving[e.Kind])), "")
		case s.Has(e.Probe):
			add("warn", fmt.Sprintf("%s: metrics found, but not labelled with the pod serving them", e.Name),
				"Scrape the servers with a PodMonitor or ServiceMonitor so each series carries namespace and pod.")
		default:
			absent = append(absent, e.Name)
		}
	}
	switch {
	case len(absent) == len(fleet.Engines):
		add("skip", "Model servers: none found ("+fleet.EngineNames()+"); fine for a fleet that serves no models, but model costs and the serving rules need one", "")
	case len(absent) > 0:
		add("skip", "Not found, and fine if you do not run them: "+strings.Join(absent, ", "), "")
	}

	// Products and prices.
	unknown := 0
	for _, n := range f.Nodes {
		if n.Product == gpu.Unknown {
			unknown++
		}
	}
	if unknown > 0 {
		add("warn", fmt.Sprintf("GPU model unknown on %d of %s", unknown, count(len(f.Nodes), "node")),
			"The DCGM exporter's modelName names it; so does the nvidia.com/gpu.product node label if kube-state-metrics exports it (--metric-labels-allowlist=nodes=[nvidia.com/gpu.product]).")
	}
	// What is optional goes with the rest of what is optional.
	for _, c := range poolChecks {
		if c.status != "ok" {
			out = append(out, c)
		}
	}
	if failedQuery(s, "opencost_gpu_hourly") {
		add("warn", "OpenCost: GPU prices could not be read: the query failed", askAgain)
	} else if s.Has("node_gpu_hourly_cost") {
		add("ok", "OpenCost: GPU prices per node", "")
	} else {
		add("skip", "OpenCost: not found; give prices with --prices or --price, or costs are in GPU-hours", "")
	}
	for _, n := range s.Notes {
		if strings.Contains(n, "query failed") || strings.Contains(n, "warning") {
			add("warn", n, "")
		}
	}
	return out
}

// failedQuery reports whether the signal's query was sent and the server failed it. The snapshot then has the query's
// PromQL and no result, as it has for a metric with no series.
func failedQuery(s *snapshot.Snapshot, signal string) bool {
	for _, n := range s.Notes {
		if strings.HasPrefix(n, signal+": query failed") {
			return true
		}
	}
	return false
}

func wrapText(s string, width int) []string {
	var lines []string
	line := ""
	for _, w := range strings.Fields(s) {
		if line != "" && len(line)+1+len(w) > width {
			lines = append(lines, line)
			line = ""
		}
		if line != "" {
			line += " "
		}
		line += w
	}
	if line != "" {
		lines = append(lines, line)
	}
	return lines
}

// pods counts GPU pods in words: "1 GPU pod", "7 GPU pods".
func pods(n int) string {
	if n == 1 {
		return "1 GPU pod"
	}
	return fmt.Sprintf("%d GPU pods", n)
}

// count is "1 node" or "4 nodes".
func count(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// podsOf is "7 of 10 GPU pods".
func podsOf(n, total int) string {
	if total == 1 {
		return fmt.Sprintf("%d of 1 GPU pod", n)
	}
	return fmt.Sprintf("%d of %d GPU pods", n, total)
}

// diagnoseDRA covers Dynamic Resource Allocation: whether the cluster's ResourceClaims and ResourceSlices reach
// Prometheus, and whether the DCGM exporter names the pods that hold GPUs through claims. It says nothing on a
// cluster with no sign of DRA.
func diagnoseDRA(s *snapshot.Snapshot, f *fleet.Fleet) []check {
	var out []check
	add := func(status, text, fix string) { out = append(out, check{status, text, fix}) }
	const ksm = "Run kube-state-metrics 2.21.0 or later with resourceclaims and resourceslices added to --resources. The flag replaces " +
		"the default list, so name the defaults you use as well, and let its ClusterRole list and watch both in resource.k8s.io."

	referring := len(s.Instant["pod_resource_claims"])
	claims, holders, unmapped := map[[2]string]bool{}, 0, 0
	for _, p := range f.Pods {
		if len(p.Claims) == 0 {
			continue
		}
		holders++
		for _, c := range p.Claims {
			claims[[2]string{p.Key.Namespace, c}] = true
		}
		if !p.Usage.Activity.Measured() {
			unmapped++
		}
	}
	_, read := s.Queries["dra_claim_devices"]
	switch {
	case failedQuery(s, "dra_claim_devices"):
		add("warn", "kube-state-metrics: ResourceClaims could not be read: the query failed", askAgain)
		return out
	case holders > 0:
		add("ok", fmt.Sprintf("kube-state-metrics: ResourceClaims exported; %s GPUs through %s", holdText(holders), count(len(claims), "claim")), "")
	case read:
		add("ok", "kube-state-metrics: ResourceClaims exported; no running pod holds a GPU through one", "")
	case referring > 0:
		add("warn", fmt.Sprintf("kube-state-metrics: %s to ResourceClaims, and no ResourceClaim is exported: a GPU handed out through Dynamic Resource Allocation is not counted",
			referText(referring)), ksm)
		return out
	default:
		return out
	}
	if len(s.Range["node_dra_devices"]) == 0 {
		add("warn", "kube-state-metrics: no ResourceSlices, so GPUs that nodes offer through Dynamic Resource Allocation and no pod claimed cannot be found", ksm)
	} else {
		nodes := 0
		for _, n := range f.Nodes {
			if n.DRA {
				nodes++
			}
		}
		add("ok", fmt.Sprintf("kube-state-metrics: ResourceSlices exported; %s GPUs through them alone", offerText(nodes)), "")
	}
	if unmapped > 0 && len(s.Range["gpu_activity"]) > 0 {
		add("warn", fmt.Sprintf("DCGM exporter: no GPU tied to %s that hold GPUs through ResourceClaims", podsOf(unmapped, holders)),
			"Start dcgm-exporter 4.3.1-4.4.0 or later with --kubernetes-enable-dra (KUBERNETES_ENABLE_DRA=true), and let it read ResourceSlices: "+
				"its support for Dynamic Resource Allocation is off by default.")
	}
	return out
}

func holdText(n int) string {
	if n == 1 {
		return "1 GPU pod holds"
	}
	return fmt.Sprintf("%d GPU pods hold", n)
}

func referText(n int) string {
	if n == 1 {
		return "1 pod refers"
	}
	return fmt.Sprintf("%d pods refer", n)
}

func offerText(n int) string {
	switch n {
	case 0:
		return "no node offers"
	case 1:
		return "1 node offers"
	}
	return fmt.Sprintf("%d nodes offer", n)
}

// diagnosePools says whether node labels name the nodes' pools: what the node pools table and GPU014 read. A fleet
// of one node has no pools to compare, and gets no line.
func diagnosePools(f *fleet.Fleet) []check {
	if len(f.Nodes) < 2 {
		return nil
	}
	pools, pooled, bought := map[string]bool{}, 0, 0
	for _, n := range f.Nodes {
		if n.Pool != "" {
			pools[n.Pool] = true
			pooled++
			if n.Capacity != "" {
				bought++
			}
		}
	}
	if pooled == 0 {
		return []check{{"skip", "Node pools: no node label names a pool, so the report has no node pools table and no pool is judged for spare nodes (GPU014)",
			"To have them, let kube-state-metrics export the labels your nodes carry, with --metric-labels-allowlist=nodes=[...]: " +
				"karpenter.sh/nodepool and karpenter.sh/capacity-type for Karpenter; cloud.google.com/gke-nodepool and cloud.google.com/gke-spot on GKE; " +
				"eks.amazonaws.com/nodegroup and eks.amazonaws.com/capacityType on EKS; kubernetes.azure.com/agentpool and " +
				"kubernetes.azure.com/scalesetpriority on AKS."}}
	}
	text := fmt.Sprintf("kube-state-metrics: node labels name the pool of %d of %s, in %s", pooled, count(len(f.Nodes), "GPU node"), count(len(pools), "pool"))
	switch {
	case bought == pooled:
		text += "; spot or on-demand known for each"
	case bought > 0:
		text += fmt.Sprintf("; spot or on-demand known for %d", bought)
	default:
		text += "; none says whether it is spot or on-demand"
	}
	return []check{{"ok", text, ""}}
}
