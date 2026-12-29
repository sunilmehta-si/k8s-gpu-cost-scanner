package fleet

import (
	"math"
	"strings"
	"testing"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
)

func TestAttachDCGM(t *testing.T) {
	s, ts := newSnap(t)
	s.Range["pod_gpu_requests"] = []prom.Series{
		{Labels: prom.Labels{"namespace": "ml", "pod": "llama-0", "node": "n1", "resource": "nvidia_com_gpu"}, Points: points(ts, 2, 2, 2, 2, nan)},
	}
	gpuLabels := func(uuid, idx string, extra prom.Labels) prom.Labels {
		l := prom.Labels{"UUID": uuid, "gpu": idx, "Hostname": "n1", "modelName": "NVIDIA H100 80GB HBM3",
			// The scrape's own target labels name the exporter pod; the workload pod is exported_*.
			"namespace": "gpu-operator", "pod": "nvidia-dcgm-exporter-x1"}
		for k, v := range extra {
			l[k] = v
		}
		return l
	}
	mappedTo := prom.Labels{"exported_namespace": "ml", "exported_pod": "llama-0"}
	s.Range["gpu_activity"] = []prom.Series{
		{Labels: gpuLabels("GPU-a", "0", mappedTo), Points: points(ts, 0.2, 0.4, 0.6, 0.8, 0.9)},
		{Labels: gpuLabels("GPU-b", "1", mappedTo), Points: points(ts, 0.0, 0.0, 0.2, nan, 0.9)},
		{Labels: gpuLabels("GPU-c", "2", nil), Points: points(ts, 0, 0, 0, 0, 0)},
	}
	s.Instant["gpu_memory_total_bytes"] = []prom.Sample{{Labels: prom.Labels{"UUID": "GPU-a"}, Value: 80e9}}
	s.Range["gpu_memory_used_bytes"] = []prom.Series{{Labels: prom.Labels{"UUID": "GPU-a"}, Points: points(ts, 40e9, 72e9)}}
	// Power comes as one sample for each pair of GPU and pod: GPU-b drew 120 W while it was llama-0's and 40 W
	// with no pod on it, and the 40 W are not the pod's.
	s.Instant["gpu_power_watts"] = []prom.Sample{
		{Labels: gpuLabels("GPU-a", "0", mappedTo), Value: 300},
		{Labels: gpuLabels("GPU-b", "1", mappedTo), Value: 120},
		{Labels: gpuLabels("GPU-b", "1", nil), Value: 40},
		{Labels: gpuLabels("GPU-c", "2", nil), Value: 35},
	}

	f := Build(s)
	u := f.Pods[PodKey{"ml", "llama-0"}].Usage
	// Held at the first four steps; the last point (0.9) is after the pod stopped and does not count.
	// Step averages: 0.1, 0.2, 0.4, 0.8 (GPU-b has no value at step 4).
	if u.Activity.N != 4 || !close(u.Activity.Avg, 0.375) || u.Activity.Max != 0.8 {
		t.Errorf("activity = %+v", u.Activity)
	}
	if u.Coverage != 1 || u.GPUs != 2 || u.PowerWatts != 420 || !close(u.MemoryPeak, 0.9) {
		t.Errorf("usage = %+v", u)
	}
	// Each GPU on its own: GPU-a ran at 0.2 to 0.8, GPU-b did next to nothing and missed one step of four.
	if len(u.PerGPU) != 2 || u.PerGPU[0].UUID != "GPU-a" || u.PerGPU[0].Activity.Max != 0.8 || u.PerGPU[0].Coverage != 1 ||
		u.PerGPU[1].UUID != "GPU-b" || u.PerGPU[1].Activity.Max != 0.2 || u.PerGPU[1].Coverage != 0.75 || !close(u.PerGPU[0].MemoryPeak, 0.9) {
		t.Errorf("per GPU = %+v", u.PerGPU)
	}
	if len(f.GPUs) != 3 {
		t.Fatalf("gpus = %d", len(f.GPUs))
	}
	var spare *GPU
	for _, g := range f.GPUs {
		if g.UUID == "GPU-c" {
			spare = g
		}
	}
	if spare == nil || spare.Pod != nil || spare.Node != "n1" || spare.Product != "h100-80gb" {
		t.Errorf("unassigned GPU = %+v", spare)
	}
}

func TestDCGMWithoutPodMappingSaysSo(t *testing.T) {
	s, ts := newSnap(t)
	s.Range["pod_gpu_requests"] = []prom.Series{
		{Labels: prom.Labels{"namespace": "ml", "pod": "a", "resource": "nvidia_com_gpu"}, Points: points(ts, 1, 1)},
	}
	s.Range["gpu_activity"] = []prom.Series{
		{Labels: prom.Labels{"UUID": "GPU-a", "namespace": "gpu-operator", "pod": "nvidia-dcgm-exporter-x1"}, Points: points(ts, 0.5, 0.5)},
	}
	f := Build(s)
	if f.Pods[PodKey{"ml", "a"}].Usage.Activity.Measured() {
		t.Error("the exporter's own pod was taken for the workload")
	}
	if !strings.Contains(strings.Join(f.Notes, " "), "pod mapping") {
		t.Errorf("notes = %v", f.Notes)
	}
}

func TestOldPodLabelNames(t *testing.T) {
	if k, ok := podOf(prom.Labels{"pod_namespace": "ml", "pod_name": "x"}); !ok || k != (PodKey{"ml", "x"}) {
		t.Errorf("podOf = %v, %v", k, ok)
	}
}

func close(a, b float64) bool { return a-b < 1e-9 && b-a < 1e-9 }

// A GPU that passed from one pod to another has a power sample for each: neither pod is given the other's.
func TestPowerFollowsThePodThatHeldTheGPU(t *testing.T) {
	s, ts := newSnap(t)
	s.Range["pod_gpu_requests"] = []prom.Series{
		{Labels: prom.Labels{"namespace": "ml", "pod": "a", "node": "n1", "resource": "nvidia_com_gpu"}, Points: points(ts, 1, 1, nan, nan, nan)},
		{Labels: prom.Labels{"namespace": "ml", "pod": "b", "node": "n1", "resource": "nvidia_com_gpu"}, Points: points(ts, nan, nan, 1, 1, 1)},
	}
	on := func(pod string) prom.Labels {
		return prom.Labels{"UUID": "GPU-a", "gpu": "0", "Hostname": "n1", "exported_namespace": "ml", "exported_pod": pod}
	}
	s.Range["gpu_activity"] = []prom.Series{
		{Labels: on("a"), Points: points(ts, 0.9, 0.9, nan, nan, nan)},
		{Labels: on("b"), Points: points(ts, nan, nan, 0.1, 0.1, 0.1)},
	}
	s.Instant["gpu_power_watts"] = []prom.Sample{
		{Labels: on("a"), Value: 350},
		{Labels: on("b"), Value: 70},
		// The same pair scraped by a second Prometheus job is not added twice.
		{Labels: prom.Labels{"UUID": "GPU-a", "exported_namespace": "ml", "exported_pod": "b", "job": "dcgm-2"}, Value: 70},
		// A MIG instance carries the whole GPU's power: it is nobody's.
		{Labels: prom.Labels{"UUID": "GPU-m", "GPU_I_ID": "3", "exported_namespace": "ml", "exported_pod": "a"}, Value: 400},
	}
	f := Build(s)
	if a, b := f.Pods[PodKey{"ml", "a"}].Usage.PowerWatts, f.Pods[PodKey{"ml", "b"}].Usage.PowerWatts; a != 350 || b != 70 {
		t.Errorf("power = %v W and %v W, want 350 and 70", a, b)
	}
}

// A GPU's memory while one pod held it is not the next pod's.
func TestPerGPUMemoryFollowsThePod(t *testing.T) {
	s, ts := newSnap(t)
	s.Range["pod_gpu_requests"] = []prom.Series{
		{Labels: prom.Labels{"namespace": "ml", "pod": "a", "node": "n1", "resource": "nvidia_com_gpu"}, Points: points(ts, 1, 1, nan, nan, nan)},
		{Labels: prom.Labels{"namespace": "ml", "pod": "b", "node": "n1", "resource": "nvidia_com_gpu"}, Points: points(ts, nan, nan, 1, 1, 1)},
	}
	on := func(pod string) prom.Labels {
		return prom.Labels{"UUID": "GPU-a", "gpu": "0", "Hostname": "n1", "exported_namespace": "ml", "exported_pod": pod}
	}
	s.Range["gpu_activity"] = []prom.Series{
		{Labels: on("a"), Points: points(ts, 0.9, 0.9, nan, nan, nan)},
		{Labels: on("b"), Points: points(ts, nan, nan, 0, 0, 0)},
	}
	s.Instant["gpu_memory_total_bytes"] = []prom.Sample{{Labels: prom.Labels{"UUID": "GPU-a"}, Value: 80e9}}
	s.Range["gpu_memory_used_bytes"] = []prom.Series{
		{Labels: on("a"), Points: points(ts, 72e9, 72e9, nan, nan, nan)},
		{Labels: on("b"), Points: points(ts, nan, nan, 0.4e9, 0.4e9, 0.4e9)},
	}
	f := Build(s)
	a, b := f.Pods[PodKey{"ml", "a"}].Usage.PerGPU, f.Pods[PodKey{"ml", "b"}].Usage.PerGPU
	if len(a) != 1 || !close(a[0].MemoryPeak, 0.9) || !a[0].MemoryKnown {
		t.Errorf("pod a = %+v", a)
	}
	if len(b) != 1 || !close(b[0].MemoryPeak, 0.005) || !b[0].MemoryKnown {
		t.Errorf("pod b = %+v", b)
	}
	// And so do the pod's own peak and its count of GPUs, whichever pod had the GPU last.
	if u := f.Pods[PodKey{"ml", "a"}].Usage; !close(u.MemoryPeak, 0.9) || u.GPUs != 1 {
		t.Errorf("pod a: peak %v on %d GPUs, want 0.9 on 1", u.MemoryPeak, u.GPUs)
	}
	if u := f.Pods[PodKey{"ml", "b"}].Usage; !close(u.MemoryPeak, 0.005) || u.GPUs != 1 {
		t.Errorf("pod b: peak %v on %d GPUs, want 0.005 on 1", u.MemoryPeak, u.GPUs)
	}
	// The GPU's own peak still covers the whole window.
	if !close(f.GPUs[0].MemoryPeak, 0.9) {
		t.Errorf("GPU peak = %v", f.GPUs[0].MemoryPeak)
	}
}

// A GPU's activity at the steps no requesting pod held it is kept apart, with the pods the exporter named there.
func TestLooseGPUActivity(t *testing.T) {
	s, ts := newSnap(t)
	s.Range["pod_gpu_requests"] = []prom.Series{
		{Labels: prom.Labels{"namespace": "ml", "pod": "a", "node": "n1", "resource": "nvidia_com_gpu"}, Points: points(ts, 1, 1, nan, nan, nan)},
	}
	exporter := func(extra ...string) prom.Labels {
		l := prom.Labels{"Hostname": "n1", "namespace": "gpu-operator", "pod": "nvidia-dcgm-exporter-x7"}
		for i := 0; i < len(extra); i += 2 {
			l[extra[i]] = extra[i+1]
		}
		return l
	}
	s.Range["gpu_activity"] = []prom.Series{
		// GPU 0: pod a's for two steps, and its series runs one step past the pod; then nobody's, and busy.
		{Labels: exporter("UUID", "GPU-0", "gpu", "0", "exported_namespace", "ml", "exported_pod", "a"), Points: points(ts, 0.9, 0.9, 0.4, nan, nan)},
		{Labels: exporter("UUID", "GPU-0", "gpu", "0"), Points: points(ts, nan, nan, nan, 0.7, 0.8)},
		// GPU 1: held all along by a pod that requested no GPU.
		{Labels: exporter("UUID", "GPU-1", "gpu", "1", "exported_namespace", "dra", "exported_pod", "claimant"), Points: points(ts, 0.6, 0.6, 0.6, 0.6, 0.6)},
		// GPU 2: nobody's, and idle.
		{Labels: exporter("UUID", "GPU-2", "gpu", "2"), Points: points(ts, 0, 0, 0, 0, 0)},
		// A MIG instance is not judged this way.
		{Labels: exporter("UUID", "GPU-3", "gpu", "3", "GPU_I_ID", "1"), Points: points(ts, 0.9, 0.9, 0.9, 0.9, 0.9)},
	}
	f := Build(s)
	byUUID := map[string]*GPU{}
	for _, g := range f.GPUs {
		byUUID[g.UUID] = g
	}
	g0 := byUUID["GPU-0"]
	if len(g0.Loose) != 3 || g0.Loose[ts[0]] != 0 || g0.Loose[ts[2]] != 0.4 || g0.Loose[ts[4]] != 0.8 || len(g0.LoosePods) != 0 {
		t.Errorf("GPU-0 loose = %v, pods %v", g0.Loose, g0.LoosePods)
	}
	if _, held := g0.Loose[ts[1]]; held {
		t.Errorf("GPU-0 is loose at a step pod a held it: %v", g0.Loose)
	}
	g1 := byUUID["GPU-1"]
	if len(g1.Loose) != 5 || len(g1.LoosePods) != 1 || g1.LoosePods[0] != (PodKey{"dra", "claimant"}) {
		t.Errorf("GPU-1 loose = %v, pods %v", g1.Loose, g1.LoosePods)
	}
	// The exporter's own pod is on every series and is never named.
	if g2 := byUUID["GPU-2"]; len(g2.Loose) != 5 || len(g2.LoosePods) != 0 {
		t.Errorf("GPU-2 loose = %v, pods %v", g2.Loose, g2.LoosePods)
	}
	if g3 := byUUID["GPU-3"]; g3.Loose != nil {
		t.Errorf("MIG instance has loose steps: %v", g3.Loose)
	}
}

// A point that is NaN is a step the exporter gave no reading for, as a point that is missing is: Prometheus keeps
// the NaN an exporter writes. It is not a step measured, and it is not a value: one NaN among a pod's steps made
// its activity over the hours NaN, and a report with a NaN in it cannot be written as JSON.
func TestActivityThatIsNotANumberIsNotMeasured(t *testing.T) {
	s, ts := newSnap(t)
	s.Range["pod_gpu_requests"] = []prom.Series{
		{Labels: prom.Labels{"namespace": "ml", "pod": "a", "node": "n1", "resource": "nvidia_com_gpu"}, Points: points(ts, 1, 1, 1, 1, nan)},
	}
	s.Range["node_gpu_allocatable"] = []prom.Series{
		{Labels: prom.Labels{"node": "n1", "resource": "nvidia_com_gpu"}, Points: points(ts, 1, 1, 1, 1, 1)},
	}
	s.Range["gpu_activity"] = []prom.Series{{
		Labels: prom.Labels{"UUID": "GPU-a", "gpu": "0", "Hostname": "n1", "exported_namespace": "ml", "exported_pod": "a"},
		Points: []prom.Point{{T: ts[0], V: 0.2}, {T: ts[1], V: nan}, {T: ts[2], V: math.Inf(1)}, {T: ts[3], V: 0.6}, {T: ts[4], V: nan}},
	}}
	f := Build(s)
	u := f.Pods[PodKey{"ml", "a"}].Usage
	if u.Activity.N != 2 || !close(u.Activity.Avg, 0.4) || u.Coverage != 0.5 {
		t.Errorf("activity = %+v, coverage %v; want the two steps with a reading", u.Activity, u.Coverage)
	}
	if len(u.Steps) != 2 {
		t.Errorf("steps = %v, want the two with a reading", u.Steps)
	}
	if len(u.PerGPU) != 1 || u.PerGPU[0].Activity.N != 2 || u.PerGPU[0].Coverage != 0.5 {
		t.Errorf("per GPU = %+v", u.PerGPU)
	}
	for _, m := range f.Timeline(f.SortedPods()) {
		if math.IsNaN(m.Active) || math.IsInf(m.Active, 0) || math.IsNaN(m.Measured) {
			t.Errorf("the fleet at %d has %v GPUs active of %v measured", m.T, m.Active, m.Measured)
		}
	}
	if g := f.GPUs[0]; len(g.Loose) != 0 {
		t.Errorf("loose = %v: the GPU has no reading at the step no pod held it", g.Loose)
	}
}

// A GPU's power is its average over the window, and one +Inf sample in the window makes that average +Inf. That is
// no power: taken as one, it made the pod's energy infinite, and a report with an infinity in it cannot be written
// as JSON. The pod's power is that of its GPUs that reported one.
func TestInfinitePowerIsNoPower(t *testing.T) {
	s, ts := newSnap(t)
	s.Range["pod_gpu_requests"] = []prom.Series{
		{Labels: prom.Labels{"namespace": "ml", "pod": "a", "node": "n1", "resource": "nvidia_com_gpu"}, Points: points(ts, 2, 2, 2, 2, 2)},
	}
	on := func(uuid, idx string) prom.Labels {
		return prom.Labels{"UUID": uuid, "gpu": idx, "Hostname": "n1", "exported_namespace": "ml", "exported_pod": "a"}
	}
	s.Range["gpu_activity"] = []prom.Series{
		{Labels: on("GPU-a", "0"), Points: points(ts, 0.5, 0.5, 0.5, 0.5, 0.5)},
		{Labels: on("GPU-b", "1"), Points: points(ts, 0.5, 0.5, 0.5, 0.5, 0.5)},
	}
	s.Instant["gpu_power_watts"] = []prom.Sample{
		{Labels: on("GPU-a", "0"), Value: math.Inf(1)},
		{Labels: on("GPU-b", "1"), Value: 120},
	}
	f := Build(s)
	if got := f.Pods[PodKey{"ml", "a"}].Usage.PowerWatts; got != 120 {
		t.Errorf("the pod's power = %v W, want the 120 W of the GPU that reported one", got)
	}
	for _, g := range f.GPUs {
		if want := map[string]float64{"GPU-a": 0, "GPU-b": 120}[g.UUID]; g.PowerWatts != want {
			t.Errorf("%s power = %v W, want %v", g.UUID, g.PowerWatts, want)
		}
	}
}

// A capacity of infinity is no capacity, and NaN is no reading of the memory in use: a pod had a known memory peak of
// 0% from either, which reads as a GPU nothing was loaded on.
func TestMemoryThatIsNoNumberIsNotKnown(t *testing.T) {
	inf := math.Inf(1)
	for name, c := range map[string]struct {
		total float64
		used  []float64
		known bool
		peak  float64
	}{
		"a capacity of infinity": {inf, []float64{40e9, 72e9}, false, 0},
		"a capacity of NaN":      {nan, []float64{40e9, 72e9}, false, 0},
		"no reading":             {80e9, []float64{nan, nan}, false, 0},
		"one reading of three":   {80e9, []float64{nan, 40e9, inf}, true, 0.5},
	} {
		s, ts := newSnap(t)
		s.Range["pod_gpu_requests"] = []prom.Series{{Labels: prom.Labels{"namespace": "ml", "pod": "a", "node": "n1", "resource": "nvidia_com_gpu"}, Points: points(ts, 1, 1, 1)}}
		l := prom.Labels{"UUID": "GPU-a", "gpu": "0", "Hostname": "n1", "exported_namespace": "ml", "exported_pod": "a"}
		s.Range["gpu_activity"] = []prom.Series{{Labels: l, Points: points(ts, 0.1, 0.1, 0.1)}}
		s.Instant["gpu_memory_total_bytes"] = []prom.Sample{{Labels: l, Value: c.total}}
		var used []prom.Point
		for i, v := range c.used {
			used = append(used, prom.Point{T: ts[i], V: v})
		}
		s.Range["gpu_memory_used_bytes"] = []prom.Series{{Labels: l, Points: used}}
		u := Build(s).Pods[PodKey{"ml", "a"}].Usage
		if len(u.PerGPU) != 1 || u.PerGPU[0].MemoryKnown != c.known || !close(u.PerGPU[0].MemoryPeak, c.peak) || !close(u.MemoryPeak, c.peak) {
			t.Errorf("%s: usage = %+v, want known %v and a peak of %v", name, u, c.known, c.peak)
		}
	}
}

// The exporter scraped by two Prometheus jobs gives each GPU two series. They are one GPU's readings: a GPU
// measured at two of five steps is not measured for 80% of the pod's time, and one of the pod's two GPUs does not
// count twice in its average.
func TestAGPUScrapedTwiceIsMeasuredOnce(t *testing.T) {
	s, ts := newSnap(t)
	s.Range["pod_gpu_requests"] = []prom.Series{
		{Labels: prom.Labels{"namespace": "ml", "pod": "a", "node": "n1", "resource": "nvidia_com_gpu"}, Points: points(ts, 2, 2, 2, 2, 2)},
	}
	on := func(uuid, idx, job string) prom.Labels {
		return prom.Labels{"UUID": uuid, "gpu": idx, "Hostname": "n1", "exported_namespace": "ml", "exported_pod": "a", "job": job}
	}
	s.Range["gpu_activity"] = []prom.Series{
		{Labels: on("GPU-a", "0", "dcgm"), Points: points(ts, 0.9, 0.9, 0.9, 0.9, 0.9)},
		{Labels: on("GPU-b", "1", "dcgm"), Points: points(ts, 0, 0, nan, nan, nan)},
		{Labels: on("GPU-b", "1", "dcgm-2"), Points: points(ts, 0, 0, nan, nan, nan)},
	}
	u := Build(s).Pods[PodKey{"ml", "a"}].Usage
	if len(u.PerGPU) != 2 || !close(u.PerGPU[1].Coverage, 0.4) || u.PerGPU[1].Activity.N != 2 {
		t.Errorf("per GPU = %+v, want the second measured for 0.4 of the time", u.PerGPU)
	}
	if !close(u.Steps[ts[0]], 0.45) {
		t.Errorf("activity at the first step = %v, want the two GPUs' average, 0.45", u.Steps[ts[0]])
	}
}

// A StatefulSet's pod replaced under the same name may get another of the node's GPUs: one GPU at a time, 300 W for
// two steps and 100 W for three. Its draw is 180 W, not the two GPUs' 400.
func TestPowerOfAPodThatChangedGPUs(t *testing.T) {
	s, ts := newSnap(t)
	s.Range["pod_gpu_requests"] = []prom.Series{
		{Labels: prom.Labels{"namespace": "ml", "pod": "llama-0", "node": "n1", "resource": "nvidia_com_gpu"}, Points: points(ts, 1, 1, 1, 1, 1)},
	}
	on := func(uuid, idx string) prom.Labels {
		return prom.Labels{"UUID": uuid, "gpu": idx, "Hostname": "n1", "exported_namespace": "ml", "exported_pod": "llama-0"}
	}
	s.Range["gpu_activity"] = []prom.Series{
		{Labels: on("GPU-a", "0"), Points: points(ts, 0.9, 0.9, nan, nan, nan)},
		{Labels: on("GPU-b", "1"), Points: points(ts, nan, nan, 0.2, 0.2, 0.2)},
	}
	s.Instant["gpu_power_watts"] = []prom.Sample{{Labels: on("GPU-a", "0"), Value: 300}, {Labels: on("GPU-b", "1"), Value: 100}}
	if got := Build(s).Pods[PodKey{"ml", "llama-0"}].Usage.PowerWatts; !close(got, 180) {
		t.Errorf("power = %v W, want 180", got)
	}
	// A pod that holds both GPUs all along, one of them measured less often, draws both GPUs' power.
	for i := range s.Range["pod_gpu_requests"][0].Points {
		s.Range["pod_gpu_requests"][0].Points[i].V = 2
	}
	if got := Build(s).Pods[PodKey{"ml", "llama-0"}].Usage.PowerWatts; !close(got, 400) {
		t.Errorf("power of two GPUs = %v W, want 400", got)
	}
}
