package analyze

import (
	"fmt"
	"maps"
	"sort"
	"time"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/fleet"
)

// servingGroup is the serving pods of one workload.
type servingGroup struct {
	name string
	ns   string
	pods []*fleet.Pod
}

// servingGroups returns the serving pods in scope grouped by workload, in name order. A pod no controller owns
// is a workload of its own, kept only when bare is true.
func (a *analysis) servingGroups(bare bool) []*servingGroup {
	groups := map[string]*servingGroup{}
	for _, p := range a.pods() {
		if p.Engine == nil || (p.Workload.Kind == "Pod" && !bare) {
			continue
		}
		key := p.Workload.String()
		g := groups[key]
		if g == nil {
			g = &servingGroup{name: key, ns: p.Workload.Namespace}
			groups[key] = g
		}
		g.pods = append(g.pods, p)
	}
	out := make([]*servingGroup, 0, len(groups))
	for _, g := range groups {
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

// stretch is a run of consecutive steps in which no replica of a workload had a request running.
type stretch struct {
	// from and to are Unix milliseconds. A sample stands for the step that ends at it, so a stretch runs from one
	// step before its first idle sample to its last.
	from, to int64
	steps    []int64
}

func (s stretch) hours() float64 { return float64(s.to-s.from) / float64(time.Hour/time.Millisecond) }

// idleStretch flags serving workloads that had traffic, and then no request running on any replica for hours at a
// stretch while their pods kept the GPUs: a model used in working hours and left up all night. Unlike short gaps
// between bursts, which only cost a cold start each to recover, a stretch of hours is recovered by scaling to
// zero once. Each stretch is counted less StretchGrace, for the delay before scaling down and the start after.
func (a *analysis) idleStretch() {
	step := time.Duration(a.f.Window.Step).Milliseconds()
	stepHours := a.f.Window.StepHours()
	if step <= 0 || a.t.IdleStretch <= 0 {
		return
	}
	for _, g := range a.servingGroups(true) {
		stretches := a.stretches(g, step)
		if len(stretches) == 0 {
			continue
		}
		waste := map[fleet.PodKey]float64{}
		// at is the same waste step by step, as shares of the pod's GPUs.
		at := map[fleet.PodKey]map[int64]float64{}
		idleTime, activity, measured := 0.0, 0.0, 0
		for _, s := range stretches {
			idleTime += s.hours()
			for _, p := range g.pods {
				// The stretch is this rule's from the end of its grace, less what an earlier rule counted of it: the
				// hours the pod was not ready in are that rule's.
				held, counted, grace := 0, 0.0, a.t.StretchGrace
				shares := map[int64]float64{}
				for _, t := range s.steps {
					if !p.Held(t) {
						continue
					}
					held++
					past := stepHours - min(grace, stepHours)
					grace -= stepHours - past
					left := a.leftAt(p, t)
					shares[t] = past / stepHours * left
					counted += past * (1 - left)
					if v, ok := p.Usage.Steps[t]; ok {
						activity += v
						measured++
					}
				}
				if h := float64(held)*stepHours - a.t.StretchGrace - counted; h > rounding && p.RunningHours > 0 {
					eq, _ := a.f.GPUEquivalents(p)
					waste[p.Key] += eq / p.RunningHours * h
					if at[p.Key] == nil {
						at[p.Key] = map[int64]float64{}
					}
					maps.Copy(at[p.Key], shares)
				}
			}
		}
		sort.SliceStable(stretches, func(i, j int) bool { return stretches[i].hours() > stretches[j].hours() })
		e := g.pods[0].Engine
		ev := []string{fmt.Sprintf("%s had no request running on any replica for %.1f hours, in %s of %.1f hours or more",
			engineName(e), idleTime, plural(len(stretches), "stretch", "stretches"), a.t.IdleStretch)}
		var spans []string
		for i, s := range stretches {
			if i == 3 {
				spans = append(spans, fmt.Sprintf("and %d more", len(stretches)-3))
				break
			}
			spans = append(spans, spanText(s, a.f.Window.Start))
		}
		ev = append(ev, "idle "+joinList(spans))
		if measured > 0 {
			ev = append(ev, fmt.Sprintf("GPU activity averaged %s in those stretches", pct(activity/float64(measured))))
		}
		if a.t.StretchGrace > 0 {
			ev = append(ev, fmt.Sprintf("counted without the first %.0f minutes of each stretch, for the delay before scaling down and the start after", a.t.StretchGrace*60))
		}
		before := len(a.findings)
		a.claimEach(g, waste, Finding{
			Rule: "GPU008", Slug: "idle-stretch", Title: "Model idle for hours at a stretch",
			Evidence: ev,
			Recommendation: "Scale the model to zero while nothing calls it and back when a request comes: KServe or " +
				"Knative with minReplicas: 0, or a KEDA ScaledObject with minReplicaCount: 0 on the request rate at " +
				"the gateway, or on a cron trigger when the idle hours are the same every day. The first request " +
				"after a stretch waits for the model to load, so check that start time is acceptable.",
		})
		if len(a.findings) > before {
			for _, p := range g.pods {
				a.countSteps(p, at[p.Key], a.findings[before].claims[p.Key])
			}
		}
	}
}

// stretches finds the workload's idle stretches of at least IdleStretch hours. A step counts as idle when every
// replica holding GPUs reported its load, none had a request running and none finished one since the step before. A step an engine did not report, or
// spent in sleep mode (the sleep rule's case), ends a stretch, and so does a gap in the steps. A stretch in which
// the GPUs stayed busy anyway is dropped: something other than this engine was using them.
func (a *analysis) stretches(g *servingGroup, step int64) []stretch {
	seen := map[int64]bool{}
	for _, p := range g.pods {
		for t := range p.Engine.Steps {
			seen[t] = true
		}
	}
	times := make([]int64, 0, len(seen))
	for t := range seen {
		times = append(times, t)
	}
	sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })

	// The workload's replicas that reported no load at all: where one held GPUs, what ran on every replica is not known.
	var silent []*fleet.Pod
	for _, p := range a.pods() {
		if p.Engine == nil && p.Workload == g.pods[0].Workload {
			silent = append(silent, p)
		}
	}
	idle := func(t int64) bool {
		for _, p := range silent {
			if p.Held(t) {
				return false
			}
		}
		for _, p := range g.pods {
			if !p.Held(t) {
				continue
			}
			l, ok := p.Engine.Steps[t]
			if !ok || !l.Idle() || l.Asleep {
				return false
			}
		}
		return true
	}
	var out []stretch
	var cur *stretch
	end := func() {
		if cur == nil {
			return
		}
		s := *cur
		cur = nil
		if under(s.hours(), a.t.IdleStretch) {
			return
		}
		sum, n := 0.0, 0
		for _, t := range s.steps {
			for _, p := range g.pods {
				if v, ok := p.Usage.Steps[t]; ok && p.Held(t) {
					sum += v
					n++
				}
			}
		}
		if n > 0 && sum/float64(n) >= 2*a.t.IdleActivity {
			return
		}
		out = append(out, s)
	}
	for _, t := range times {
		if !idle(t) {
			end()
			continue
		}
		if cur != nil && t != cur.to+step {
			end()
		}
		if cur == nil {
			cur = &stretch{from: t - step}
		}
		cur.steps = append(cur.steps, t)
		cur.to = t
	}
	end()
	return out
}

// claimEach records a finding about a workload that wastes the given GPU-hours of each of its pods, less what an
// earlier rule already counted. Nothing is recorded when less than MinHours is left, or nothing at all.
func (a *analysis) claimEach(g *servingGroup, hours map[fleet.PodKey]float64, fd Finding) {
	take := map[fleet.PodKey]float64{}
	total := 0.0
	for _, p := range g.pods {
		h := hours[p.Key]
		if left := a.unclaimed(p); h > left {
			h = left
		}
		if h > 0 {
			take[p.Key] = h
			total += h
		}
	}
	if under(total, a.t.MinHours) || total <= 0 {
		return
	}
	fd.Target, fd.Namespace = g.name, g.ns
	fd.Priced = true
	fd.claims = take
	var named []*fleet.Pod
	for _, p := range g.pods {
		h := take[p.Key]
		if h <= 0 {
			continue
		}
		named = append(named, p)
		fd.Pods = append(fd.Pods, p.Key.Name)
		a.claimed[p.Key] += h
		fd.WasteGPUHours += h
		c, ok := a.cost(p.Node, h)
		fd.WasteCost += c
		fd.Priced = fd.Priced && ok
	}
	if fd.Severity == "" {
		fd.Severity = a.severity(fd.WasteGPUHours)
	}
	fd.throughClaims(named...)
	a.findings = append(a.findings, fd)
}

// spanText writes a stretch as its start and end in UTC, with the date once when it ends the day it started. A
// stretch that began with the window's first sample is shown from the window's start, not a step before it.
func spanText(s stretch, windowStart time.Time) string {
	from, to := time.UnixMilli(s.from).UTC(), time.UnixMilli(s.to).UTC()
	if from.Before(windowStart) {
		from = windowStart.UTC()
	}
	if from.YearDay() == to.YearDay() && from.Year() == to.Year() {
		return fmt.Sprintf("%s to %s UTC (%.1f h)", from.Format("Jan 2 15:04"), to.Format("15:04"), s.hours())
	}
	return fmt.Sprintf("%s to %s UTC (%.1f h)", from.Format("Jan 2 15:04"), to.Format("Jan 2 15:04"), s.hours())
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// joinList joins items with commas.
func joinList(items []string) string {
	out := ""
	for i, it := range items {
		if i > 0 {
			out += ", "
		}
		out += it
	}
	return out
}
