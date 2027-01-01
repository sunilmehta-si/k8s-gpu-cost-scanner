package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/fleet"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
)

// fixture writes a small snapshot: one node of 2 GPUs and one pod holding one of them, idle, for 4 hours.
func fixture(t *testing.T) string {
	t.Helper()
	w, err := snapshot.PlanWindow(4*time.Hour, time.Hour, time.Date(2026, 11, 12, 4, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	var pts []prom.Point
	for i := 0; i <= 4; i++ {
		pts = append(pts, prom.Point{T: w.Start.Add(time.Duration(i) * time.Hour).UnixMilli(), V: 1})
	}
	zero := make([]prom.Point, len(pts))
	for i := range pts {
		zero[i] = prom.Point{T: pts[i].T, V: 0}
	}
	two := make([]prom.Point, len(pts))
	for i := range pts {
		two[i] = prom.Point{T: pts[i].T, V: 2}
	}
	s := snapshot.New("gpucost test", "synthetic", w)
	s.Range["pod_gpu_requests"] = []prom.Series{{Labels: prom.Labels{"namespace": "lab", "pod": "nb-0", "node": "g1", "resource": "nvidia_com_gpu"}, Points: pts}}
	s.Range["node_gpu_allocatable"] = []prom.Series{{Labels: prom.Labels{"node": "g1", "resource": "nvidia_com_gpu"}, Points: two}}
	s.Range["gpu_activity"] = []prom.Series{{Labels: prom.Labels{"exported_namespace": "lab", "exported_pod": "nb-0", "UUID": "GPU-1", "modelName": "NVIDIA L4"}, Points: zero}}
	s.Present = []string{"DCGM_FI_PROF_GR_ENGINE_ACTIVE", "kube_node_status_allocatable", "kube_pod_container_resource_requests", "kube_pod_status_phase"}
	s.Queries["gpu_activity"] = "DCGM_FI_PROF_GR_ENGINE_ACTIVE"
	path := filepath.Join(t.TempDir(), "s.json.gz")
	if err := snapshot.Write(path, s); err != nil {
		t.Fatal(err)
	}
	return path
}

func run(args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := Main(context.Background(), args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestScanSnapshotTable(t *testing.T) {
	code, out, errOut := run("scan", "--snapshot", fixture(t), "--price", "l4=0.70")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, want := range []string{"GPU001 GPUs held but never used · lab/Pod/nb-0 · 5.0 GPU-hours · $3.50", "GPU004 GPUs no pod requested · node/g1"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestScanSnapshotJSONToFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "r.json")
	code, _, errOut := run("scan", "--snapshot", fixture(t), "-o", "json", "--out", path, "--namespace", "lab")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	var r map[string]any
	b, _ := readFile(path)
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	if r["schema"] != "gpucost.report/v1" {
		t.Errorf("schema = %v", r["schema"])
	}
}

func TestUsageErrors(t *testing.T) {
	snap := fixture(t)
	cases := [][]string{
		{"scan"},
		{"scan", "--snapshot", snap, "-o", "yaml"},
		{"scan", "--snapshot", snap, "--idle-activity", "5"},
		{"scan", "--snapshot", snap, "--price", "l4"},
		{"scan", "--snapshot", snap, "--prometheus", "http://p:9090"},
		{"scan", "--prometheus", "http://p:9090", "--end", "yesterday"},
		{"scan", "--snapshot", snap, "extra"},
		{"record", "--prometheus", "http://p:9090"},
		{"nope"},
		{},
	}
	for _, args := range cases {
		if code, _, _ := run(args...); code != exitUsage {
			t.Errorf("gpucost %v: exit %d, want %d", args, code, exitUsage)
		}
	}
}

// The flag package stops reading flags at the first argument that is not one. scan refuses such an argument;
// record and doctor went on without it and without every flag after it: "record -o FILE --verbose true --redact"
// saved the snapshot with every name in it and said it was saved.
func TestRecordAndDoctorRefuseAnArgumentTheyWouldIgnore(t *testing.T) {
	// A Prometheus that has none of the metrics: every signal is skipped, and the snapshot is saved all the same.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"status":"success","data":[]}`)
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "s.json")
	code, out, errOut := run("record", "--prometheus", srv.URL, "-o", path, "--verbose", "true", "--redact")
	if code != exitUsage || !strings.Contains(errOut, `unexpected argument "true"`) {
		t.Errorf("record with a stray argument: exit %d, want %d\n%s%s", code, exitUsage, out, errOut)
	}
	if b, err := os.ReadFile(path); err == nil {
		t.Errorf("a snapshot was saved, and --redact after the stray argument was not read:\n%.200s", b)
	}
	// Without the stray argument the same flags save a redacted snapshot.
	if code, _, errOut := run("record", "--prometheus", srv.URL, "-o", path, "--verbose", "--redact"); code != 0 {
		t.Fatalf("record: exit %d: %s", code, errOut)
	}
	if s, err := snapshot.Read(path); err != nil || s.Source != "redacted" {
		t.Errorf("record --redact: %v, source %q", err, s.Source)
	}
	if code, _, errOut := run("doctor", "--snapshot", fixture(t), "extra"); code != exitUsage || !strings.Contains(errOut, `unexpected argument "extra"`) {
		t.Errorf("doctor with a stray argument: exit %d, want %d\n%s", code, exitUsage, errOut)
	}
}

func TestVersionAndHelp(t *testing.T) {
	if code, out, _ := run("version"); code != 0 || !strings.HasPrefix(out, "gpucost ") {
		t.Errorf("version: %d %q", code, out)
	}
	if code, out, _ := run("help"); code != 0 || !strings.Contains(out, "gpucost scan") {
		t.Errorf("help: %d %q", code, out)
	}
	if code, _, _ := run("scan", "-h"); code != 0 {
		t.Errorf("scan -h: exit %d", code)
	}
}

func TestMissingSnapshotIsAnError(t *testing.T) {
	if code, _, errOut := run("scan", "--snapshot", "/nonexistent.json"); code != exitError || errOut == "" {
		t.Errorf("exit %d, stderr %q", code, errOut)
	}
}

func TestRedactedSnapshotAnalysesTheSame(t *testing.T) {
	s, err := snapshot.Read(filepath.Join("..", "..", "testdata", "demo.snapshot.json.gz"))
	if err != nil {
		t.Fatal(err)
	}
	snapshot.Redact(s)
	path := filepath.Join(t.TempDir(), "redacted.json.gz")
	snapshot.Write(path, s)
	prices := filepath.Join("..", "..", "testdata", "demo.prices.csv")
	_, plain, _ := run("scan", "--snapshot", filepath.Join("..", "..", "testdata", "demo.snapshot.json.gz"), "--prices", prices, "-o", "json")
	_, redacted, _ := run("scan", "--snapshot", path, "--prices", prices, "-o", "json")
	pick := func(out string) (float64, int) {
		var r struct {
			Summary struct {
				WasteGPUHours float64 `json:"waste_gpu_hours"`
			} `json:"summary"`
			Findings []any `json:"findings"`
		}
		json.Unmarshal([]byte(out), &r)
		return r.Summary.WasteGPUHours, len(r.Findings)
	}
	h1, n1 := pick(plain)
	h2, n2 := pick(redacted)
	if h1 == 0 || h1 != h2 || n1 != n2 {
		t.Errorf("plain %.2f GPU-hours in %d findings, redacted %.2f in %d", h1, n1, h2, n2)
	}
	if strings.Contains(redacted, "legacy-mistral") || strings.Contains(redacted, "notebook-ana") {
		t.Error("names leaked through redaction")
	}
}

// The help text names every model server gpucost reads, as do the README's opening and its table of what it needs.
func TestHelpAndReadmeNameEveryModelServer(t *testing.T) {
	readme, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range fleet.Engines {
		if !strings.Contains(usage, e.Name) {
			t.Errorf("gpucost help does not name %s", e.Name)
		}
		if strings.Count(string(readme), e.Name) < 2 {
			t.Errorf("README names %s fewer than twice", e.Name)
		}
	}
}

func TestScanSkipRuleAndExcludeNamespace(t *testing.T) {
	demo := filepath.Join("..", "..", "testdata", "demo.snapshot.json.gz")
	code, out, errOut := run("scan", "--snapshot", demo, "--price", "*=2", "--skip-rule", "gpu001", "--skip-rule", "stranded-gpus", "--exclude-namespace", "rl")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, gone := range []string{" GPU001 ", " GPU004 ", "rl/Deployment/policy-server"} {
		if strings.Contains(out, gone) {
			t.Errorf("report still has %q:\n%s", gone, out)
		}
	}
	for _, want := range []string{"\nRules turned off: GPU001, GPU004\n", " GPU005 ", "10 GPU pods"} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
	for _, args := range [][]string{
		{"--skip-rule", "GPU999"},
		{"--namespace", "ml", "--exclude-namespace", "ml"},
	} {
		code, _, errOut := run(append([]string{"scan", "--snapshot", demo}, args...)...)
		if code != 2 {
			t.Errorf("%v: exit %d, want 2: %s", args, code, errOut)
		}
	}
}

// The example acceptances file is read as it stands, and does what its comments say on the demo fleet.
func TestScanAcceptExampleFile(t *testing.T) {
	demo := filepath.Join("..", "..", "testdata", "demo.snapshot.json.gz")
	accepted := filepath.Join("..", "..", "examples", "accepted.txt")
	_, plain, _ := run("scan", "--snapshot", demo, "--price", "h100-80gb=4", "--price", "l4=0.7")
	code, out, errOut := run("scan", "--snapshot", demo, "--price", "h100-80gb=4", "--price", "l4=0.7", "--accept", accepted)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, want := range []string{
		"  Accepted, and in no total above: 3 findings · ",
		"\nAccepted findings\n",
		"  GPU004 GPUs no pod requested · node/gpu-h100-b · ",
		"         accepted until 2027-01-31: reserved for the January launch\n",
		"  GPU001 GPUs held but never used · research/Pod/notebook-ana · ",
		"  GPU002 Model served no traffic · ml/Deployment/legacy-mistral · ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
	// The three are in the plain report's findings and not in this one's.
	head := out[:strings.Index(out, "\nAccepted findings\n")]
	for _, target := range []string{"node/gpu-h100-b", "research/Pod/notebook-ana", "ml/Deployment/legacy-mistral"} {
		if !strings.Contains(plain, "· "+target+" · ") {
			t.Errorf("the plain report has no finding on %s", target)
		}
		if strings.Contains(head[strings.Index(head, "\nFindings\n"):strings.Index(head, "\nModels\n")], "· "+target+" · ") {
			t.Errorf("%s is still among the findings:\n%s", target, head)
		}
	}
	if strings.Contains(out, "  ! ") {
		t.Errorf("a stale acceptance in the example:\n%s", out)
	}
}

func TestScanAcceptGatesAndErrors(t *testing.T) {
	demo := filepath.Join("..", "..", "testdata", "demo.snapshot.json.gz")
	dir := t.TempDir()
	write := func(name, text string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// Every high finding accepted: the gate on high findings passes, and it failed without.
	all := write("all.txt", "GPU005 ml/*/* \nGPU004 node/* \nGPU002 */*/* \nGPU001 */*/* \n")
	if code, _, _ := run("scan", "--snapshot", demo, "--fail-on", "high"); code != 3 {
		t.Fatalf("the demo fleet passes --fail-on high: exit %d", code)
	}
	if code, out, errOut := run("scan", "--snapshot", demo, "--fail-on", "high", "--accept", all); code != 0 {
		t.Errorf("exit %d with every high finding accepted: %s\n%s", code, errOut, out)
	}
	// A stale line is pointed out; a broken one stops the scan.
	stale := write("stale.txt", "GPU004 node/retired-node until=2026-01-01 old\n")
	if _, out, _ := run("scan", "--snapshot", demo, "--accept", stale); !strings.Contains(out, "  ! line 1: the acceptance of GPU004 on node/retired-node covers no finding of this report") {
		t.Errorf("no note on the stale line:\n%s", out)
	}
	if code, _, errOut := run("scan", "--snapshot", demo, "--accept", write("bad.txt", "GPU004\n")); code != 2 || !strings.Contains(errOut, "line 1: want a rule and a target") {
		t.Errorf("exit %d: %s", code, errOut)
	}
	if code, _, errOut := run("scan", "--snapshot", demo, "--accept", filepath.Join(dir, "missing.txt")); code == 0 || !strings.Contains(errOut, "--accept") {
		t.Errorf("exit %d: %s", code, errOut)
	}
}

func TestScanCarbonIntensityAndEnergyPrice(t *testing.T) {
	demo := filepath.Join("..", "..", "testdata", "demo.snapshot.json.gz")
	code, out, errOut := run("scan", "--snapshot", demo, "--carbon-intensity", "385", "--energy-price", "0.12")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, want := range []string{"         49.8 kg CO2e at 385 g CO2e/kWh\n", "         $15.52 of electricity at $0.12/kWh\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out[:900])
		}
	}
	_, md, _ := run("scan", "--snapshot", demo, "--carbon-intensity", "385", "-o", "markdown")
	if !strings.Contains(md, "| | 49.8 kg CO2e at 385 g CO2e/kWh |") {
		t.Errorf("markdown lacks the emissions:\n%s", md[:900])
	}
	if code, _, _ := run("scan", "--snapshot", demo, "--carbon-intensity", "-1"); code != 2 {
		t.Errorf("a negative intensity: exit %d", code)
	}
}

func TestScanHTML(t *testing.T) {
	demo := filepath.Join("..", "..", "testdata", "demo.snapshot.json.gz")
	out := filepath.Join(t.TempDir(), "report.html")
	code, _, errOut := run("scan", "--snapshot", demo, "--prices", filepath.Join("..", "..", "testdata", "demo.prices.csv"), "-o", "html", "--out", out)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	page, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<!DOCTYPE html>", "<h2>Findings</h2>", "<td>GPU005</td>", "<h2>GPUs by hour of day (UTC)</h2>", "<h2>Nodes</h2>", "<td>gpu-h100-a</td>", "</html>"} {
		if !strings.Contains(string(page), want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if code, _, errOut := run("scan", "--snapshot", demo, "-o", "pdf"); code != 2 || !strings.Contains(errOut, "want table, json, markdown, csv, html or prometheus") {
		t.Errorf("an unknown format: exit %d: %s", code, errOut)
	}
}

func TestScanPrometheusMetrics(t *testing.T) {
	demo := filepath.Join("..", "..", "testdata", "demo.snapshot.json.gz")
	code, out, errOut := run("scan", "--snapshot", demo, "--prices", filepath.Join("..", "..", "testdata", "demo.prices.csv"), "-o", "prometheus")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, want := range []string{
		"gpucost_nodes 4\n", "gpucost_gpu_pods 11\n", `gpucost_findings{severity="high"} 4` + "\n",
		`gpucost_finding_waste_gpu_seconds{rule="GPU004",slug="stranded-gpus",severity="high",target="node/gpu-h100-b"} `,
		`gpucost_namespace_requested_gpu_seconds{namespace="ml"} `,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("metrics lack %q", want)
		}
	}
	// The waste in the metrics is the report's: 226.3 GPU-hours and $727.41.
	for name, want := range map[string]float64{"gpucost_waste_gpu_seconds": 226.3 * 3600, `gpucost_waste_cost{currency="USD"}`: 727.41} {
		i := strings.Index(out, "\n"+name+" ")
		if i < 0 {
			t.Fatalf("no %s", name)
		}
		var got float64
		fmt.Sscanf(out[i+len(name)+2:], "%g", &got)
		if math.Abs(got-want) > want*0.0005 {
			t.Errorf("%s = %v, want about %v", name, got, want)
		}
	}
}

// Go's flag package reads "NaN" and "Inf" as numbers. A NaN threshold passed every range check, since NaN compares
// false with everything, and changed the findings without a word.
func TestScanRefusesThresholdsThatAreNotNumbers(t *testing.T) {
	snap := fixture(t)
	for _, flag := range []string{"--idle-activity", "--kv-target", "--low-duty", "--min-hours", "--restart-loop", "--idle-stretch", "--carbon-intensity", "--energy-price"} {
		for _, v := range []string{"NaN", "Inf"} {
			code, _, errOut := run("scan", "--snapshot", snap, flag, v)
			if code != exitUsage || !strings.Contains(errOut, flag) {
				t.Errorf("%s %s: exit %d, want %d naming the flag; stderr %q", flag, v, code, exitUsage, errOut)
			}
		}
	}
}

// A snapshot has the window it was recorded over. --window, --step and --end beside it were read and dropped, and a
// week's snapshot scanned with --window 24h gave the week's waste for the day's.
func TestSnapshotRefusesAnotherWindow(t *testing.T) {
	snap := fixture(t)
	for _, cmd := range []string{"scan", "doctor"} {
		for _, args := range [][]string{{"--window", "1h"}, {"--step", "1m"}, {"--end", "2026-11-12T02:00:00Z"}} {
			code, out, errOut := run(append([]string{cmd, "--snapshot", snap}, args...)...)
			if code != exitUsage || out != "" || !strings.Contains(errOut, args[0]+" is for a scan of Prometheus: a snapshot has the window it was recorded over") {
				t.Errorf("%s %v: exit %d, want %d: %s", cmd, args, code, exitUsage, errOut)
			}
		}
		// The flags that say how to reach the server change nothing in the report.
		if code, _, errOut := run(cmd, "--snapshot", snap, "--timeout", "10s", "--header", "X-Scope-OrgID: ml"); code != 0 {
			t.Errorf("%s: exit %d: %s", cmd, code, errOut)
		}
	}
}

// The flag package prints a flag's default in the help, and the help under every flag it cannot read. The server's
// default is the environment's URL, whose password was printed whole, into a CI job's log for one mistyped flag.
func TestHelpDoesNotPrintTheServersPassword(t *testing.T) {
	password := "hunter" + "22"
	t.Setenv("GPUCOST_PROMETHEUS_URL", "http://ci:"+password+"@prometheus.invalid:9090")
	for _, args := range [][]string{{"scan", "-h"}, {"record", "--no-such-flag"}, {"doctor", "-h"}} {
		_, out, errOut := run(args...)
		if strings.Contains(out+errOut, password) || !strings.Contains(errOut, "redacted@prometheus.invalid:9090") {
			t.Errorf("%v: the help has the password, or does not name the server:\n%s%s", args, out, errOut)
		}
	}
}

// A token from a mounted secret or a command's output ends in a line feed as a rule. In a token file it was cut off; in
// the environment it made the Authorization header one the HTTP client refuses, and every request failed.
func TestTokenFromTheEnvironmentIsTrimmed(t *testing.T) {
	seen := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get("Authorization")
		io.WriteString(w, `{"status":"success","data":[]}`)
	}))
	defer srv.Close()
	t.Setenv("GPUCOST_PROMETHEUS_TOKEN", "abc\n")
	path := filepath.Join(t.TempDir(), "s.json")
	if code, _, errOut := run("record", "--prometheus", srv.URL, "-o", path); code != 0 || seen != "Bearer abc" {
		t.Errorf("exit %d, Authorization %q: %s", code, seen, errOut)
	}
}

// A --header without its colon is refused, and it is a header with a token in it as often as not: the refusal, which
// goes to the job's log, quoted it whole.
func TestARefusedHeaderIsNotPrinted(t *testing.T) {
	token := "tok" + "en-value"
	for _, h := range []string{"Authorization=Bearer " + token, "Bearer " + token, ": " + token} {
		code, _, errOut := run("scan", "--prometheus", "http://prometheus.invalid:9090", "--header", "X-Scope-OrgID: a", "--header", h)
		if code != exitUsage || strings.Contains(errOut, token) || !strings.Contains(errOut, "--header number 2: want Name: value") {
			t.Errorf("%q: exit %d: %s", h, code, errOut)
		}
	}
}

// A mistake in these flags was found after the whole window had been queried, minutes of work on a large fleet, and
// after --save-snapshot had written its file. With the server down the scan failed on that, with exit code 1.
func TestScanFindsAMistakenFlagBeforeItQueries(t *testing.T) {
	queries := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries++
		io.WriteString(w, `{"status":"success","data":[]}`)
	}))
	defer srv.Close()
	bad := filepath.Join(t.TempDir(), "accepted.txt")
	if err := os.WriteFile(bad, []byte("GPU999 node/gpu-a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"--skip-rule", "GPU999"}, exitUsage, `--skip-rule: no rule "GPU999"`},
		{[]string{"--accept", bad}, exitUsage, `line 1: no rule "GPU999"`},
		{[]string{"--accept", filepath.Join(t.TempDir(), "gone.txt")}, exitError, "--accept: "},
		{[]string{"--namespace", "ml", "--exclude-namespace", "ml"}, exitUsage, "both name ml"},
		{[]string{"--carbon-intensity", "-1"}, exitUsage, "must not be negative"},
		{[]string{"--pushgateway", "pushgateway:9091"}, exitUsage, "--pushgateway: "},
	} {
		queries = 0
		saved := filepath.Join(t.TempDir(), "saved.json")
		code, _, errOut := run(append([]string{"scan", "--prometheus", srv.URL, "--save-snapshot", saved}, c.args...)...)
		if code != c.code || !strings.Contains(errOut, c.want) {
			t.Errorf("%v: exit %d, want %d: %s", c.args, code, c.code, errOut)
		}
		if _, err := os.Stat(saved); queries > 0 || err == nil {
			t.Errorf("%v: refused after %d queries, snapshot saved: %v", c.args, queries, err == nil)
		}
	}
}
