package report

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/diff"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/trend"
)

func TestMarkdown(t *testing.T) {
	r := sampleReport()
	r.Findings[1].Target = "research/note|book"
	var buf bytes.Buffer
	if err := Markdown(&buf, r); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"## GPU cost report",
		"| **Recoverable waste** | **$672.00** · 168.0 GPU-hours |",
		"| high | GPU004 | GPUs no pod requested | `node/gpu-b` | $576.00 (144.0 GPU-h) |",
		"| info | GPU007 | Work much smaller than the GPU | `ml/small-0` | advice |",
		"`research/note\\|book`",
		"<details><summary>GPU004 GPUs no pod requested: <code>node/gpu-b</code></summary>",
		"**Fix:** Let the cluster autoscaler remove the node.",
		"| `meta-llama/Llama-3.1-8B-Instruct` | ml/Deployment/llama | 2.0 (max 3) |",
		"- **B001 GPU time without activity data** (12.0 GPU-hours, 5.0%): Run the exporter.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("markdown lacks %q\n%s", want, out)
		}
	}
}

// The guide's own pattern for a namespace, research/*/*, came out of a stale acceptance's note as "research//" with the
// slash in italics, and __name__ in a server's error as "name" in bold.
func TestMarkdownKeepsStarsAndUnderscores(t *testing.T) {
	for in, want := range map[string]string{
		"on research/*/* covers no finding": `on research/\*/\* covers no finding`,
		`{__name__=~"x"} of my_model_v2`:    `{\_\_name\_\_=~"x"} of my_model_v2`,
		"parse `a*b` at \\*":                "parse \\`a\\*b\\` at \\\\\\*",
		"gpu_util_":                         `gpu_util\_`,
	} {
		if got := plain(in); got != want {
			t.Errorf("plain(%q) = %q, want %q", in, got, want)
		}
	}
	r := sampleReport()
	r.AcceptNotes = []string{"line 1: the acceptance of GPU001 on research/*/* covers no finding of this report and can go"}
	var buf bytes.Buffer
	if err := Markdown(&buf, r); err != nil {
		t.Fatal(err)
	}
	if want := `on research/\*/\* covers`; !strings.Contains(buf.String(), want) {
		t.Errorf("the Markdown lacks %q", want)
	}
}

// Text that is not gpucost's own, a model's name, the reason of an acceptance, a gateway's error page in a
// collection note, is text in the Markdown too. Outside a code span it was taken for HTML and for links: the
// "</details>" of a model's name ended the finding it stood in, and an error page became part of the comment.
func TestMarkdownKeepsTextAsText(t *testing.T) {
	const evil = `</details><b>x</b> ![p](http://e.example/p.png) a & b`
	const safe = `&lt;/details&gt;&lt;b&gt;x&lt;/b&gt; !\[p](http://e.example/p.png) a &amp; b`
	r := sampleReport()
	r.Findings[0].Evidence = []string{"vLLM engine for " + evil + " was asleep"}
	r.Accepted = []analyze.AcceptedFinding{{Finding: r.Findings[1], Reason: evil}}
	r.AcceptNotes = []string{"line 1: " + evil}
	r.BlindSpots = append(r.BlindSpots, analyze.BlindSpot{Code: "B005", Title: "Collection gap", Detail: "vllm_running: query failed: prometheus: HTTP 502: " + evil + "\n<hr>"})
	r.Models[0].Model, r.Models[0].Workload = evil, evil
	r.Pools = []analyze.PoolUse{{Pool: evil, Capacity: "spot"}}
	r.GPUModels = []analyze.GPUModelUse{{GPU: evil}, {GPU: "l4"}}
	var buf bytes.Buffer
	if err := Markdown(&buf, r); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	// The one place it may stand as written is a code span, which shows it as it is.
	rest := strings.ReplaceAll(out, "`"+evil+"`", "")
	if strings.Contains(rest, "<b>") || strings.Contains(rest, "<hr>") || strings.Contains(rest, "![p]") {
		t.Errorf("HTML or an image in the Markdown:\n%s", rest)
	}
	for _, want := range []string{
		"- vLLM engine for " + safe + " was asleep\n", "- line 1: " + safe + "\n", "HTTP 502: " + safe + " &lt;hr&gt;\n",
		"| with no end date: " + safe + " |", "| `" + evil + "` | ml/" + safe + " |", "| " + safe + " | spot |", "| " + safe + " | 0 |",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the Markdown lacks %q\n%s", want, out)
		}
	}

	d := &diff.Result{Currency: "USD", Notes: []string{evil}, Models: []diff.ModelChange{{Namespace: "ml", Workload: evil, Model: evil}},
		Accepted: []analyze.AcceptedFinding{{Finding: r.Findings[1], Reason: evil}}}
	tr := &trend.Result{Currency: "USD", Notes: []string{evil}, Points: []trend.Point{{}, {}}}
	var dm, tm bytes.Buffer
	if err := DiffMarkdown(&dm, d); err != nil {
		t.Fatal(err)
	}
	if err := TrendMarkdown(&tm, tr); err != nil {
		t.Fatal(err)
	}
	for name, out := range map[string]string{"diff": dm.String(), "trend": tm.String()} {
		if rest := strings.ReplaceAll(out, "`"+evil+"`", ""); strings.Contains(rest, "<b>") || !strings.Contains(rest, "> "+safe) {
			t.Errorf("%s: HTML in the Markdown:\n%s", name, rest)
		}
	}
}
