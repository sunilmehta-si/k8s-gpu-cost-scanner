package snapshot

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
)

func TestPlanWindow(t *testing.T) {
	end := time.Date(2026, 11, 12, 10, 7, 30, 0, time.UTC)
	w, err := PlanWindow(24*time.Hour, 5*time.Minute, end)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 11, 12, 10, 5, 0, 0, time.UTC); !w.End.Equal(want) {
		t.Errorf("end = %s, want %s (rounded down to the step)", w.End, want)
	}
	if w.Length() != 24*time.Hour || w.Points() != 289 || w.StepHours() != 5.0/60 {
		t.Errorf("window = %+v, points %d", w, w.Points())
	}
}

func TestPlanWindowWidensStep(t *testing.T) {
	w, err := PlanWindow(30*24*time.Hour, time.Minute, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if w.Points() > MaxPoints+1 {
		t.Errorf("%d points over 30 days at step %s", w.Points(), w.Step)
	}
	if time.Duration(w.Step) <= time.Minute {
		t.Errorf("step %s was not widened", w.Step)
	}
}

// The step goes into PromQL ranges in whole seconds; a fraction of one is rounded up, not dropped from the
// ranges alone.
func TestPlanWindowStepIsWholeSeconds(t *testing.T) {
	w, err := PlanWindow(time.Hour, 90*time.Second+500*time.Millisecond, time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if time.Duration(w.Step) != 91*time.Second {
		t.Errorf("step = %s, want 1m31s", time.Duration(w.Step))
	}
}

func TestPlanWindowRejects(t *testing.T) {
	now := time.Now()
	for _, c := range []struct{ length, step time.Duration }{{0, time.Minute}, {time.Hour, 0}, {time.Minute, time.Hour}, {time.Hour, 500 * time.Millisecond}} {
		if _, err := PlanWindow(c.length, c.step, now); err == nil {
			t.Errorf("PlanWindow(%s, %s) accepted", c.length, c.step)
		}
	}
}

func sample() *Snapshot {
	w, _ := PlanWindow(time.Hour, time.Minute, time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC))
	s := New("gpucost test", "synthetic", w)
	s.Range["gpu_util"] = []prom.Series{{Labels: prom.Labels{"gpu": "0"}, Points: []prom.Point{{T: 1, V: 0.5}}}}
	s.Instant["tokens"] = []prom.Sample{{Labels: prom.Labels{"pod": "a"}, Value: 42}}
	s.Note("no %s", "SGLang")
	s.Note("no %s", "SGLang")
	return s
}

func TestRoundTrip(t *testing.T) {
	for _, name := range []string{"s.json", "s.json.gz"} {
		path := filepath.Join(t.TempDir(), name)
		if err := Write(path, sample()); err != nil {
			t.Fatal(err)
		}
		got, err := Read(path)
		if err != nil {
			t.Fatal(err)
		}
		if got.Range["gpu_util"][0].Points[0].V != 0.5 || got.Instant["tokens"][0].Value != 42 {
			t.Errorf("%s: got %+v", name, got)
		}
		if len(got.Notes) != 1 || time.Duration(got.Window.Step) != time.Minute {
			t.Errorf("%s: notes %v, step %s", name, got.Notes, got.Window.Step)
		}
	}
}

// SECURITY.md: snapshots name the cluster's namespaces, pods, nodes and models, and are written readable by their owner
// only. One written over a file that others could read stayed readable by them.
func TestWriteIsReadableByItsOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no Unix permissions")
	}
	dir := t.TempDir()
	open := filepath.Join(dir, "open.json")
	if err := os.WriteFile(open, []byte("an earlier file"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(dir, "new.json"), open} {
		if err := Write(path, sample()); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %v, want 0600", filepath.Base(path), info.Mode().Perm())
		}
	}
	// A device is written to and left as it is.
	if err := Write(os.DevNull, sample()); err != nil {
		t.Error(err)
	}
}

func TestDecodeRejects(t *testing.T) {
	for name, in := range map[string]string{
		"no version": `{"window":{}}`,
		"newer":      `{"version":99,"window":{"start":"2026-01-01T00:00:00Z","end":"2026-01-02T00:00:00Z","step":"1m"}}`,
		"empty":      `{"version":1,"window":{"start":"2026-01-01T00:00:00Z","end":"2026-01-01T00:00:00Z","step":"1m"}}`,
		"not json":   `nope`,
	} {
		if _, err := Decode(strings.NewReader(in)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The JSON ends before the file does: gzip's checksum comes after it, and nothing read that far. A snapshot damaged on
// its way was analysed as if it were whole, with a digit changed here and there, and one with another behind it as if
// it were the first alone.
func TestReadChecksTheWholeFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.json.gz")
	if err := Write(path, sample()); err != nil {
		t.Fatal(err)
	}
	whole, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// The last eight bytes are the checksum and the length of what was compressed.
	damaged := bytes.Clone(whole)
	damaged[len(damaged)-8] ^= 1
	for name, content := range map[string][]byte{"another checksum": damaged, "cut short": whole[:len(whole)-3]} {
		os.WriteFile(path, content, 0o600)
		if _, err := Read(path); err == nil || !strings.Contains(err.Error(), "s.json.gz: ") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	var two bytes.Buffer
	Encode(&two, sample())
	Encode(&two, sample())
	if _, err := Decode(&two); err == nil || !strings.Contains(err.Error(), "more after the snapshot") {
		t.Errorf("two snapshots in one file: err = %v", err)
	}
	if _, err := Decode(strings.NewReader(`{"version":1,"window":{"start":"2026-01-01T00:00:00Z","end":"2026-01-02T00:00:00Z","step":"5m"}}` + "\r\n\n ")); err != nil {
		t.Errorf("white space at the end: %v", err)
	}
}

func TestDecodeFillsMaps(t *testing.T) {
	var buf bytes.Buffer
	s := sample()
	s.Range, s.Instant = nil, nil
	Encode(&buf, s)
	got, err := Decode(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if got.Range == nil || got.Instant == nil {
		t.Error("maps left nil")
	}
}

// A step gpucost never records at: under a second, longer than the window, or so short that a series over the window
// would have more points than a range query returns. Each point stands for one step, so a snapshot edited to
// "step":"1ms" read as a fleet that used next to no GPU-hours, and no error.
func TestDecodeRefusesAnImpossibleStep(t *testing.T) {
	const day = `{"version":1,"window":{"start":"2026-01-01T00:00:00Z","end":"2026-01-02T00:00:00Z","step":"%s"}}`
	for step, ok := range map[string]bool{"1ms": false, "999ms": false, "1s": false, "8s": false, "9s": true, "5m": true, "24h": true, "25h": false} {
		_, err := Decode(strings.NewReader(strings.Replace(day, "%s", step, 1)))
		if (err == nil) != ok {
			t.Errorf("step %s: %v", step, err)
		}
		if err != nil && !strings.Contains(err.Error(), "snapshot step "+step) {
			t.Errorf("step %s: the error does not name it: %v", step, err)
		}
	}
	// Every window gpucost plans is one it reads back.
	for _, length := range []time.Duration{time.Second, time.Hour, 24*time.Hour + time.Second, 30 * 24 * time.Hour, 365 * 24 * time.Hour} {
		w, err := PlanWindow(length, time.Second, time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		Encode(&buf, New("t", "synthetic", w))
		if _, err := Decode(&buf); err != nil {
			t.Errorf("a window of %s at %s: %v", length, w.Step, err)
		}
	}
}
