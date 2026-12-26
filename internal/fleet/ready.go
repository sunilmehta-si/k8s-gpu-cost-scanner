package fleet

import (
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
)

// Readiness is what kube-state-metrics said about a pod's Ready condition over the steps it held GPUs. A pod that
// is Running and not Ready keeps its GPUs and gets no request from a Service.
type Readiness struct {
	// KnownHours is how long the pod held GPUs with its Ready condition reported, and NotReadyHours how much of
	// that it was not ready.
	KnownHours    float64 `json:"known_hours"`
	NotReadyHours float64 `json:"not_ready_hours"`
	// Share is the part of the pod's GPU time it was not ready for: the GPUs it held at the steps it was not
	// ready, over those it held at every step.
	Share float64 `json:"share"`
	// EverReady is false for a pod that was ready at no step.
	EverReady bool `json:"ever_ready"`
	// NotReady lists the steps the pod was not ready at, in time order, by Unix milliseconds.
	NotReady []int64 `json:"-"`
}

// attachReady reads each pod's Ready condition at the steps it held GPUs.
func (f *Fleet) attachReady(s *snapshot.Snapshot) {
	stepHours := f.Window.StepHours()
	for _, series := range s.Range["pod_ready"] {
		p := f.Pods[PodKey{series.Labels["namespace"], series.Labels["pod"]}]
		if p == nil {
			continue
		}
		if p.ready == nil {
			p.ready = map[int64]bool{}
		}
		for _, pt := range series.Points {
			if isNaN(pt.V) || !p.Held(pt.T) {
				continue
			}
			// Two kube-state-metrics replicas report the pod twice: ready when either says so.
			p.ready[pt.T] = p.ready[pt.T] || pt.V > 0.5
		}
	}
	for _, p := range f.Pods {
		if len(p.ready) == 0 {
			continue
		}
		r := &Readiness{}
		held, notReady := 0.0, 0.0
		// In time order: a pod that shares a GPU holds a part of it, and a sum of parts depends on the order.
		for _, t := range sortedKeys(p.held) {
			v := p.held[t]
			held += v
			ready, known := p.ready[t]
			if !known {
				continue
			}
			r.KnownHours += stepHours
			if ready {
				r.EverReady = true
				continue
			}
			r.NotReadyHours += stepHours
			r.NotReady = append(r.NotReady, t)
			notReady += v
		}
		if held > 0 {
			r.Share = notReady / held
		}
		p.Readiness = r
	}
}
