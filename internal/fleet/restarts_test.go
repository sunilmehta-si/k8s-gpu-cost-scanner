package fleet

import (
	"testing"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
)

func TestAttachRestarts(t *testing.T) {
	s, ts := newSnap(t)
	for _, pod := range []string{"loop", "steady", "sidecar"} {
		s.Range["pod_gpu_requests"] = append(s.Range["pod_gpu_requests"], prom.Series{
			Labels: prom.Labels{"namespace": "ml", "pod": pod, "node": "n1", "resource": "nvidia_com_gpu"},
			Points: points(ts, 1, 1, 1, 1, 1),
		})
	}
	at := func(pod string) prom.Labels { return prom.Labels{"namespace": "ml", "pod": pod} }
	reason := func(pod, r string) prom.Sample {
		return prom.Sample{Labels: prom.Labels{"namespace": "ml", "pod": pod, "reason": r}, Value: 1}
	}
	s.Instant["pod_restarts"] = []prom.Sample{
		{Labels: at("loop"), Value: 12.04}, // increase() extrapolates
		{Labels: at("sidecar"), Value: 1},
		{Labels: at("gone"), Value: 40}, // not a GPU pod of this window
		{Labels: at("steady"), Value: nan},
	}
	s.Instant["pod_last_terminated"] = []prom.Sample{
		reason("loop", "Error"), reason("loop", "OOMKilled"),
		reason("sidecar", "Completed"), reason("sidecar", "Error"),
		reason("steady", "Completed"),
		reason("gone", "OOMKilled"),
	}
	f := Build(s)
	for pod, want := range map[string]struct {
		n      float64
		reason string
	}{
		"loop":    {12, "OOMKilled, Error"},
		"sidecar": {1, "Error"},
		"steady":  {0, "Completed"},
	} {
		p := f.Pods[PodKey{"ml", pod}]
		if p.Restarts != want.n || p.LastTerminated != want.reason {
			t.Errorf("%s: %v restarts, last terminated %q; want %v, %q", pod, p.Restarts, p.LastTerminated, want.n, want.reason)
		}
	}
	if len(f.Pods) != 3 {
		t.Errorf("pods = %d: a pod with restarts and no GPU request was added", len(f.Pods))
	}
}
