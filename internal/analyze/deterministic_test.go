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
