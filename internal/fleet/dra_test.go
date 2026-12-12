package fleet

import (
	"math"
	"testing"
	"time"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
)

// draWorld is a 4-hour window sampled hourly (5 points) to build claims in.
type draWorld struct {
	s  *snapshot.Snapshot
	ts []int64
}

func newDRAWorld(t *testing.T) *draWorld {
	t.Helper()
	w, err := snapshot.PlanWindow(4*time.Hour, time.Hour, time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	d := &draWorld{s: snapshot.New("test", "synthetic", w)}
	for i := 0; i <= 4; i++ {
		d.ts = append(d.ts, w.Start.Add(time.Duration(i)*time.Hour).UnixMilli())
	}
	return d
}

// points is a value of 1 at each of the steps from..to.
func (d *draWorld) points(from, to int) []prom.Point {
	var out []prom.Point
	for i := from; i <= to; i++ {
		out = append(out, prom.Point{T: d.ts[i], V: 1})
	}
	return out
}

// device records that a claim held a device of a node over steps from..to.
func (d *draWorld) device(ns, claim, node, device string, from, to int) {
	d.s.Range["dra_claim_devices"] = append(d.s.Range["dra_claim_devices"], prom.Series{
		Labels: prom.Labels{"namespace": ns, "resourceclaim": claim, "pool": node, "device": device}, Points: d.points(from, to),
	})
}

// reserved records that a claim was reserved for a running pod over steps from..to.
func (d *draWorld) reserved(ns, claim, pod, node string, from, to int) {
	l := prom.Labels{"namespace": ns, "resourceclaim": claim, "pod": pod}
	if node != "" {
		l["node"] = node
	}
	d.s.Range["dra_claim_pods"] = append(d.s.Range["dra_claim_pods"], prom.Series{Labels: l, Points: d.points(from, to)})
}

func TestPodsFromResourceClaims(t *testing.T) {
	d := newDRAWorld(t)
	// A pod with two whole GPUs through one claim, all five steps.
	d.device("ml", "llama-0-gpus-x7k2p", "n1", "gpu-0", 0, 4)
	d.device("ml", "llama-0-gpus-x7k2p", "n1", "gpu-1", 0, 4)
	d.reserved("ml", "llama-0-gpus-x7k2p", "llama-0", "n1", 0, 4)
	// Two pods sharing one claim of one GPU from step 2 on: half a GPU each. The first has it alone before.
	d.device("ml", "shared-gpu", "n1", "gpu-2", 0, 4)
	d.reserved("ml", "shared-gpu", "embed-a", "n1", 0, 4)
	d.reserved("ml", "shared-gpu", "embed-b", "n1", 2, 4)
	// A MIG device, and no node on the pod's series: the pool names it.
	d.device("dev", "nb-claim", "n2", "gpu-0-mig-1g24gb-19-0", 0, 4)
	d.reserved("dev", "nb-claim", "notebook", "", 0, 4)
	// A claim that stays allocated after its pod is gone at step 2: nobody holds the GPU from then on.
	d.device("batch", "job-claim", "n2", "gpu-1", 0, 4)
	d.reserved("batch", "job-claim", "job-x", "n2", 0, 1)
	// A claim on another driver's device, and a claim nobody runs on: neither is a GPU pod.
	d.device("net", "nic-claim", "n2", "channel-0", 0, 4)
	d.reserved("net", "nic-claim", "router", "n2", 0, 4)
	d.device("ml", "orphan", "n1", "gpu-3", 0, 4)

	f := Build(d.s)
	if len(f.Pods) != 5 {
		t.Fatalf("pods = %v", f.Pods)
	}
	check := func(ns, name, node, resource string, count, hours, running float64, claims ...string) {
		t.Helper()
		p := f.Pods[PodKey{ns, name}]
		if p == nil {
			t.Fatalf("no pod %s/%s", ns, name)
		}
		if len(p.Allocations) != 1 {
			t.Fatalf("%s allocations = %+v", name, p.Allocations)
		}
		a := p.Allocations[0]
		if p.Node != node || a.Resource != resource || math.Abs(a.Count-count) > 1e-9 || math.Abs(a.Hours-hours) > 1e-9 || p.RunningHours != running {
			t.Errorf("%s on %s: %+v, running %v h", name, p.Node, a, p.RunningHours)
		}
		if len(p.Claims) != len(claims) || (len(claims) > 0 && p.Claims[0] != claims[0]) {
			t.Errorf("%s claims = %v", name, p.Claims)
		}
	}
	check("ml", "llama-0", "n1", "nvidia_com_gpu", 2, 10, 5, "llama-0-gpus-x7k2p")
	// Alone for 2 steps, half for 3.
	check("ml", "embed-a", "n1", "nvidia_com_gpu", 1, 3.5, 5, "shared-gpu")
	check("ml", "embed-b", "n1", "nvidia_com_gpu", 0.5, 1.5, 3, "shared-gpu")
	check("dev", "notebook", "n2", "nvidia_com_mig_1g_24gb", 1, 5, 5, "nb-claim")
	check("batch", "job-x", "n2", "nvidia_com_gpu", 1, 2, 2, "job-claim")
	if p := f.Pods[PodKey{"dev", "notebook"}]; p.Allocations[0].MIG == nil || p.Allocations[0].MIG.Profile != "1g.24gb" || p.GPUs() != 0 {
		t.Errorf("notebook = %+v", p.Allocations[0])
	}
	// The shared GPU is one GPU at every step, whoever holds it.
	for _, ts := range d.ts {
		a, b := f.Pods[PodKey{"ml", "embed-a"}].held[ts], f.Pods[PodKey{"ml", "embed-b"}].held[ts]
		if a+b != 1 {
			t.Errorf("shared GPU at %d: %v + %v", ts, a, b)
		}
	}
}

// A cluster that meets nvidia.com/gpu requests through DRA shows a pod twice: as a request, and as the claim the
// scheduler made for it. They are the same GPUs.
func TestClaimForARequestIsNotCountedTwice(t *testing.T) {
	d := newDRAWorld(t)
	d.s.Range["pod_gpu_requests"] = []prom.Series{{
		Labels: prom.Labels{"namespace": "ml", "pod": "llama-0", "node": "n1", "resource": "nvidia_com_gpu"},
		Points: []prom.Point{{T: d.ts[0], V: 2}, {T: d.ts[1], V: 2}, {T: d.ts[2], V: 2}, {T: d.ts[3], V: 2}, {T: d.ts[4], V: 2}},
	}}
	d.device("ml", "llama-0-extended-resources-abc", "n1", "gpu-0", 0, 4)
	d.device("ml", "llama-0-extended-resources-abc", "n1", "gpu-1", 0, 4)
	d.reserved("ml", "llama-0-extended-resources-abc", "llama-0", "n1", 0, 4)
	// A second pod requests one GPU and also holds two more through a claim of its own: three in all.
	d.s.Range["pod_gpu_requests"] = append(d.s.Range["pod_gpu_requests"], prom.Series{
		Labels: prom.Labels{"namespace": "ml", "pod": "mixed", "node": "n1", "resource": "nvidia_com_gpu"},
		Points: []prom.Point{{T: d.ts[0], V: 1}, {T: d.ts[1], V: 1}},
	})
	for _, dev := range []string{"gpu-2", "gpu-3", "gpu-4"} {
		d.device("ml", "mixed-claim", "n1", dev, 0, 1)
	}
	d.reserved("ml", "mixed-claim", "mixed", "n1", 0, 1)
	before := len(d.s.Range["pod_gpu_requests"])

	f := Build(d.s)
	p := f.Pods[PodKey{"ml", "llama-0"}]
	hours := 0.0
	for _, a := range p.Allocations {
		hours += a.Hours
	}
	if hours != 10 || p.GPUs() != 2 || len(p.Claims) != 1 {
		t.Errorf("llama-0: %v GPU-hours, %v GPUs, claims %v: %+v", hours, p.GPUs(), p.Claims, p.Allocations)
	}
	p = f.Pods[PodKey{"ml", "mixed"}]
	hours = 0
	for _, a := range p.Allocations {
		hours += a.Hours
	}
	if hours != 6 || p.GPUs() != 3 || p.whole[d.ts[0]] != 3 {
		t.Errorf("mixed: %v GPU-hours, %v GPUs: %+v", hours, p.GPUs(), p.Allocations)
	}
	if len(d.s.Range["pod_gpu_requests"]) != before {
		t.Error("building the fleet changed the snapshot")
	}
}
