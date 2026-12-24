package analyze

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/fleet"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/price"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
)

// TestReportIsTheSameEveryRun analyses each recorded fleet many times and wants the same report to the last digit.
// Go walks a map in a different order each time, and a sum of floats depends on the order in its last digits:
// anything added up over a map shows here as a report that differs from the one before.
func TestReportIsTheSameEveryRun(t *testing.T) {
	now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	for _, name := range []string{"demo", "demo-later", "servers", "faults", "dra", "pools"} {
		s, err := snapshot.Read(filepath.Join("..", "..", "testdata", name+".snapshot.json.gz"))
		if err != nil {
			t.Fatal(err)
		}
		tb := price.NewTable()
		tb.Set("h100-80gb", 4, "test")
		tb.Set("l4", 0.7, "test")
		var first []byte
		for i := 0; i < 60; i++ {
			f := fleet.Build(s)
			r := Run(f, s, price.Resolve(tb, f, s), Options{Now: now, CarbonIntensity: 385, EnergyPrice: 0.12})
			got, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			if first == nil {
				first = got
				continue
			}
			if string(got) != string(first) {
				a, b := string(first), string(got)
				at := 0
				for at < len(a) && at < len(b) && a[at] == b[at] {
					at++
				}
				from, to := max(0, at-160), min(len(a), at+60)
				t.Errorf("%s: run %d differs from the first near\n  %s\n  %s", name, i+1, a[from:to], b[from:min(len(b), to)])
				break
			}
		}
	}
}

// fineWorld is a world of one day sampled every five minutes, the default step: 289 points, each a twelfth of an
// hour, which no float holds exactly.
func fineWorld(t *testing.T) *world {
	t.Helper()
	win, err := snapshot.PlanWindow(24*time.Hour, 5*time.Minute, time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, s: snapshot.New("gpucost test", "synthetic", win)}
	for at := win.Start; !at.After(win.End); at = at.Add(5 * time.Minute) {
		w.ts = append(w.ts, at.UnixMilli())
	}
	return w
}

// The recorded fleets are even: every step of a finding adds the same amount, and equal terms add up the same in
// any order. A fleet whose count changes from step to step does not: GPUs in use without a request, one to four at
// a time, and replicas that come and go. Their GPU-hours were added up over a map of the steps.
func TestUnevenStepsAddUpTheSameEveryRun(t *testing.T) {
	w := fineWorld(t)
	w.node("n1", "", 8)
	w.node("n2", "", 8)
	for k, idx := range []string{"0", "1", "2", "3"} {
		w.loose("n1", idx, "", "", func(i int) float64 {
			if k == 0 || i%(k+2) != 0 {
				return 0.8
			}
			return 0
		})
	}
	for k, name := range []string{"llm-a", "llm-b", "llm-c", "llm-d"} {
		w.pod("ml", name, "n2", "llm", 1, func(i int) bool { return k == 0 || i%(k+2) != 0 })
		w.vllm("ml", name, "llama", constant(1), constant(0.1), 1000, 50)
	}
	var busy, excess float64
	for i := 0; i < 60; i++ {
		r := w.run()
		off, over := findings(r, "GPU012"), findings(r, "GPU005")
		if len(off) != 1 || len(over) != 1 {
			t.Fatalf("findings = %+v", r.Findings)
		}
		if i == 0 {
			busy, excess = off[0].BusyGPUHours, over[0].WasteGPUHours
			continue
		}
		if off[0].BusyGPUHours != busy {
			t.Errorf("run %d: GPU012 busy GPU-hours %v, the first run had %v", i+1, off[0].BusyGPUHours, busy)
		}
		if over[0].WasteGPUHours != excess {
			t.Errorf("run %d: GPU005 waste GPU-hours %v, the first run had %v", i+1, over[0].WasteGPUHours, excess)
		}
		if t.Failed() {
			break
		}
	}
}
