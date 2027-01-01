package analyze

import (
	"strings"
	"testing"
	"time"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
)

func TestParseAcceptances(t *testing.T) {
	got, err := ParseAcceptances(strings.NewReader(`
# the January launch needs the headroom
GPU004 node/gpu-h100-b until=2027-01-31 reserved for the January launch

idle-gpu   research/Pod/notebook-*   shared notebooks, culled weekly
gpu007 ml/Deployment/tiny
GPU002 ml/Deployment/canary until=2026-12-01 # kept warm on purpose
`))
	if err != nil {
		t.Fatal(err)
	}
	want := []Acceptance{
		{Rule: "GPU004", Target: "node/gpu-h100-b", Until: time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC), Reason: "reserved for the January launch", Line: 3},
		{Rule: "GPU001", Target: "research/Pod/notebook-*", Reason: "shared notebooks, culled weekly", Line: 5},
		{Rule: "GPU007", Target: "ml/Deployment/tiny", Line: 6},
		{Rule: "GPU002", Target: "ml/Deployment/canary", Until: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Reason: "kept warm on purpose", Line: 7},
	}
	if len(got) != len(want) {
		t.Fatalf("parsed %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d = %+v, want %+v", want[i].Line, got[i], want[i])
		}
	}
}

// An editor on Windows saves the file with a byte order mark at its head and CRLF line ends, as a spreadsheet
// saves a prices file: the first line is still a comment or an acceptance.
func TestParseAcceptancesFromAWindowsEditor(t *testing.T) {
	for name, body := range map[string]string{
		"comment first":    "\ufeff# kept on purpose\r\nGPU004 node/gpu-a until=2027-01-31 launch\r\n",
		"acceptance first": "\ufeffGPU004 node/gpu-a until=2027-01-31 launch\r\n",
	} {
		got, err := ParseAcceptances(strings.NewReader(body))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if len(got) != 1 || got[0].Rule != "GPU004" || got[0].Target != "node/gpu-a" || got[0].Reason != "launch" {
			t.Errorf("%s: parsed %+v", name, got)
		}
	}
}

func TestParseAcceptancesRefusesWhatItCannotRead(t *testing.T) {
	for line, wantErr := range map[string]string{
		"GPU004":                               "line 1: want a rule and a target",
		"GPU999 node/a":                        `line 1: no rule "GPU999"`,
		"GPU004 node/a until=31-01-2027":       "line 1: until=31-01-2027 is not a date as until=YYYY-MM-DD",
		"GPU004 node/[a":                       `line 1: target "node/[a" is not a valid pattern`,
		"# fine\nGPU004 node/a\nnode/a GPU004": `line 3: no rule "node/a"`,
	} {
		_, err := ParseAcceptances(strings.NewReader(line))
		if err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Errorf("%q: error %v, want %q", line, err, wantErr)
		}
	}
}

func TestAcceptances(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 4)
	// Two idle notebooks, 11 GPU-hours each, and a node with two GPUs nobody requested: 22 more.
	w.pod("research", "notebook-ana", "n1", "", 1, always)
	w.activity("research", "notebook-ana", "GPU-1", constant(0))
	w.pod("research", "notebook-raj", "n1", "", 1, always)
	w.activity("research", "notebook-raj", "GPU-2", constant(0))

	plain := w.run()
	if !near(plain.Summary.WasteGPUHours, 44) || len(plain.Findings) != 3 || len(plain.Accepted) != 0 {
		t.Fatalf("without acceptances: %+v", plain.Summary)
	}
	// The world's reports are made on 2026-11-12.
	day := func(d int) time.Time { return time.Date(2026, 11, d, 0, 0, 0, 0, time.UTC) }
	r := w.runOpts(Options{Accept: []Acceptance{
		{Rule: "GPU001", Target: "research/Pod/notebook-*", Reason: "culled weekly", Line: 1},
		// Its last day is today: still in force.
		{Rule: "GPU004", Target: "node/n1", Until: day(12), Reason: "launch headroom", Line: 2},
		{Rule: "GPU004", Target: "node/gone", Line: 3},
		// The rule matches and the target does not.
		{Rule: "GPU002", Target: "research/Pod/notebook-ana", Line: 4},
	}})
	if len(r.Findings) != 0 || len(r.Accepted) != 3 {
		t.Fatalf("findings %+v, accepted %+v", r.Findings, r.Accepted)
	}
	if r.Summary.WasteGPUHours != 0 || r.Summary.WasteCost != 0 || !near(r.Summary.AcceptedGPUHours, 44) || !near(r.Summary.AcceptedCost, 88) || len(r.Summary.Findings) != 0 {
		t.Errorf("summary = %+v", r.Summary)
	}
	for _, af := range r.Accepted {
		switch af.Rule {
		case "GPU004":
			if af.Reason != "launch headroom" || af.Until != "2026-11-12" {
				t.Errorf("accepted = %+v", af)
			}
		case "GPU001":
			if af.Reason != "culled weekly" || af.Until != "" {
				t.Errorf("accepted = %+v", af)
			}
		}
	}
	if len(r.AcceptNotes) != 2 || !strings.Contains(r.AcceptNotes[0], "line 3: the acceptance of GPU004 on node/gone covers no finding") ||
		!strings.Contains(r.AcceptNotes[1], "line 4: the acceptance of GPU002 on research/Pod/notebook-ana covers no finding") {
		t.Errorf("notes = %q", r.AcceptNotes)
	}

	// A day past its last, the acceptance is void: the finding is back, with a note saying why.
	late := w.runOpts(Options{Accept: []Acceptance{{Rule: "GPU004", Target: "node/n1", Until: day(10), Line: 7}}})
	if len(findings(late, "GPU004")) != 1 || len(late.Accepted) != 0 || !near(late.Summary.WasteGPUHours, 44) {
		t.Errorf("expired: findings %+v, accepted %+v", late.Findings, late.Accepted)
	}
	if len(late.AcceptNotes) != 1 || late.AcceptNotes[0] != "line 7: the acceptance of GPU004 on node/n1 ran out on 2026-11-10, and the finding is back" {
		t.Errorf("notes = %q", late.AcceptNotes)
	}
}

// An acceptance renewed by a new line under the old one: the finding is accepted by the new line, so the note on
// the old one must not say "the finding is back". It is a line that can go.
func TestRenewedAcceptanceIsNotSaidToBeBack(t *testing.T) {
	list, err := ParseAcceptances(strings.NewReader("GPU004 node/n1 until=2026-10-31 launch headroom\nGPU004 node/n1 until=2027-01-31 second launch\n"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 12, 11, 0, 0, 0, time.UTC)
	all := func(Acceptance) bool { return true }
	kept, taken, notes := accept([]Finding{{Rule: "GPU004", Target: "node/n1"}}, list, now, all)
	if len(kept) != 0 || len(taken) != 1 || taken[0].Until != "2027-01-31" {
		t.Fatalf("kept %+v, taken %+v", kept, taken)
	}
	if len(notes) != 1 || notes[0] != "line 1: the acceptance of GPU004 on node/n1 ran out on 2026-10-31 and can go: another line covers what it covered" {
		t.Errorf("notes = %q", notes)
	}
	// One of the two findings a pattern covered is back, the other is covered by a line of its own: it is back.
	list = []Acceptance{
		{Rule: "GPU004", Target: "node/*", Until: time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC), Line: 1},
		{Rule: "GPU004", Target: "node/n1", Line: 2},
	}
	kept, _, notes = accept([]Finding{{Rule: "GPU004", Target: "node/n1"}, {Rule: "GPU004", Target: "node/n2"}}, list, now, all)
	if len(kept) != 1 || len(notes) != 1 || !strings.HasSuffix(notes[0], "ran out on 2026-10-31, and the finding is back") {
		t.Errorf("kept %+v, notes %q", kept, notes)
	}
}

// A star stands for one path element, so an acceptance cannot swallow a namespace by accident.
func TestAcceptancePatternStopsAtSlash(t *testing.T) {
	a := Acceptance{Rule: "GPU001", Target: "research/*"}
	if a.covers(Finding{Rule: "GPU001", Target: "research/Pod/notebook-ana"}) {
		t.Error("research/* covers research/Pod/notebook-ana")
	}
	if !(Acceptance{Rule: "GPU001", Target: "research/*/*"}).covers(Finding{Rule: "GPU001", Target: "research/Pod/notebook-ana"}) {
		t.Error("research/*/* does not cover research/Pod/notebook-ana")
	}
}

// An accepted finding's hours are waste nowhere in the report: not in the total, and not in the namespace,
// workload or node tables, whose waste columns go on adding up to the total.
func TestAcceptedHoursLeaveTheTables(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 4)
	w.node("n2", "", 2)
	w.pod("research", "notebook-0", "n1", "", 1, always)
	w.activity("research", "notebook-0", "GPU-1", constant(0))
	w.pod("research", "notebook-1", "n1", "", 1, always)
	w.activity("research", "notebook-1", "GPU-2", constant(0))
	w.pod("ml", "trainer-0", "n1", "", 2, always)
	w.activity("ml", "trainer-0", "GPU-3", constant(0.9))
	w.activity("ml", "trainer-0", "GPU-4", constant(0.9))
	w.pod("ml", "trainer-1", "n2", "", 1, always)
	w.activity("ml", "trainer-1", "GPU-5", constant(0.9))

	sums := func(r *Report) (ns, wl, nodes float64) {
		for _, n := range r.Namespaces {
			ns += n.WasteGPUHours
		}
		for _, x := range r.Workloads {
			wl += x.WasteGPUHours
		}
		for _, n := range r.Nodes {
			nodes += n.WasteGPUHours
		}
		return
	}
	// Two idle notebooks, 11 GPU-hours each, and n2's unrequested GPU, 11 more.
	plain := w.run()
	if ns, wl, nodes := sums(plain); !near(plain.Summary.WasteGPUHours, 33) || !near(ns, 22) || !near(wl, 22) || !near(nodes, 33) {
		t.Fatalf("before: total %v, namespaces %v, workloads %v, nodes %v", plain.Summary.WasteGPUHours, ns, wl, nodes)
	}
	list, err := ParseAcceptances(strings.NewReader("GPU001 research/Pod/notebook-0 until=2099-01-01 thesis\nGPU004 node/n2 until=2099-01-01 spare\n"))
	if err != nil {
		t.Fatal(err)
	}
	r := w.runOpts(Options{Accept: list})
	ns, wl, nodes := sums(r)
	if len(r.Accepted) != 2 || !near(r.Summary.WasteGPUHours, 11) || !near(ns, 11) || !near(wl, 11) || !near(nodes, 11) {
		t.Errorf("after: accepted %d, total %v, namespaces %v, workloads %v, nodes %v", len(r.Accepted), r.Summary.WasteGPUHours, ns, wl, nodes)
	}
	for _, x := range r.Workloads {
		if x.Name == "notebook-0" && x.WasteGPUHours != 0 {
			t.Errorf("the accepted notebook still shows %v wasted", x.WasteGPUHours)
		}
	}
}

// One acceptances file serves the scan of the whole fleet and the scan of one team's namespace, or one with a rule
// turned off. A line the scan could not have covered anything with, its rule off or its pods out of scope, was said to
// cover no finding and to be ready to go: deleted, the next full scan has the finding back.
func TestAcceptanceTheScanCouldNotJudgeIsNotStale(t *testing.T) {
	w := newWorld(t)
	w.node("n1", "", 4)
	w.pod("research", "notebook-ana", "n1", "", 1, always)
	w.activity("research", "notebook-ana", "GPU-1", constant(0))
	w.pod("ml", "trainer", "n1", "", 3, always)
	w.activity("ml", "trainer", "GPU-2", constant(0.9))
	list, err := ParseAcceptances(strings.NewReader("GPU001 research/Pod/notebook-* culled weekly\nGPU001 */Pod/scratch\nGPU004 node/gone\nGPU011 ml/Pod/gone\n"))
	if err != nil {
		t.Fatal(err)
	}
	only := func(ns string) map[string]bool { return map[string]bool{ns: true} }
	noLoops := Defaults()
	noLoops.RestartLoop = 0
	for name, c := range map[string]struct {
		opts  Options
		stale string
	}{
		"the whole fleet":          {Options{}, "2 3 4"},
		"its rule off":             {Options{SkipRules: map[string]bool{"GPU001": true}}, "3 4"},
		"its rule off by its flag": {Options{Thresholds: noLoops}, "2 3"},
		"another namespace alone":  {Options{Namespaces: only("ml")}, "3 4"},
		"its namespace left out":   {Options{ExcludeNamespaces: only("research")}, "3 4"},
		"another left out":         {Options{ExcludeNamespaces: only("ml")}, "3"},
	} {
		c.opts.Accept = list
		var lines []string
		for _, n := range w.runOpts(c.opts).AcceptNotes {
			line, _, _ := strings.Cut(strings.TrimPrefix(n, "line "), ":")
			lines = append(lines, line)
		}
		if got := strings.Join(lines, " "); got != c.stale {
			t.Errorf("%s: lines %q are said to be stale, want %q", name, got, c.stale)
		}
	}
}

// A pod whose hours two rules split and whose findings are both accepted has no waste left. Taken off one after the
// other, the two shares left the rounding of their sum, which the tables and the JSON gave as waste, some of it below 0.
func TestAcceptedHoursLeaveNoRounding(t *testing.T) {
	win, err := snapshot.PlanWindow(24*time.Hour, 5*time.Minute, time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	accept := []Acceptance{{Rule: "GPU013", Target: "rl/Deployment/p", Line: 1}, {Rule: "GPU003", Target: "rl/Deployment/p", Line: 2}}
	for n := 13; n < 250; n += 12 {
		w := &world{t: t, s: snapshot.New("gpucost test", "synthetic", win)}
		for i := 0; i < win.Points(); i++ {
			w.ts = append(w.ts, win.Start.Add(time.Duration(i)*5*time.Minute).UnixMilli())
		}
		w.node("n1", "", 1)
		w.pod("rl", "p-0", "n1", "p", 1, always)
		w.activity("rl", "p-0", "GPU-1", constant(0))
		w.vllm("rl", "p-0", "policy", constant(0), nil, 0, 0)
		// Not ready for the first n steps, and asleep from then on.
		w.ready("rl", "p-0", readyFrom(n))
		w.s.Range["vllm_awake"] = append(w.s.Range["vllm_awake"], prom.Series{
			Labels: prom.Labels{"namespace": "rl", "pod": "p-0", "engine": "0"}, Points: w.series(func(i int) float64 { return 1 - readyFrom(n)(i) }),
		})
		r := w.runOpts(Options{Accept: accept})
		if len(r.Accepted) != 2 || len(r.Findings) != 0 {
			t.Fatalf("ready after %d steps: accepted %+v, findings %+v", n, r.Accepted, r.Findings)
		}
		if ns, wl, m, node := r.Namespaces[0].WasteGPUHours, r.Workloads[0].WasteGPUHours, r.Models[0].WasteGPUHours, r.Nodes[0].WasteGPUHours; ns != 0 || wl != 0 || m != 0 || node != 0 {
			t.Errorf("ready after %d steps: waste in the tables: namespace %g, workload %g, model %g, node %g", n, ns, wl, m, node)
		}
	}
}
