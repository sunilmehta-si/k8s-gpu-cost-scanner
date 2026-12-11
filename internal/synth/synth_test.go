package synth

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestDemoIsDeterministic(t *testing.T) {
	var a, b bytes.Buffer
	if err := Demo().Generate().WriteOpenMetrics(&a); err != nil {
		t.Fatal(err)
	}
	Demo().Generate().WriteOpenMetrics(&b)
	if !bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Fatal("two runs of the demo scenario differ")
	}
	out := a.String()
	if !strings.HasSuffix(out, "# EOF\n") {
		t.Error("no # EOF")
	}
	for _, want := range []string{
		`DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO{Hostname="gpu-h100-b",UUID=`,
		`exported_pod="notebook-ana"`,
		`vllm:engine_sleep_state{engine="0",model_name="rl/policy-8b"`,
		`kube_node_labels{label_nvidia_com_gpu_product="NVIDIA-L4",node="gpu-l4-a"}`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("metrics lack %s", want)
		}
	}
}

func TestMetricFamiliesAreContiguous(t *testing.T) {
	var buf bytes.Buffer
	Demo().Generate().WriteOpenMetrics(&buf)
	seen := map[string]bool{}
	last := ""
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		name := line[:strings.IndexAny(line, "{ ")]
		if name != last {
			if seen[name] {
				t.Fatalf("metric %s appears in two places", name)
			}
			seen[name] = true
			last = name
		}
	}
}

// At no time do a node's pods hold more GPUs than it has: a job that ended frees its GPUs for the next.
func TestPodsStayWithinNodeCapacity(t *testing.T) {
	for name, sc := range Scenarios() {
		for at := time.Duration(0); at < sc.Window; at += 30 * time.Minute {
			used := map[string]int{}
			for _, wl := range sc.Workloads {
				for _, r := range wl.Replicas {
					to := r.To
					if to == 0 {
						to = sc.Window
					}
					if r.From <= at && at < to {
						used[r.Node] += r.GPUs
					}
				}
			}
			for _, n := range sc.Nodes {
				if used[n.Name] > n.GPUs {
					t.Errorf("%s: %s holds %d GPUs of %d at %s", name, n.Name, used[n.Name], n.GPUs, at)
				}
			}
		}
	}
}

// A pod that starts after another ended takes the GPU it freed, and never one a running pod holds.
func TestSlotsReuseFreedGPUs(t *testing.T) {
	t0 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	at := func(h int) time.Time { return t0.Add(time.Duration(h) * time.Hour) }
	s := slots{}
	got := []int{
		s.take("n", at(0), at(24)),  // 0, all day
		s.take("n", at(2), at(8)),   // 1
		s.take("n", at(2), at(8)),   // 2
		s.take("n", at(16), at(24)), // 1 again: freed at 08:00
		s.take("n", at(6), at(18)),  // 3: overlaps every earlier pod
		s.take("m", at(0), at(24)),  // another node counts from 0
	}
	if want := []int{0, 1, 2, 1, 3, 0}; !reflect.DeepEqual(got, want) {
		t.Errorf("indices = %v, want %v", got, want)
	}
}

func TestSparseIsOneInEight(t *testing.T) {
	sc := Demo()
	for _, step := range []time.Duration{time.Minute, 5 * time.Minute} {
		busy, n := 0, 0
		for ts := sc.End.Add(-sc.Window); ts.Before(sc.End); ts = ts.Add(step) {
			n++
			if sparse(ts, 1) > 0 {
				busy++
			}
		}
		if busy*8 != n {
			t.Errorf("step %s: busy %d of %d samples, want one in eight", step, busy, n)
		}
	}
}
