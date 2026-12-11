package analyze

import (
	"strings"
	"testing"
	"time"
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
