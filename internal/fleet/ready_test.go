package fleet

import (
	"testing"
	"time"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
)

func TestAttachReady(t *testing.T) {
	w, err := snapshot.PlanWindow(4*time.Hour, time.Hour, time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	at := func(i int) int64 { return w.Start.Add(time.Duration(i) * time.Hour).UnixMilli() }
	s := snapshot.New("test", "synthetic", w)
	// The pod holds 2 GPUs at steps 0 to 3 and 4 at step 4.
	s.Range["pod_gpu_requests"] = []prom.Series{{
		Labels: prom.Labels{"namespace": "ml", "pod": "a", "node": "n1", "resource": "nvidia_com_gpu"},
		Points: []prom.Point{{T: at(0), V: 2}, {T: at(1), V: 2}, {T: at(2), V: 2}, {T: at(3), V: 2}, {T: at(4), V: 4}},
	}, {
		Labels: prom.Labels{"namespace": "ml", "pod": "unreported", "node": "n1", "resource": "nvidia_com_gpu"},
		Points: []prom.Point{{T: at(0), V: 1}},
	}}
	s.Range["pod_ready"] = []prom.Series{
		// Not ready at steps 0 and 1, no sample at 2, ready from 3. A second replica of kube-state-metrics lags a
		// step behind: ready when either says so.
		{Labels: prom.Labels{"namespace": "ml", "pod": "a"}, Points: []prom.Point{{T: at(0), V: 0}, {T: at(1), V: 0}, {T: at(3), V: 1}, {T: at(4), V: 1}}},
		{Labels: prom.Labels{"namespace": "ml", "pod": "a"}, Points: []prom.Point{{T: at(0), V: 0}, {T: at(1), V: 0}, {T: at(3), V: 0}, {T: at(4), V: 1}}},
		// A pod that requested no GPU is not the fleet's.
		{Labels: prom.Labels{"namespace": "ml", "pod": "cpu-only"}, Points: []prom.Point{{T: at(0), V: 0}}},
	}
	f := Build(s)
	r := f.Pods[PodKey{"ml", "a"}].Readiness
	if r == nil {
		t.Fatal("no readiness")
	}
	if r.KnownHours != 4 || r.NotReadyHours != 2 || !r.EverReady {
		t.Errorf("readiness = %+v", r)
	}
	// 4 of the 12 GPU-steps the pod held.
	if got, want := r.Share, 4.0/12; got < want-1e-9 || got > want+1e-9 {
		t.Errorf("share = %v, want %v", got, want)
	}
	if len(r.NotReady) != 2 || r.NotReady[0] != at(0) || r.NotReady[1] != at(1) {
		t.Errorf("not ready at %v", r.NotReady)
	}
	if f.Pods[PodKey{"ml", "unreported"}].Readiness != nil {
		t.Error("a pod kube-state-metrics did not report has no readiness")
	}
}
