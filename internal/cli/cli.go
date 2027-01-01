// Package cli is gpucost's command line.
package cli

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/collect"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/fleet"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/price"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/push"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/report"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
)

// Exit codes.
const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

const usage = `gpucost finds the GPUs a Kubernetes inference cluster pays for and does not use,
and what each model costs per hour and per million tokens.

It reads kube-state-metrics, the NVIDIA DCGM exporter, the model servers' own metrics
(vLLM, SGLang, TGI, llama.cpp, TEI or Triton) and optionally OpenCost from Prometheus.
It never talks to the Kubernetes API and changes nothing.

Usage:
  gpucost scan    --prometheus URL [flags]   analyse a window and report waste and cost
  gpucost scan    --snapshot FILE  [flags]   analyse a recorded window again, offline
  gpucost record  --prometheus URL -o FILE   save a window's raw metrics for later
  gpucost diff    BEFORE.json AFTER.json     compare two JSON reports: new, resolved, changed
  gpucost trend   REPORT.json...             line up saved reports: how waste moved, what has stood longest
  gpucost render  REPORT.json -o FORMAT      write a saved JSON report as a table, Markdown, HTML or metrics
  gpucost doctor  --prometheus URL           check the cluster exports what gpucost needs
  gpucost explain [RULE]                     what a finding means and how to fix it
  gpucost version                            print the version

Run "gpucost COMMAND -h" for a command's flags.
`

// Main runs gpucost with the given arguments and returns the exit code.
func Main(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return exitUsage
	}
	cmd, rest := args[0], args[1:]
	var err error
	switch cmd {
	case "scan":
		err = runScan(ctx, rest, stdout, stderr)
	case "record":
		err = runRecord(ctx, rest, stdout, stderr)
	case "diff":
		err = runDiff(rest, stdout, stderr)
	case "trend":
		err = runTrend(rest, stdout, stderr)
	case "render":
		err = runRender(rest, stdout, stderr)
	case "doctor":
		err = runDoctor(ctx, rest, stdout, stderr)
	case "explain":
		err = runExplain(rest, stdout, stderr)
	case "version", "--version", "-version":
		fmt.Fprintln(stdout, toolName())
		return exitOK
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return exitOK
	default:
		fmt.Fprintf(stderr, "gpucost: unknown command %q\n\n%s", cmd, usage)
		return exitUsage
	}
	var ue usageError
	var ee exitErr
	switch {
	case err == nil:
		return exitOK
	case errors.Is(err, flag.ErrHelp):
		return exitOK
	case errors.As(err, &ue):
		fmt.Fprintf(stderr, "gpucost %s: %v\n", cmd, err)
		return exitUsage
	case errors.As(err, &ee):
		fmt.Fprintf(stderr, "gpucost %s: %v\n", cmd, err)
		return ee.code
	default:
		fmt.Fprintf(stderr, "gpucost %s: %v\n", cmd, err)
		return exitError
	}
}

type usageError struct{ error }

func usagef(format string, args ...any) error { return usageError{fmt.Errorf(format, args...)} }

// exitErr ends the program with a specific exit code, for a CI gate.
type exitErr struct {
	error
	code int
}

// stringList is a repeatable flag.
type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

// connFlags are the flags every command that talks to Prometheus shares.
type connFlags struct {
	url       string
	tokenFile string
	headers   stringList
	caFile    string
	timeout   time.Duration
	window    time.Duration
	step      time.Duration
	end       string
}

func (c *connFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&c.url, "prometheus", os.Getenv("GPUCOST_PROMETHEUS_URL"), "Prometheus-compatible server `URL` (or $GPUCOST_PROMETHEUS_URL)")
	// The help prints the default, and it is printed for every flag that cannot be read: without the password.
	server := fs.Lookup("prometheus")
	server.DefValue = prom.Redact(server.DefValue)
	fs.StringVar(&c.tokenFile, "token-file", "", "read a bearer token from `FILE` before each request")
	fs.Var(&c.headers, "header", "extra request header `Name: value`, repeatable (for example X-Scope-OrgID: team)")
	fs.StringVar(&c.caFile, "ca-file", "", "trust the CA certificates in `FILE` as well as the system's")
	fs.DurationVar(&c.timeout, "timeout", 2*time.Minute, "timeout for each query")
	fs.DurationVar(&c.window, "window", 24*time.Hour, "how far back to look")
	fs.DurationVar(&c.step, "step", 5*time.Minute, "resolution of range queries")
	fs.StringVar(&c.end, "end", "", "end of the window, RFC 3339 (default now)")
}

func (c *connFlags) client() (*prom.Client, error) {
	if c.url == "" {
		return nil, usagef("--prometheus is required (or set GPUCOST_PROMETHEUS_URL)")
	}
	hc, err := prom.HTTPClient(c.timeout, c.caFile)
	if err != nil {
		return nil, err
	}
	opts := []prom.Option{prom.WithHTTPClient(hc)}
	if token := strings.TrimSpace(os.Getenv("GPUCOST_PROMETHEUS_TOKEN")); token != "" && c.tokenFile == "" {
		opts = append(opts, prom.WithBearerToken(token))
	}
	if c.tokenFile != "" {
		opts = append(opts, prom.WithBearerTokenFile(c.tokenFile))
	}
	for i, h := range c.headers {
		name, value, ok := strings.Cut(h, ":")
		if !ok || strings.TrimSpace(name) == "" {
			// Not quoted: a header is where a token goes.
			return nil, usagef("--header number %d: want Name: value", i+1)
		}
		opts = append(opts, prom.WithHeader(strings.TrimSpace(name), strings.TrimSpace(value)))
	}
	return prom.New(c.url, opts...)
}

func (c *connFlags) windowAt(now time.Time) (snapshot.Window, error) {
	end := now
	if c.end != "" {
		t, err := time.Parse(time.RFC3339, c.end)
		if err != nil {
			return snapshot.Window{}, usagef("--end %q: %v", c.end, err)
		}
		end = t
	}
	w, err := snapshot.PlanWindow(c.window, c.step, end)
	if err != nil {
		return w, usagef("%v", err)
	}
	return w, nil
}

// collectSnapshot runs the queries for the window, reporting progress on stderr when verbose.
func (c *connFlags) collectSnapshot(ctx context.Context, stderr io.Writer, verbose bool) (*snapshot.Snapshot, error) {
	client, err := c.client()
	if err != nil {
		return nil, err
	}
	w, err := c.windowAt(time.Now())
	if err != nil {
		return nil, err
	}
	opts := collect.Options{Tool: toolName(), Source: client.URL()}
	if verbose {
		opts.Progress = func(signal string, err error) {
			if err != nil {
				fmt.Fprintf(stderr, "  %-26s failed: %v\n", signal, err)
				return
			}
			fmt.Fprintf(stderr, "  %-26s ok\n", signal)
		}
		fmt.Fprintf(stderr, "collecting %s to %s from %s\n", w.Start.Format(time.RFC3339), w.End.Format(time.RFC3339), client.URL())
	}
	return collect.Collect(ctx, client, w, opts)
}

// checkOffline refuses the flags that, given beside --snapshot, would be dropped and the report read as if they had
// not been: a server that is not asked, and a window that is not the snapshot's.
func checkOffline(fs *flag.FlagSet) error {
	var err error
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "prometheus":
			err = usagef("use either --snapshot or --prometheus, not both")
		case "window", "step", "end":
			if err == nil {
				err = usagef("--%s is for a scan of Prometheus: a snapshot has the window it was recorded over", f.Name)
			}
		}
	})
	return err
}

func runScan(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("scan", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var conn connFlags
	conn.register(fs)
	snapPath := fs.String("snapshot", "", "analyse this recorded snapshot instead of querying Prometheus")
	saveTo := fs.String("save-snapshot", "", "also save the collected snapshot to `FILE` (.gz to compress)")
	output := fs.String("o", "table", "output format: table, json, markdown, csv, html or prometheus")
	outFile := fs.String("out", "", "write the report to `FILE` instead of standard output")
	pushURL := fs.String("pushgateway", "", "also send the report's metrics to the Prometheus Pushgateway at `URL`")
	pushJob := fs.String("pushgateway-job", "gpucost", "the `job` the metrics are pushed under; its earlier metrics are replaced")
	verbose := fs.Bool("verbose", false, "show advice findings, collection progress and the PromQL used")
	pricesFile := fs.String("prices", "", "GPU prices CSV `FILE` (columns gpu, price_per_gpu_hour)")
	var priceFlags, namespaces, excluded, skipRules stringList
	fs.Var(&priceFlags, "price", "a GPU price `key=price`, repeatable, for example h100-80gb=4.10 or *=2.5")
	fs.Var(&namespaces, "namespace", "only report pods in this namespace, repeatable")
	fs.Var(&excluded, "exclude-namespace", "leave this namespace's pods out of the report, repeatable")
	fs.Var(&skipRules, "skip-rule", "turn a `rule` off, by ID or name such as GPU007 or oversized-gpu, repeatable")
	acceptFile := fs.String("accept", "", "leave the findings listed in `FILE` out of the totals and the gates: lines of RULE TARGET [until=YYYY-MM-DD] [reason]")
	currency := fs.String("currency", "USD", "currency the prices are in, for display")
	carbon := fs.Float64("carbon-intensity", 0, "the grid's carbon intensity in `grams` of CO2e per kWh, to turn the GPUs' energy into emissions")
	energyPrice := fs.Float64("energy-price", 0, "the `price` of a kWh, to turn the GPUs' energy into money")
	var g gate
	fs.Float64Var(&g.overCost, "fail-over-cost", 0, "exit 3 when recoverable waste costs more than this")
	fs.Float64Var(&g.overGPUHours, "fail-over-gpu-hours", 0, "exit 3 when recoverable waste is more GPU-hours than this")
	fs.StringVar(&g.onSeverity, "fail-on", "", "exit 3 when any finding is this severe or worse: high, medium or low")
	stepSummary := fs.String("step-summary", "", "also append the Markdown report to `FILE`, such as $GITHUB_STEP_SUMMARY")
	th := analyze.Defaults()
	fs.Float64Var(&th.IdleActivity, "idle-activity", th.IdleActivity, "a GPU is idle when its 95th-percentile activity is below this share")
	fs.Float64Var(&th.MinHours, "min-hours", th.MinHours, "judge only pods that held GPUs at least this many hours")
	fs.Float64Var(&th.KVTarget, "kv-target", th.KVTarget, "KV cache share one replica may fill at peak, for sizing replicas")
	fs.Float64Var(&th.RestartLoop, "restart-loop", th.RestartLoop, "a pod whose containers restarted this many `times` in the window is in a restart loop; 0 turns the rule off")
	fs.Float64Var(&th.IdleStretch, "idle-stretch", th.IdleStretch, "a model with no request for this many `hours` in a row could have scaled to zero; 0 turns the rule off")
	fs.Float64Var(&th.LowDuty, "low-duty", th.LowDuty, "a serving pod is mostly idle when busy for less than this share of its time")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return usageError{err}
	}
	if fs.NArg() > 0 {
		return usagef("unexpected argument %q", fs.Arg(0))
	}
	render, err := renderer(*output, *verbose)
	if err != nil {
		return err
	}
	if err := checkFinite(numFlag{"--idle-activity", th.IdleActivity}, numFlag{"--min-hours", th.MinHours},
		numFlag{"--kv-target", th.KVTarget}, numFlag{"--restart-loop", th.RestartLoop}, numFlag{"--idle-stretch", th.IdleStretch},
		numFlag{"--low-duty", th.LowDuty}, numFlag{"--carbon-intensity", *carbon}, numFlag{"--energy-price", *energyPrice}); err != nil {
		return err
	}
	if err := checkThresholds(th); err != nil {
		return err
	}
	g.costGiven, g.gpuHoursGiven = given(fs, "fail-over-cost"), given(fs, "fail-over-gpu-hours")
	g.severityGiven = given(fs, "fail-on")
	if err := g.validate(); err != nil {
		return err
	}
	for _, ns := range namespaces {
		if err := checkNamespace("--namespace", ns); err != nil {
			return err
		}
	}
	for _, ns := range excluded {
		// An empty one leaves nothing out, which is what it asks for.
		if ns == "" {
			continue
		}
		if err := checkNamespace("--exclude-namespace", ns); err != nil {
			return err
		}
	}
	if given(fs, "pushgateway-job") && *pushURL == "" {
		return usagef("--pushgateway-job needs --pushgateway: there is nowhere to push to")
	}
	table := price.NewTable()
	if *pricesFile != "" {
		if err := table.LoadCSV(*pricesFile); err != nil {
			return usagef("--prices: %v", err)
		}
	}
	for _, p := range priceFlags {
		if err := table.ParseFlag(p); err != nil {
			return usageError{err}
		}
	}

	if *pushURL != "" {
		if _, err := push.URL(*pushURL, *pushJob); err != nil {
			return usagef("--pushgateway: %v", err)
		}
	}
	if *carbon < 0 || *energyPrice < 0 {
		return usagef("--carbon-intensity and --energy-price must not be negative")
	}
	opts := analyze.Options{Thresholds: th, Currency: *currency, CarbonIntensity: *carbon, EnergyPrice: *energyPrice}
	if len(namespaces) > 0 {
		opts.Namespaces = map[string]bool{}
		for _, ns := range namespaces {
			opts.Namespaces[ns] = true
		}
	}
	if len(excluded) > 0 {
		opts.ExcludeNamespaces = map[string]bool{}
		for _, ns := range excluded {
			if opts.Namespaces[ns] {
				return usagef("--namespace and --exclude-namespace both name %s", ns)
			}
			opts.ExcludeNamespaces[ns] = true
		}
	}
	if len(skipRules) > 0 {
		opts.SkipRules = map[string]bool{}
		for _, name := range skipRules {
			rule, ok := analyze.FindRule(name)
			if !ok {
				return usagef("--skip-rule: no rule %q; gpucost explain lists them", name)
			}
			opts.SkipRules[rule.Rule] = true
		}
	}
	if *acceptFile != "" {
		af, err := os.Open(*acceptFile)
		if err != nil {
			return fmt.Errorf("--accept: %w", err)
		}
		opts.Accept, err = analyze.ParseAcceptances(af)
		af.Close()
		if err != nil {
			return usagef("--accept %s: %v", *acceptFile, err)
		}
	}

	var snap *snapshot.Snapshot
	switch {
	case *snapPath != "":
		if err := checkOffline(fs); err != nil {
			return err
		}
		snap, err = snapshot.Read(*snapPath)
	default:
		snap, err = conn.collectSnapshot(ctx, stderr, *verbose)
	}
	if err != nil {
		return err
	}
	if *saveTo != "" {
		if err := snapshot.Write(*saveTo, snap); err != nil {
			return fmt.Errorf("save snapshot: %w", err)
		}
	}

	f := fleet.Build(snap)
	rep := analyze.Run(f, snap, price.Resolve(table, f, snap), opts)
	if err := writeTo(*outFile, stdout, func(w io.Writer) error { return render(w, rep) }); err != nil {
		return err
	}
	if *stepSummary != "" {
		if err := appendSummary(*stepSummary, rep); err != nil {
			return fmt.Errorf("step summary: %w", err)
		}
	}
	if *pushURL != "" {
		var metrics bytes.Buffer
		if err := report.Prometheus(&metrics, rep); err != nil {
			return err
		}
		timeout := conn.timeout
		if timeout <= 0 {
			timeout = 30 * time.Second
		}
		// A client of its own: the token and headers given for Prometheus are not the Pushgateway's to see.
		if err := push.Metrics(ctx, &http.Client{Timeout: timeout}, *pushURL, *pushJob, metrics.Bytes()); err != nil {
			return fmt.Errorf("pushgateway: %w", err)
		}
		if *verbose {
			fmt.Fprintf(stderr, "pushed the metrics to %s as job %q\n", prom.Redact(*pushURL), *pushJob)
		}
	}
	if g.set() {
		return g.check(rep)
	}
	return nil
}

func runRecord(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("record", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var conn connFlags
	conn.register(fs)
	out := fs.String("o", "", "write the snapshot to `FILE` (.gz to compress); required")
	verbose := fs.Bool("verbose", false, "show collection progress")
	redact := fs.Bool("redact", false, "replace namespace, pod, node, model and GPU names with pseudonyms, to share the snapshot")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return usageError{err}
	}
	// The flag package stops at the first argument that is not a flag and reads none after it: going on would
	// drop a --redact that follows it without a word.
	if fs.NArg() > 0 {
		return usagef("unexpected argument %q", fs.Arg(0))
	}
	if *out == "" {
		return usagef("-o FILE is required")
	}
	snap, err := conn.collectSnapshot(ctx, stderr, *verbose)
	if err != nil {
		return err
	}
	if *redact {
		snapshot.Redact(snap)
	}
	if err := snapshot.Write(*out, snap); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "saved %s: %d range and %d instant signals over %s, %d notes\n",
		*out, len(snap.Range), len(snap.Instant), snap.Window.LengthText(), len(snap.Notes))
	return nil
}

func renderer(format string, verbose bool) (func(io.Writer, *analyze.Report) error, error) {
	switch format {
	case "table", "text":
		return func(w io.Writer, r *analyze.Report) error {
			return report.Text(w, r, report.TextOptions{Verbose: verbose})
		}, nil
	case "json":
		return report.JSON, nil
	case "markdown", "md":
		return report.Markdown, nil
	case "csv":
		return report.CSV, nil
	case "html":
		return report.HTML, nil
	case "prometheus", "prom":
		return report.Prometheus, nil
	}
	return nil, usagef("-o %q: want table, json, markdown, csv, html or prometheus", format)
}

// numFlag is a number flag's name and the value it was given.
type numFlag struct {
	name string
	v    float64
}

// checkFinite refuses NaN and infinity. Go's flag package reads both as numbers, and NaN passes every range check,
// since it compares false with everything: a NaN threshold changed the findings without a word.
func checkFinite(flags ...numFlag) error {
	for _, f := range flags {
		if math.IsNaN(f.v) || math.IsInf(f.v, 0) {
			return usagef("%s %g: want a number", f.name, f.v)
		}
	}
	return nil
}

// namespaceName is a Kubernetes namespace's name: a DNS label.
var namespaceName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

// checkNamespace refuses a name no namespace can have. It matches no pod, so the scan would be of nothing: a report
// without the pods' waste, and a gate that passes because an unset variable named the namespace.
func checkNamespace(name, ns string) error {
	switch {
	case namespaceName.MatchString(ns):
		return nil
	case strings.Contains(ns, ","):
		return usagef("%s %q is not a namespace: repeat the flag for each", name, ns)
	}
	return usagef("%s %q is not a namespace", name, ns)
}

func checkThresholds(t analyze.Thresholds) error {
	for name, v := range map[string]float64{"--idle-activity": t.IdleActivity, "--kv-target": t.KVTarget, "--low-duty": t.LowDuty} {
		if v <= 0 || v > 1 {
			return usagef("%s must be above 0 and at most 1, got %g", name, v)
		}
	}
	if t.MinHours < 0 {
		return usagef("--min-hours must not be negative")
	}
	if t.RestartLoop < 0 {
		return usagef("--restart-loop must not be negative")
	}
	if t.IdleStretch < 0 {
		return usagef("--idle-stretch must not be negative")
	}
	return nil
}

// writeTo writes a report to standard output or to a file. A file is written beside its final place and renamed
// into it, so that a reader, the node exporter's textfile collector for one, sees the old report or the new one and
// never half of either; a write that fails leaves the old report as it was.
func writeTo(path string, stdout io.Writer, write func(io.Writer) error) (err error) {
	// /dev/stdout is standard output, also when the shell sent that to a file: it then reads as a regular file, and
	// renaming over it is no way to write to it.
	if path == "" || path == "/dev/stdout" {
		return write(stdout)
	}
	// A new report is to be read, as far as the umask lets it be. One that replaces a report keeps that report's
	// permissions: a file its owner keeps at 0600 is not opened to everyone by being rewritten.
	replaced := false
	var mode os.FileMode
	if info, statErr := os.Stat(path); statErr == nil {
		// A device or a pipe is written in place: there is nothing to rename over.
		if !info.Mode().IsRegular() {
			f, err := os.OpenFile(path, os.O_WRONLY, 0)
			if err != nil {
				return err
			}
			defer func() {
				if cerr := f.Close(); err == nil {
					err = cerr
				}
			}()
			return write(f)
		}
		replaced, mode = true, info.Mode().Perm()
	}
	// Through a link, the file replaced is the one the link points to: renaming over the link would leave that file
	// as it was and take the link away.
	if path, err = resolveLink(path); err != nil {
		return err
	}
	tmp, err := createBeside(path)
	if err != nil {
		return about(err, path)
	}
	defer func() {
		if err != nil {
			os.Remove(tmp.Name())
			err = about(err, path)
		}
	}()
	if err = write(tmp); err != nil {
		tmp.Close()
		return err
	}
	if replaced {
		if err = tmp.Chmod(mode); err != nil {
			tmp.Close()
			return err
		}
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// createBeside creates a temporary file in the directory of path. os.CreateTemp would make it private to its owner,
// and only a chmod, which the umask does not limit, could open it again.
func createBeside(path string) (*os.File, error) {
	for {
		name := fmt.Sprintf(".%s.%d", filepath.Base(path), rand.Uint32())
		f, err := os.OpenFile(filepath.Join(filepath.Dir(path), name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if !errors.Is(err, os.ErrExist) {
			return f, err
		}
	}
}

// about makes an error about the temporary file one about the file it was to become: the first is gone by the time
// the error is read, and its name says nothing to the reader.
func about(err error, path string) error {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return &os.PathError{Op: pe.Op, Path: path, Err: pe.Err}
	}
	return err
}

// resolveLink returns the file a path leads to when its last part is a symbolic link, whether that file exists yet
// or not, and the path itself otherwise.
func resolveLink(path string) (string, error) {
	for range 40 {
		info, err := os.Lstat(path)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			return path, nil // what is wrong with it, if anything, shows when it is written
		}
		target, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(target) {
			// From the directory the link is in, which may be reached through a link of its own: ".." in the
			// target goes up from the real one.
			dir, err := filepath.EvalSymlinks(filepath.Dir(path))
			if err != nil {
				return "", err
			}
			target = filepath.Join(dir, target)
		}
		path = target
	}
	return "", fmt.Errorf("%s: too many links", path)
}
