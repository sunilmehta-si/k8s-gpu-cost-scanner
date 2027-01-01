package cli

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/fleet"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/report"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/signals"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/synth"
)

// TestReadmeExampleIsRealOutput checks every line of the README's example report is a line of the golden report
// for the demo fleet, so the README cannot show numbers gpucost does not produce.
func TestReadmeExampleIsRealOutput(t *testing.T) {
	readme := read(t, "README.md")
	golden := map[string]bool{}
	for _, l := range strings.Split(read(t, "testdata", "golden", "demo.txt"), "\n") {
		golden[l] = true
	}
	start := strings.Index(readme, "```text\n")
	end := strings.Index(readme[start+8:], "```")
	if start < 0 || end < 0 {
		t.Fatal("no example report in the README")
	}
	n := 0
	for _, l := range strings.Split(readme[start+8:start+8+end], "\n") {
		if l == "" || strings.HasPrefix(l, "$ ") {
			continue
		}
		n++
		if !golden[l] {
			t.Errorf("README example line is not in testdata/golden/demo.txt:\n%q", l)
		}
	}
	if n < 10 {
		t.Errorf("only %d example lines checked", n)
	}
}

// TestRunningDocDiffExampleIsRealOutput checks every line of the comparison shown in docs/running.md is a line of
// the golden comparison of the two demo fleets, and that what the text says about it is what it shows.
func TestRunningDocDiffExampleIsRealOutput(t *testing.T) {
	doc := read(t, "docs", "running.md")
	goldenText := read(t, "testdata", "golden", "demo.diff.txt")
	golden := map[string]bool{}
	for _, l := range strings.Split(goldenText, "\n") {
		golden[l] = true
	}
	start := strings.Index(doc, "```text\n$ gpucost diff")
	if start < 0 {
		t.Fatal("no example comparison in docs/running.md")
	}
	end := strings.Index(doc[start+8:], "```")
	n := 0
	for _, l := range strings.Split(doc[start+8:start+8+end], "\n") {
		if l == "" || strings.HasPrefix(l, "$ ") {
			continue
		}
		n++
		if !golden[l] {
			t.Errorf("docs/running.md example line is not in testdata/golden/demo.diff.txt:\n%q", l)
		}
	}
	if n < 10 {
		t.Errorf("only %d example lines checked", n)
	}
	// "Three findings are resolved [of waste], 144.5 fewer GPU-hours are requested, and the fleet wastes exactly
	// what it did."
	for _, want := range []string{"(-144.5)", "GPU-hours (0.0)\n", "Resolved (4)", "  INFO   GPU009"} {
		if !strings.Contains(goldenText, want) {
			t.Errorf("the golden comparison lacks %q, which docs/running.md describes", want)
		}
	}
}

// TestReadmeRulesTable checks the README names every rule with its title and says whether it counts as waste.
func TestReadmeRulesTable(t *testing.T) {
	readme := read(t, "README.md")
	for _, r := range analyze.Rules {
		row := regexp.MustCompile(`(?m)^\| ` + r.Rule + ` \| \*\*` + regexp.QuoteMeta(r.Title) + `\*\*.*\| (.+) \|$`).FindStringSubmatch(readme)
		if row == nil {
			t.Errorf("README rules table lacks %s %q", r.Rule, r.Title)
			continue
		}
		if counted := !strings.HasPrefix(row[1], "no"); counted != r.Counted {
			t.Errorf("README says %s counted=%v, the rule says %v", r.Rule, counted, r.Counted)
		}
	}
}

// TestReadmeDemoPrices checks the prices the README quotes are the ones the demo is scanned with.
func TestReadmeDemoPrices(t *testing.T) {
	readme := read(t, "README.md")
	prices := read(t, "testdata", "demo.prices.csv")
	for _, pair := range [][2]string{{"$4.00 per H100-hour", "h100-80gb,4.00"}, {"$0.70 per L4-hour", "l4,0.70"}} {
		if !strings.Contains(readme, pair[0]) || !strings.Contains(prices, pair[1]) {
			t.Errorf("README quotes %q; demo prices must say %q", pair[0], pair[1])
		}
	}
}

func read(t *testing.T, parts ...string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(append([]string{"..", ".."}, parts...)...))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestVersionReferencesMatchChangelog checks the places that name a release, the CronJob's image, the example
// workflow's install line and the attestation example, all name the changelog's newest one, so a release cannot
// leave one behind.
func TestVersionReferencesMatchChangelog(t *testing.T) {
	m := regexp.MustCompile(`(?m)^## \[(\d+\.\d+\.\d+)\] - \d{4}-\d{2}-\d{2}$`).FindStringSubmatch(read(t, "CHANGELOG.md"))
	if m == nil {
		t.Fatal("no release heading in CHANGELOG.md")
	}
	want := "v" + m[1]
	for _, c := range []struct {
		file []string
		re   string
	}{
		{[]string{"deploy", "gpucost.yaml"}, `image: ghcr\.io/sunilmehta-si/k8s-gpu-cost-scanner:(v[0-9.]+)`},
		{[]string{"examples", "github-actions.yml"}, `cmd/gpucost@(v[0-9.]+)`},
		{[]string{"docs", "running.md"}, `gh attestation verify gpucost-(v[0-9.]+)-linux-amd64`},
	} {
		found := regexp.MustCompile(c.re).FindAllStringSubmatch(read(t, c.file...), -1)
		if len(found) == 0 {
			t.Errorf("%s names no release", filepath.Join(c.file...))
		}
		for _, f := range found {
			if f[1] != want {
				t.Errorf("%s names %s, the changelog's newest release is %s", filepath.Join(c.file...), f[1], want)
			}
		}
	}
}

// TestExampleWorkflowUsesFlagsThatExist checks every flag the example workflow passes to gpucost is one the
// command has, and that its actions are pinned to a commit.
func TestExampleWorkflowUsesFlagsThatExist(t *testing.T) {
	wf := read(t, "examples", "github-actions.yml")
	for _, cmd := range []string{"scan", "diff", "render"} {
		_, _, help := run(cmd, "-h")
		block := regexp.MustCompile(`(?s)gpucost `+cmd+` .*?\n\s*\n|gpucost `+cmd+` [^\n]*`).FindAllString(wf, -1)
		if len(block) == 0 {
			t.Errorf("the example workflow does not run gpucost %s", cmd)
		}
		for _, b := range block {
			for _, f := range regexp.MustCompile(`(?:^|\s)-{1,2}([a-z][a-z-]*)`).FindAllStringSubmatch(b, -1) {
				if !strings.Contains(help, "  -"+f[1]+" ") && !strings.Contains(help, "  -"+f[1]+"\n") {
					t.Errorf("gpucost %s has no flag --%s, which the example workflow passes", cmd, f[1])
				}
			}
		}
	}
	for _, m := range regexp.MustCompile(`uses: (\S+)`).FindAllStringSubmatch(wf, -1) {
		if !regexp.MustCompile(`@[0-9a-f]{40}$`).MatchString(m[1]) {
			t.Errorf("the example workflow uses %s, not pinned to a commit", m[1])
		}
	}
}

// TestRunningDocHoursExampleIsRealOutput checks the hour-of-day example in docs/running.md is the demo report's.
func TestRunningDocHoursExampleIsRealOutput(t *testing.T) {
	doc := read(t, "docs", "running.md")
	golden := read(t, "testdata", "golden", "demo.txt")
	start := strings.Index(doc, "```text\nGPUs by hour of day (UTC)\n")
	if start < 0 {
		t.Fatal("no hour-of-day example in docs/running.md")
	}
	end := strings.Index(doc[start+8:], "```")
	lines := strings.Split(strings.TrimSpace(doc[start+8:start+8+end]), "\n")
	if len(lines) != 6 {
		t.Fatalf("example has %d lines, want the heading, the ruler, three rows and the sentence", len(lines))
	}
	for i, l := range lines {
		if i > 0 {
			l = "  " + l
		}
		if !strings.Contains(golden, l+"\n") {
			t.Errorf("docs/running.md example line is not in testdata/golden/demo.txt:\n%q", l)
		}
	}
}

// TestRunningDocAcceptExampleParses checks the acceptances shown in docs/running.md are lines the parser reads,
// and that the flags of the command beside them exist.
func TestRunningDocAcceptExampleParses(t *testing.T) {
	doc := read(t, "docs", "running.md")
	start := strings.Index(doc, "```text\n# RULE  TARGET")
	if start < 0 {
		t.Fatal("no acceptances example in docs/running.md")
	}
	end := strings.Index(doc[start+8:], "```")
	list, err := analyze.ParseAcceptances(strings.NewReader(doc[start+8 : start+8+end]))
	if err != nil || len(list) != 2 || list[0].Until.IsZero() || list[1].Target != "research/Pod/notebook-*" {
		t.Errorf("parsed %+v: %v", list, err)
	}
	if !strings.Contains(doc, "gpucost scan --prometheus http://localhost:9090 --prices prices.csv --accept accepted.txt --fail-on high") {
		t.Error("the command beside the example changed: check its flags still exist")
	}
	_, help, errOut := run("scan", "--help")
	for _, flag := range []string{"-accept", "-prices", "-fail-on"} {
		if !strings.Contains(help+errOut, "  "+flag+" ") {
			t.Errorf("scan has no %s flag", flag)
		}
	}
}

// TestDocsUseOutputFormatsThatExist checks every -o FORMAT the README, docs/running.md and the example workflow show
// is one scan writes. gpucost snapshot's -o FILE names a file, and is left alone.
func TestDocsUseOutputFormatsThatExist(t *testing.T) {
	demo := filepath.Join("..", "..", "testdata", "demo.snapshot.json.gz")
	seen := map[string]bool{}
	for _, doc := range []string{read(t, "README.md"), read(t, "docs", "running.md"), read(t, "examples", "github-actions.yml")} {
		for _, m := range regexp.MustCompile("-o ([a-z]+)(?:[^a-z.]|$)").FindAllStringSubmatch(doc, -1) {
			seen[m[1]] = true
		}
	}
	for _, want := range []string{"table", "markdown", "json", "csv", "html"} {
		if !seen[want] {
			t.Errorf("no doc shows -o %s", want)
		}
	}
	for format := range seen {
		if code, _, errOut := run("scan", "--snapshot", demo, "-o", format, "--out", filepath.Join(t.TempDir(), "report")); code != 0 {
			t.Errorf("-o %s, which the docs show: exit %d: %s", format, code, errOut)
		}
	}
}

// TestExampleAlertsUseMetricsThatExist checks every gpucost metric the example alerting rules and their unit tests
// name is one -o prometheus writes for the demo fleet. hack/e2e.sh runs the rules through promtool.
func TestExampleAlertsUseMetricsThatExist(t *testing.T) {
	_, metrics, _ := run("scan", "--snapshot", filepath.Join("..", "..", "testdata", "demo.snapshot.json.gz"),
		"--prices", filepath.Join("..", "..", "testdata", "demo.prices.csv"), "-o", "prometheus")
	name := regexp.MustCompile(`gpucost_[a-z0-9_]+`)
	for _, file := range []string{"alerts.yml", "alerts.test.yml"} {
		used := name.FindAllString(read(t, "examples", file), -1)
		if len(used) == 0 {
			t.Errorf("examples/%s names no gpucost metric", file)
		}
		for _, m := range used {
			if !strings.Contains(metrics, "# TYPE "+m+" gauge\n") {
				t.Errorf("examples/%s uses %s, which gpucost does not write", file, m)
			}
		}
	}
	// The label values the rules match on are ones the metrics carry.
	for _, want := range []string{`severity="high"`, `currency="USD"`} {
		if !strings.Contains(metrics, want) {
			t.Errorf("no metric has %s", want)
		}
	}
	// The running guide's two commands use flags scan has.
	_, _, help := run("scan", "-h")
	for _, flag := range []string{"-pushgateway ", "-pushgateway-job ", "-out "} {
		if !strings.Contains(help, "  "+flag) {
			t.Errorf("scan has no %s", flag)
		}
	}
}

// TestDemoFleetIsAsDescribed checks the README's and the methodology's count of the demo fleet: four GPU nodes and
// ten workloads, nine of them with a finding.
func TestDemoFleetIsAsDescribed(t *testing.T) {
	_, out, _ := run("scan", "--snapshot", filepath.Join("..", "..", "testdata", "demo.snapshot.json.gz"), "-o", "json")
	var rep struct {
		Summary   struct{ Nodes int }
		Workloads []struct{ Namespace, Kind, Name string }
		Findings  []struct{ Target string }
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err)
	}
	workloads, troubled := map[string]bool{}, map[string]bool{}
	for _, w := range rep.Workloads {
		workloads[w.Namespace+"/"+w.Kind+"/"+w.Name] = true
	}
	for _, f := range rep.Findings {
		// A workload that never got a GPU, the unschedulable job, is in no table and is a workload all the same.
		if !strings.HasPrefix(f.Target, "node/") {
			workloads[f.Target], troubled[f.Target] = true, true
		}
	}
	if rep.Summary.Nodes != 4 || len(workloads) != 10 || len(troubled) != 9 {
		t.Errorf("the demo fleet has %d nodes and %d workloads, %d with a finding; the docs say 4, 10 and 9", rep.Summary.Nodes, len(workloads), len(troubled))
	}
	for _, doc := range [][]string{{"README.md"}, {"docs", "methodology.md"}} {
		text := strings.Join(strings.Fields(read(t, doc...)), " ")
		if !strings.Contains(text, "ten workloads") || !strings.Contains(text, "nine of them") || !regexp.MustCompile(`(?i)four (GPU )?nodes`).MatchString(text) {
			t.Errorf("%s does not describe the demo fleet as four nodes, ten workloads, nine of them with a problem", filepath.Join(doc...))
		}
	}
}

// TestDocsCountAndOrderRules checks the README's diagram and the methodology say how many rules there are, and
// that the methodology's table lists them in the order they run.
func TestDocsCountAndOrderRules(t *testing.T) {
	n := len(analyze.Rules)
	if want := fmt.Sprintf("analyse: %d rules", n); !strings.Contains(read(t, "README.md"), want) {
		t.Errorf("README diagram does not say %q", want)
	}
	method := read(t, "docs", "methodology.md")
	if want := fmt.Sprintf("Findings come from %d rules", n); !strings.Contains(method, want) {
		t.Errorf("methodology does not say %q", want)
	}
	rows := regexp.MustCompile(`(?m)^\| (\d+) \| (GPU\d{3}) `).FindAllStringSubmatch(method, -1)
	if len(rows) != n {
		t.Fatalf("methodology's table has %d rules, there are %d", len(rows), n)
	}
	for i, row := range rows {
		if row[1] != fmt.Sprint(i+1) || row[2] != analyze.Rules[i].Rule {
			t.Errorf("methodology row %d is %s %s, want %d %s", i+1, row[1], row[2], i+1, analyze.Rules[i].Rule)
		}
	}
}

// TestDocsOnDynamicResourceAllocation checks what the docs say about DRA against the tool: the doctor lines shown
// in docs/running.md are what doctor prints for the recorded DRA fleet, the metrics the methodology names are ones
// a signal reads, and the flag and versions the docs give are the ones doctor gives.
func TestDocsOnDynamicResourceAllocation(t *testing.T) {
	running := read(t, "docs", "running.md")
	start := strings.Index(running, "```console\n$ gpucost doctor\n")
	if start < 0 {
		t.Fatal("no doctor example in docs/running.md")
	}
	body := running[start+len("```console\n$ gpucost doctor\n"):]
	body = body[:strings.Index(body, "```")]
	code, out, errOut := run("doctor", "--snapshot", filepath.Join("..", "..", "testdata", "dra.snapshot.json.gz"))
	if code != 0 {
		t.Fatalf("doctor: exit %d: %s", code, errOut)
	}
	lines := strings.Split(strings.TrimRight(body, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("the example has %d lines", len(lines))
	}
	for _, l := range lines {
		if !strings.Contains(out, l+"\n") {
			t.Errorf("docs/running.md shows a line doctor does not print for the DRA fleet:\n%q\n%s", l, out)
		}
	}

	methodology := read(t, "docs", "methodology.md")
	known := map[string]bool{}
	for _, m := range signals.Metrics() {
		known[m] = true
	}
	for _, m := range regexp.MustCompile("`(kube_resource[a-z_]+)`").FindAllStringSubmatch(methodology, -1) {
		if !known[m[1]] {
			t.Errorf("docs/methodology.md names %s, which no signal reads", m[1])
		}
	}
	for _, m := range []string{"kube_resourceclaim_status_allocation_device_info", "kube_resourceclaim_status_reserved_for", "kube_resourceslice_devices"} {
		if !strings.Contains(methodology, "`"+m+"`") {
			t.Errorf("docs/methodology.md does not name %s", m)
		}
	}

	// What to turn on, said the same way by the docs and by doctor's advice.
	var advice strings.Builder
	for _, c := range diagnoseDRA(snapshotWithClaimsMissing(t)) {
		advice.WriteString(c.text + " " + c.fix + "\n")
	}
	for _, want := range []string{"kube-state-metrics 2.21.0 or later", "resourceclaims", "resourceslices", "--resources"} {
		if !strings.Contains(advice.String(), want) || !strings.Contains(running, want) {
			t.Errorf("%q: in doctor's advice %v, in docs/running.md %v", want, strings.Contains(advice.String(), want), strings.Contains(running, want))
		}
	}
	for _, want := range []string{"--kubernetes-enable-dra", "KUBERNETES_ENABLE_DRA=true", "4.3.1-4.4.0"} {
		if !strings.Contains(running, want) {
			t.Errorf("docs/running.md does not give %q", want)
		}
	}
	if !strings.Contains(read(t, "README.md"), "docs/methodology.md#dynamic-resource-allocation") || !strings.Contains(methodology, "\n## Dynamic Resource Allocation\n") {
		t.Error("the README links to a methodology section that is not there")
	}
}

// snapshotWithClaimsMissing is the DRA fleet as a kube-state-metrics that exports no ResourceClaim shows it.
func snapshotWithClaimsMissing(t *testing.T) (*snapshot.Snapshot, *fleet.Fleet) {
	t.Helper()
	s, err := snapshot.Read(filepath.Join("..", "..", "testdata", "dra.snapshot.json.gz"))
	if err != nil {
		t.Fatal(err)
	}
	for _, sig := range []string{"dra_claim_devices", "dra_claim_pods", "node_dra_devices"} {
		delete(s.Range, sig)
		delete(s.Queries, sig)
	}
	return s, fleet.Build(s)
}

// TestRunningDocTrendExampleIsRealOutput checks the trend shown in docs/running.md is, line for line, the golden
// trend of the two demo fleets.
func TestRunningDocTrendExampleIsRealOutput(t *testing.T) {
	doc := read(t, "docs", "running.md")
	golden := map[string]bool{}
	for _, l := range strings.Split(read(t, "testdata", "golden", "demo.trend.txt"), "\n") {
		golden[l] = true
	}
	start := strings.Index(doc, "```text\n$ gpucost trend")
	if start < 0 {
		t.Fatal("no example trend in docs/running.md")
	}
	end := strings.Index(doc[start+8:], "```")
	n := 0
	for _, l := range strings.Split(doc[start+8:start+8+end], "\n") {
		if l == "" || strings.HasPrefix(l, "$ ") {
			continue
		}
		n++
		if !golden[l] {
			t.Errorf("docs/running.md example line is not in testdata/golden/demo.trend.txt:\n%q", l)
		}
	}
	if n < 25 {
		t.Errorf("only %d example lines checked", n)
	}
	// The flags and the schema the text names exist.
	_, _, help := run("trend", "-h")
	for _, flag := range []string{"-fail-over-share", "-fail-on-rising"} {
		if !strings.Contains(help, flag) || !strings.Contains(doc, "`-"+flag) {
			t.Errorf("%s: in the command's help %v, in docs/running.md %v", flag, strings.Contains(help, flag), strings.Contains(doc, "`-"+flag))
		}
	}
	if !strings.Contains(doc, report.TrendSchema) {
		t.Errorf("docs/running.md does not name the schema %s", report.TrendSchema)
	}
}

// docs/running.md says -o prometheus writes per-namespace, per-model and per-node-pool figures.
func TestRunningDocMetricsPerPool(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "running.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(doc), "per-namespace, per-model and per-node-pool figures") {
		t.Fatal("docs/running.md no longer says which figures -o prometheus writes")
	}
	code, out, errOut := run("scan", "--snapshot", filepath.Join("..", "..", "testdata", "pools.snapshot.json.gz"), "-o", "prometheus")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, want := range []string{
		"gpucost_namespace_requested_gpu_seconds{namespace=\"search\"}",
		"gpucost_model_gpu_seconds{",
		`gpucost_pool_nodes{pool="inference-spot",capacity="spot"} 4`,
		`gpucost_pool_nodes{pool="train-a100",capacity="on-demand"} 3`,
		`gpucost_pool_waste_gpu_seconds{pool="research",capacity="on-demand"}`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("metrics lack %q", want)
		}
	}
}

// docs/running.md says a model's metrics give its cost per million output tokens, or input tokens for a model that
// generates none; the demo fleet has both kinds.
func TestRunningDocModelMetrics(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "running.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(strings.Fields(string(doc)), " "), "A model's figures are its GPU time and its cost per million output tokens, or per million input tokens for a model that generates none") {
		t.Fatal("docs/running.md no longer says which figures a model has in -o prometheus")
	}
	code, out, errOut := run("scan", "--snapshot", filepath.Join("..", "..", "testdata", "demo.snapshot.json.gz"), "--price", "*=2", "-o", "prometheus")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, want := range []string{
		`gpucost_model_gpu_seconds{namespace="search",workload="Deployment/embedder"`,
		`gpucost_model_cost_per_million_tokens{namespace="ml",workload="Deployment/llama-70b"`,
		`gpucost_model_cost_per_million_input_tokens{namespace="search",workload="Deployment/embedder"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("metrics lack %q", want)
		}
	}
}

// docs/pricing.md: a node pool can have a price of its own, and it comes before the model's.
func TestPricingDocPoolPrice(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "pricing.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"| `pool:` and a node pool |", "1. your price for the node's pool,", "--price pool:inference-spot=0.28"} {
		if !strings.Contains(string(doc), want) {
			t.Fatalf("docs/pricing.md lacks %q", want)
		}
	}
	pools := filepath.Join("..", "..", "testdata", "pools.snapshot.json.gz")
	code, out, errOut := run("scan", "--snapshot", pools, "--price", "l4=0.70", "--price", "pool:inference-spot=0.28", "-o", "json")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	var r struct {
		Pools []struct {
			Pool            string  `json:"pool"`
			OfferedGPUHours float64 `json:"offered_gpu_hours"`
			Cost            float64 `json:"cost"`
		} `json:"pools"`
	}
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	rate := map[string]float64{}
	for _, p := range r.Pools {
		rate[p.Pool] = p.Cost / p.OfferedGPUHours
	}
	// Both pools are L4s: the spot pool at its own rate, the on-demand one at the model's.
	if math.Abs(rate["inference-spot"]-0.28) > 1e-9 || math.Abs(rate["research"]-0.70) > 1e-9 {
		t.Errorf("rates per GPU-hour = %v", rate)
	}
}

// The node pools example in docs/running.md is what the command prints on the recorded pools fleet, and the labels
// its table names are the ones gpucost reads.
func TestRunningDocNodePoolsExampleIsRealOutput(t *testing.T) {
	doc := read(t, "docs", "running.md")
	start := strings.Index(doc, "```text\n$ gpucost scan --prometheus http://localhost:9090 --price l4=0.70")
	if start < 0 {
		t.Fatal("no node pools example in docs/running.md")
	}
	end := strings.Index(doc[start+8:], "```")
	code, out, errOut := run("scan", "--snapshot", filepath.Join("..", "..", "testdata", "pools.snapshot.json.gz"),
		"--price", "l4=0.70", "--price", "a100-80gb=3.00", "--price", "pool:inference-spot=0.28")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	real := map[string]bool{}
	for _, l := range strings.Split(out, "\n") {
		real[l] = true
	}
	n := 0
	for _, l := range strings.Split(doc[start+8:start+8+end], "\n") {
		if l == "" || strings.HasPrefix(l, "$ ") {
			continue
		}
		n++
		if !real[l] {
			t.Errorf("docs/running.md example line is not what the command prints:\n%q", l)
		}
	}
	if n < 15 {
		t.Errorf("only %d example lines checked", n)
	}
	// Each label the table names, as kube-state-metrics spells it, is in the query that reads node labels.
	sig, ok := signals.ByName("node_labels")
	if !ok {
		t.Fatal("no node_labels signal")
	}
	q := sig.Variants[0].Query
	for label, exported := range map[string]string{
		"karpenter.sh/nodepool": "label_karpenter_sh_nodepool", "karpenter.sh/capacity-type": "label_karpenter_sh_capacity_type",
		"cloud.google.com/gke-nodepool": "label_cloud_google_com_gke_nodepool", "cloud.google.com/gke-spot": "label_cloud_google_com_gke_spot",
		"cloud.google.com/gke-preemptible": "label_cloud_google_com_gke_preemptible",
		"eks.amazonaws.com/nodegroup":      "label_eks_amazonaws_com_nodegroup", "eks.amazonaws.com/capacityType": "label_eks_amazonaws_com_capacity_type",
		"kubernetes.azure.com/agentpool": "label_kubernetes_azure_com_agentpool", "kubernetes.azure.com/scalesetpriority": "label_kubernetes_azure_com_scalesetpriority",
	} {
		if !strings.Contains(doc, "`"+label+"`") {
			t.Errorf("docs/running.md does not name %s", label)
		}
		if !strings.Contains(q, exported) {
			t.Errorf("the node_labels query does not read %s", exported)
		}
	}
}

// The methodology's account of the node pools table: which label wins, and how capacity is spelled.
func TestMethodologyOnNodePools(t *testing.T) {
	doc := read(t, "docs", "methodology.md")
	for _, want := range []string{"- **Node pools** adds the nodes up by the pool their labels name", "Five more fleets go the same", "Findings come from 14 rules"} {
		if !strings.Contains(doc, want) {
			t.Fatalf("docs/methodology.md lacks %q", want)
		}
	}
	// "the first of them the node carries, so a node Karpenter launched on EKS is in Karpenter's pool", and
	// capacity "spelled one way".
	s := snapshot.New("test", "synthetic", snapshot.Window{})
	s.Instant["node_labels"] = []prom.Sample{
		{Labels: prom.Labels{"node": "a", "label_karpenter_sh_nodepool": "inference", "label_eks_amazonaws_com_nodegroup": "ng", "label_karpenter_sh_capacity_type": "reserved"}},
		{Labels: prom.Labels{"node": "b", "label_eks_amazonaws_com_nodegroup": "ng", "label_eks_amazonaws_com_capacity_type": "ON_DEMAND"}},
		{Labels: prom.Labels{"node": "c", "label_cloud_google_com_gke_nodepool": "p", "label_cloud_google_com_gke_preemptible": "true"}},
		{Labels: prom.Labels{"node": "d", "label_kubernetes_azure_com_agentpool": "np", "label_kubernetes_azure_com_scalesetpriority": "spot"}},
	}
	for _, n := range []string{"a", "b", "c", "d"} {
		s.Range["node_gpu_allocatable"] = append(s.Range["node_gpu_allocatable"], prom.Series{
			Labels: prom.Labels{"node": n, "resource": "nvidia_com_gpu"}, Points: []prom.Point{{T: 1, V: 1}},
		})
	}
	f := fleet.Build(s)
	for node, want := range map[string][2]string{"a": {"inference", "reserved"}, "b": {"ng", "on-demand"}, "c": {"p", "preemptible"}, "d": {"np", "spot"}} {
		n := f.Nodes[node]
		if n == nil || n.Pool != want[0] || n.Capacity != want[1] {
			t.Errorf("node %s = %+v, want pool %s, capacity %s", node, n, want[0], want[1])
			continue
		}
		if !strings.Contains(doc, "`"+n.Capacity+"`") {
			t.Errorf("docs/methodology.md does not list the capacity %q", n.Capacity)
		}
	}
	// Six fleets are recorded: the demo and the five more.
	if n := len(synth.Scenarios()); n != 6 {
		t.Errorf("%d scenarios", n)
	}
}

// The README's paragraph on node pools: the link's section exists, doctor lists the labels, and the report of the
// recorded pools fleet has the table and the finding it promises.
func TestReadmeOnNodePools(t *testing.T) {
	readme := read(t, "README.md")
	if !strings.Contains(readme, "[node pools](docs/running.md#node-pools)") || !strings.Contains(read(t, "docs", "running.md"), "\n## Node pools\n") {
		t.Fatal("the README's link to the node pools section does not resolve")
	}
	if !strings.Contains(readme, "| GPU014 | **Node pool could run on fewer nodes**") {
		t.Error("the README's table of rules lacks GPU014")
	}
	_, doctor, _ := run("doctor", "--snapshot", filepath.Join("..", "..", "testdata", "demo.snapshot.json.gz"))
	if !strings.Contains(doctor, "--metric-labels-allowlist=nodes=[...]") {
		t.Errorf("doctor does not list the labels to export:\n%s", doctor)
	}
	code, out, errOut := run("scan", "--snapshot", filepath.Join("..", "..", "testdata", "pools.snapshot.json.gz"))
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, want := range []string{"\nNode pools\n", "inference-spot  spot ", "research        on-demand", "GPU014 Node pool could run on fewer nodes · pool/inference-spot"} {
		if !strings.Contains(out, want) {
			t.Errorf("the report lacks %q", want)
		}
	}
}

// The rules reference said an advice finding is info or low. GPU012's is high from 24 GPU-hours of work, so --fail-on
// high fails a job whose report has no waste, and GPU009 and GPU014 reach medium.
func TestSeverityDocNamesTheAdviceThatOutranksLow(t *testing.T) {
	_, section, ok := strings.Cut(read(t, "docs", "findings.md"), "\n## Severity\n")
	if !ok {
		t.Fatal("docs/findings.md has no Severity section")
	}
	advice := map[string]bool{}
	for _, r := range analyze.Rules {
		advice[r.Rule] = !r.Counted
	}
	out := filepath.Join(t.TempDir(), "report.json")
	seen := 0
	for _, name := range []string{"faults", "demo", "pools", "dra"} {
		if code, _, errOut := run("scan", "--snapshot", filepath.Join("..", "..", "testdata", name+".snapshot.json.gz"), "-o", "json", "--out", out); code != 0 {
			t.Fatalf("%s: exit %d: %s", name, code, errOut)
		}
		r, err := readReport(out)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range r.Findings {
			if !advice[f.Rule] || !f.Severity.AtLeast(analyze.Medium) {
				continue
			}
			seen++
			if !strings.Contains(section, f.Rule) {
				t.Errorf("%s: %s is %s, and the severity section does not name the rule:%s", name, f.Rule, f.Severity, section)
			}
		}
	}
	if seen == 0 {
		t.Error("no recorded fleet has an advice finding of medium or above")
	}
}

// The docs said the step widens where Prometheus would refuse the query, at 11,000 points, and over 30 days. It widens
// at 10,000 steps, for a margin: 35 days at the default step have 10,080, which Prometheus would answer.
func TestDocsOnWideningTheStep(t *testing.T) {
	for doc, want := range map[string]string{
		"running.md":     "Beyond 10,000 steps, 34 days at the default step, the step widens",
		"methodology.md": "a window longer than 10,000 steps is widened",
	} {
		if !strings.Contains(strings.Join(strings.Fields(read(t, "docs", doc)), " "), want) {
			t.Errorf("docs/%s lacks %q", doc, want)
		}
	}
	for days, widened := range map[int]bool{34: false, 35: true} {
		w, err := snapshot.PlanWindow(time.Duration(days)*24*time.Hour, 5*time.Minute, time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if got := time.Duration(w.Step) > 5*time.Minute; got != widened {
			t.Errorf("%d days: step %s, %d points", days, time.Duration(w.Step), w.Points())
		}
	}
}
