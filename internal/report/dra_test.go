package report

import (
	"strings"
	"testing"
)

// A fleet that hands out GPUs through Dynamic Resource Allocation says so under its totals, in every format a
// person reads; a fleet that does not has no such line.
func TestFormatsSayHowMuchOfTheFleetUsesDRA(t *testing.T) {
	render := func(claimPods int, claimHours float64, draNodes int) (text, md, html string) {
		r := sampleReport()
		r.Summary.ClaimPods, r.Summary.ClaimGPUHours, r.Summary.DRANodes = claimPods, claimHours, draNodes
		var tb, mb, hb strings.Builder
		if err := Text(&tb, r, TextOptions{}); err != nil {
			t.Fatal(err)
		}
		if err := Markdown(&mb, r); err != nil {
			t.Fatal(err)
		}
		if err := HTML(&hb, r); err != nil {
			t.Fatal(err)
		}
		return tb.String(), mb.String(), hb.String()
	}
	text, md, html := render(0, 0, 0)
	for name, out := range map[string]string{"text": text, "markdown": md, "html": html} {
		if strings.Contains(out, "Dynamic Resource Allocation") {
			t.Errorf("%s of a fleet without DRA mentions it", name)
		}
	}

	// The sample fleet: 2 nodes, 3 GPU pods, 240 requested GPU-hours.
	text, md, html = render(2, 60, 1)
	if want := "  Dynamic Resource Allocation: 2 of 3 GPU pods held GPUs through ResourceClaims (25.0% of the requested GPU-hours)\n" +
		"                               1 of 2 nodes offered GPUs through ResourceSlices alone\n"; !strings.Contains(text, want) {
		t.Errorf("text lacks\n%s\n%s", want, text)
	}
	one := "2 of 3 GPU pods held GPUs through ResourceClaims (25.0% of the requested GPU-hours) · 1 of 2 nodes offered GPUs through ResourceSlices alone"
	if !strings.Contains(md, "| Dynamic Resource Allocation | "+one+" |\n") {
		t.Errorf("markdown:\n%s", md)
	}
	if !strings.Contains(html, "<li>Dynamic Resource Allocation: "+one+"</li>") {
		t.Errorf("html lacks the line")
	}

	// Pods with claims on nodes that advertise nvidia.com/gpu as well: only the pods' part.
	text, _, _ = render(3, 240, 0)
	if !strings.Contains(text, "  Dynamic Resource Allocation: 3 of 3 GPU pods held GPUs through ResourceClaims (100.0% of the requested GPU-hours)\n  GPU activity") {
		t.Errorf("text:\n%s", text)
	}
}
