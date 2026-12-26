package analyze

import (
	"reflect"
	"testing"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/fleet"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/price"
)

// scopeWorld has an idle notebook in research, an idle pod in kube-system and a busy trainer in ml.
func scopeWorld(t *testing.T) *world {
	w := newWorld(t)
	w.node("n1", "", 4)
	w.pod("research", "notebook-0", "n1", "", 1, always)
	w.activity("research", "notebook-0", "GPU-1", constant(0))
	w.pod("kube-system", "canary-0", "n1", "", 1, always)
	w.activity("kube-system", "canary-0", "GPU-2", constant(0))
	w.pod("ml", "trainer-0", "n1", "", 2, always)
	w.activity("ml", "trainer-0", "GPU-3", constant(0.9))
	w.activity("ml", "trainer-0", "GPU-4", constant(0.9))
	return w
}

func TestExcludeNamespaces(t *testing.T) {
	w := scopeWorld(t)
	all := w.run()
	if got := findings(all, "GPU001"); len(got) != 2 || all.Summary.Pods != 3 {
		t.Fatalf("idle = %+v, pods %d", got, all.Summary.Pods)
	}
	r := w.runOpts(Options{ExcludeNamespaces: map[string]bool{"kube-system": true}})
	got := findings(r, "GPU001")
	if len(got) != 1 || got[0].Target != "research/Pod/notebook-0" {
		t.Errorf("idle = %+v", got)
	}
	// The excluded pod is in no total, cost or table; the node is still judged on every pod.
	if r.Summary.Pods != 2 || !near(r.Summary.RequestedGPUHours, 33) || len(r.Namespaces) != 2 {
		t.Errorf("summary = %+v, namespaces %+v", r.Summary, r.Namespaces)
	}
	if st := findings(r, "GPU004"); len(st) != 0 {
		t.Errorf("the node's GPUs are all requested, yet: %+v", st)
	}
	// Only and exclude together: the namespace has to pass both.
	both := w.runOpts(Options{Namespaces: map[string]bool{"research": true, "kube-system": true}, ExcludeNamespaces: map[string]bool{"kube-system": true}})
	if both.Summary.Pods != 1 {
		t.Errorf("pods = %d", both.Summary.Pods)
	}
}

func TestSkipRules(t *testing.T) {
	w := scopeWorld(t)
	// A server in a restart loop that served nothing: GPU011 names it, unless that rule is off.
	w.node("n2", "", 1)
	w.pod("ml", "broken-0", "n2", "broken", 1, always)
	w.activity("ml", "broken-0", "GPU-9", constant(0))
	w.restarts("ml", "broken-0", 30, "Error")

	r := w.run()
	if len(findings(r, "GPU011")) != 1 || len(r.SkippedRules) != 0 {
		t.Fatalf("findings = %+v, skipped %v", r.Findings, r.SkippedRules)
	}
	off := w.runOpts(Options{SkipRules: map[string]bool{"GPU011": true, "GPU007": true}})
	if got := findings(off, "GPU011"); len(got) != 0 {
		t.Errorf("GPU011 ran: %+v", got)
	}
	// The waste is still found, by the next rule that fits, and the total is the same.
	idle := findings(off, "GPU001")
	if len(idle) != 3 || !near(off.Summary.WasteGPUHours, r.Summary.WasteGPUHours) {
		t.Errorf("idle = %+v, waste %v, want %v", idle, off.Summary.WasteGPUHours, r.Summary.WasteGPUHours)
	}
	if !reflect.DeepEqual(off.SkippedRules, []string{"GPU007", "GPU011"}) {
		t.Errorf("skipped = %v", off.SkippedRules)
	}
}

// A scan with no pod in scope, on a fleet where every node has a price, is still a priced scan: its stranded GPUs
// have a cost, and the summary must say so, or every report prints "No prices" beside a priced finding.
func TestPricedWithoutAPodInScope(t *testing.T) {
	w := scopeWorld(t)
	w.node("n2", "", 4)
	r := w.runIn("no-such-namespace")
	st := findings(r, "GPU004")
	if r.Summary.Pods != 0 || len(st) != 1 || !st[0].Priced || !near(r.Summary.WasteCost, 4*11*2) {
		t.Fatalf("pods %d, stranded %+v, waste cost %v", r.Summary.Pods, st, r.Summary.WasteCost)
	}
	if r.Summary.PricedShare != 1 {
		t.Errorf("priced share = %v with every node priced, want 1", r.Summary.PricedShare)
	}

	// The same fleet with no GPU pod at all.
	empty := newWorld(t)
	empty.node("n1", "", 4)
	if r := empty.run(); r.Summary.PricedShare != 1 || !near(r.Summary.OfferedCost, 4*11*2) {
		t.Errorf("no pods: priced share %v, offered cost %v", r.Summary.PricedShare, r.Summary.OfferedCost)
	}
	// And with no price: nothing is priced.
	f := fleet.Build(empty.s)
	if r := Run(f, empty.s, price.Resolve(price.NewTable(), f, empty.s), Options{}); r.Summary.PricedShare != 0 {
		t.Errorf("no prices: priced share %v", r.Summary.PricedShare)
	}
}

// --min-hours 0 judges every pod, however briefly it held its GPUs. It does not make a finding of nothing: a server
// that needed both of its replicas has none too many, a pod that waited while no GPU was free did not wait "while
// GPUs sat free", a busy GPU on a node with none unrequested ran no work off the books, and a model GPU002 already
// counted whole has no stretch left to count.
func TestMinHoursZeroFindsNothingWhereThereIsNothing(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 3)
	for _, pod := range []string{"needed-0", "needed-1"} {
		w.pod("ml", pod, "n1", "needed", 1, always)
		w.vllm("ml", pod, "m", constant(4), constant(0.7), 1e6, 500)
		w.gpu("ml", pod, "0", constant(0.8))
	}
	w.pod("ml", "silent-0", "n1", "silent", 1, always)
	w.vllm("ml", "silent-0", "old", constant(0), constant(0), 0, 0)
	// Every GPU of the node is requested: a fourth series the exporter names no pod on is not work off the books.
	w.loose("n1", "3", "", "", constant(0.9))
	w.unschedulable("ml", "waits-0", "sweep", 2, always)

	r := w.runWith(func(t *Thresholds) { t.MinHours = 0 })
	if len(r.Findings) != 1 || r.Findings[0].Rule != "GPU002" || !near(r.Findings[0].WasteGPUHours, 11) {
		for _, f := range r.Findings {
			t.Errorf("%s %s: %v GPU-hours, %v busy, %q", f.Rule, f.Target, f.WasteGPUHours, f.BusyGPUHours, f.Evidence)
		}
	}
}
