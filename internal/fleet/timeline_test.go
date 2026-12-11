package fleet

import (
	"testing"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
)

func TestTimeline(t *testing.T) {
	s, ts := newSnap(t)
	s.Range["node_gpu_allocatable"] = []prom.Series{
		{Labels: prom.Labels{"node": "n1", "resource": "nvidia_com_gpu"}, Points: points(ts, 4, 4, 4, 4, 4)},
		// A second node joins at the third step.
		{Labels: prom.Labels{"node": "n2", "resource": "nvidia_com_gpu"}, Points: points(ts, nan, nan, 2, 2, 2)},
	}
	s.Range["pod_gpu_requests"] = []prom.Series{
		{Labels: prom.Labels{"namespace": "ml", "pod": "a", "node": "n1", "resource": "nvidia_com_gpu"}, Points: points(ts, 2, 2, 2, 2, 2)},
		{Labels: prom.Labels{"namespace": "dev", "pod": "b", "node": "n1", "resource": "nvidia_com_gpu"}, Points: points(ts, nan, 1, 1, nan, nan)},
	}
	gpuOf := func(ns, pod, uuid string) prom.Labels {
		return prom.Labels{"UUID": uuid, "Hostname": "n1", "exported_namespace": ns, "exported_pod": pod}
	}
	s.Range["gpu_activity"] = []prom.Series{
		{Labels: gpuOf("ml", "a", "GPU-0"), Points: points(ts, 1, 1, 0.5, 0.5, nan)},
		{Labels: gpuOf("ml", "a", "GPU-1"), Points: points(ts, 0, 0, 0.5, 0.5, nan)},
		{Labels: gpuOf("dev", "b", "GPU-2"), Points: points(ts, nan, 0.2, 0.8, nan, nan)},
	}
	f := Build(s)
	got := f.Timeline(f.SortedPods())
	want := []Moment{
		{T: ts[0], Offered: 4, Requested: 2, Measured: 2, Active: 1},
		{T: ts[1], Offered: 4, Requested: 3, Measured: 3, Active: 1.2},
		{T: ts[2], Offered: 6, Requested: 3, Measured: 3, Active: 1.8},
		{T: ts[3], Offered: 6, Requested: 2, Measured: 2, Active: 1},
		// The exporter missed the last step: requested, not measured.
		{T: ts[4], Offered: 6, Requested: 2, Measured: 0, Active: 0},
	}
	if len(got) != len(want) {
		t.Fatalf("timeline = %+v", got)
	}
	for i, w := range want {
		g := got[i]
		if g.T != w.T || !close(g.Offered, w.Offered) || !close(g.Requested, w.Requested) || !close(g.Measured, w.Measured) || !close(g.Active, w.Active) {
			t.Errorf("step %d = %+v, want %+v", i, g, w)
		}
	}
	// Limited to one namespace's pods, the nodes are still all there.
	only := f.Timeline([]*Pod{f.Pods[PodKey{"dev", "b"}]})
	if len(only) != 5 || !close(only[1].Requested, 1) || !close(only[1].Active, 0.2) || !close(only[0].Requested, 0) || !close(only[2].Offered, 6) {
		t.Errorf("one pod's timeline = %+v", only)
	}
}

// A time-sliced node's slots and a MIG slice count as their share of a GPU.
func TestTimelineCountsSharesOfAGPU(t *testing.T) {
	s, ts := newSnap(t)
	s.Range["node_gpu_allocatable"] = []prom.Series{
		{Labels: prom.Labels{"node": "shared", "resource": "nvidia_com_gpu"}, Points: points(ts, 8, 8, 8, 8, 8)},
	}
	s.Instant["node_labels"] = []prom.Sample{{Labels: prom.Labels{
		"node": "shared", "label_nvidia_com_gpu_sharing_strategy": "time-slicing", "label_nvidia_com_gpu_replicas": "4",
	}, Value: 1}}
	s.Range["pod_gpu_requests"] = []prom.Series{
		{Labels: prom.Labels{"namespace": "dev", "pod": "nb", "node": "shared", "resource": "nvidia_com_gpu"}, Points: points(ts, 2, 2, 2, 2, 2)},
	}
	f := Build(s)
	got := f.Timeline(f.SortedPods())
	if len(got) != 5 || !close(got[0].Offered, 2) || !close(got[0].Requested, 0.5) {
		t.Errorf("timeline = %+v", got)
	}
}
