package snapshot_test

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/synth"
)

// TestRedactLeavesNoNameOfTheFleet redacts each committed recording, which holds what a real Prometheus returned
// for every model server's queries, and looks for the names the scenario gave its namespaces, workloads, models
// and nodes. A new label that names something and is not redacted fails here.
func TestRedactLeavesNoNameOfTheFleet(t *testing.T) {
	for name, sc := range synth.Scenarios() {
		s, err := snapshot.Read(filepath.Join("..", "..", "testdata", name+".snapshot.json.gz"))
		if err != nil {
			t.Fatal(err)
		}
		var plain bytes.Buffer
		if err := snapshot.Encode(&plain, s); err != nil {
			t.Fatal(err)
		}
		snapshot.RedactWithKey(s, []byte("test key"))
		var redacted bytes.Buffer
		if err := snapshot.Encode(&redacted, s); err != nil {
			t.Fatal(err)
		}

		names := map[string]bool{}
		for _, n := range sc.Nodes {
			names[n.Name] = true
		}
		for _, wl := range sc.Workloads {
			names[wl.Namespace], names[wl.Name] = true, true
			if wl.Model != "" && wl.Server != "tgi" && wl.Server != "llamacpp" {
				// TGI and llama.cpp export no model name; the others do.
				names[wl.Model] = true
			}
		}
		for _, u := range sc.Unschedulable {
			names[u.Namespace], names[u.Job] = true, true
		}
		for n := range names {
			// "ml" and the like are too short to search for on their own: look for them as a label's value.
			needle := `"` + n
			if !strings.Contains(plain.String(), needle) {
				t.Errorf("%s: the recording does not contain %q, so the test would not notice it leaking", name, n)
			}
			if strings.Contains(redacted.String(), needle) {
				t.Errorf("%s: the redacted recording still contains %q", name, n)
			}
		}
	}
}
