package collect

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/signals"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
)

type fake struct {
	mu            sync.Mutex
	names         []string
	namesErr      error
	namesWarnings []string
	queries       []string
	failQuery     string
}

func (f *fake) LabelValues(ctx context.Context, label string, m []string, s, e time.Time) ([]string, []string, error) {
	return f.names, f.namesWarnings, f.namesErr
}

func (f *fake) Query(ctx context.Context, q string, t time.Time) ([]prom.Sample, []string, error) {
	f.mu.Lock()
	f.queries = append(f.queries, q)
	f.mu.Unlock()
	if strings.HasPrefix(q, "group by (__name__)") {
		return []prom.Sample{{Labels: prom.Labels{"__name__": "kube_pod_owner"}, Value: 1}}, nil, nil
	}
	if f.failQuery != "" && strings.Contains(q, f.failQuery) {
		return nil, nil, errors.New("boom")
	}
	return []prom.Sample{{Labels: prom.Labels{"pod": "p"}, Value: 7}}, []string{"partial"}, nil
}

func (f *fake) QueryRange(ctx context.Context, q string, s, e time.Time, step time.Duration) ([]prom.Series, []string, error) {
	f.mu.Lock()
	f.queries = append(f.queries, q)
	f.mu.Unlock()
	return []prom.Series{{Labels: prom.Labels{"pod": "p"}, Points: []prom.Point{{T: 1, V: 1}}}}, nil, nil
}

func window(t *testing.T) snapshot.Window {
	w, err := snapshot.PlanWindow(time.Hour, time.Minute, time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestCollectPicksVariantsAndNotesGaps(t *testing.T) {
	f := &fake{names: []string{"DCGM_FI_DEV_GPU_UTIL", "kube_pod_container_resource_requests", "kube_pod_status_phase", "vllm:generation_tokens_total"}, failQuery: "vllm:generation_tokens_total"}
	snap, err := Collect(context.Background(), f, window(t), Options{Tool: "test", Source: "http://p"})
	if err != nil {
		t.Fatal(err)
	}
	if got := snap.Queries["gpu_activity"]; got != "DCGM_FI_DEV_GPU_UTIL / 100" {
		t.Errorf("gpu_activity query = %q", got)
	}
	if len(snap.Range["pod_gpu_requests"]) != 1 {
		t.Errorf("pod_gpu_requests = %v", snap.Range["pod_gpu_requests"])
	}
	if _, ok := snap.Instant["vllm_generation_tokens"]; ok {
		t.Error("a failed query left a result")
	}
	notes := strings.Join(snap.Notes, "\n")
	for _, want := range []string{"vllm_generation_tokens: query failed", "sglang_running: skipped", "opencost_gpu_hourly: skipped"} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes lack %q:\n%s", want, notes)
		}
	}
	if !snap.Has("DCGM_FI_DEV_GPU_UTIL") || snap.Has("DCGM_FI_DEV_FB_USED") {
		t.Errorf("present = %v", snap.Present)
	}
}

func TestDiscoverFallsBackToInstantQuery(t *testing.T) {
	f := &fake{namesErr: errors.New("match[] unsupported")}
	names, discovery, err := Discover(context.Background(), f, window(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 || names[0] != "kube_pod_owner" {
		t.Errorf("names = %v", names)
	}
	// The fallback can miss a metric that stopped before the window's end: the snapshot says it was used.
	if note := strings.Join(discovery, "\n"); !strings.Contains(note, "match[] unsupported") || !strings.Contains(note, "stopped before then") {
		t.Errorf("note = %q", note)
	}
	snap, err := Collect(context.Background(), f, window(t), Options{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, n := range snap.Notes {
		found = found || strings.HasPrefix(n, "metric discovery:")
	}
	if !found {
		t.Errorf("notes = %v", snap.Notes)
	}

	// A server that lists its names needs no note.
	if _, note, err := Discover(context.Background(), &fake{names: []string{"kube_pod_owner"}}, window(t)); err != nil || len(note) != 0 {
		t.Errorf("note = %q, err = %v", note, err)
	}
}

func TestCollectFailsWhenEveryQueryFails(t *testing.T) {
	f := &fake{names: []string{"kube_pod_owner"}, failQuery: "kube_pod_owner"}
	if _, err := Collect(context.Background(), f, window(t), Options{}); err == nil {
		t.Fatal("collected nothing without an error")
	}
}

// A signal with a variant that only adds to another's needs is skipped for want of the smaller set: the note
// names that, and not the metrics of Dynamic Resource Allocation the signal can do without.
func TestSkippedNoteNamesTheLeastASignalNeeds(t *testing.T) {
	for name, want := range map[string]string{
		"pod_last_terminated": "kube_pod_container_status_last_terminated_reason+kube_pod_container_resource_requests",
		"pod_ready":           "kube_pod_status_ready+kube_pod_container_resource_requests",
		"dra_claim_pods":      "kube_resourceclaim_status_reserved_for+kube_resourceclaim_status_allocation_device_info+kube_pod_status_phase",
		// Variants that are alternatives are all named.
		"gpu_activity": "DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO, DCGM_FI_PROF_GR_ENGINE_ACTIVE, DCGM_FI_DEV_GPU_UTIL_RATIO, DCGM_FI_DEV_GPU_UTIL",
	} {
		sig, ok := signals.ByName(name)
		if !ok {
			t.Fatalf("no signal %s", name)
		}
		if got := needsList(sig); got != want {
			t.Errorf("%s: %s", name, got)
		}
	}
}

// Thanos answers for the stores it reached and warns of the rest. For the list of metric names that warning was
// dropped, and every signal of the store that was down was "skipped, the server has none of" its metrics.
func TestDiscoveryWarningsAreNoted(t *testing.T) {
	f := &fake{names: []string{"kube_pod_owner"}, namesWarnings: []string{"store 10.0.0.7:10901 is down"}}
	snap, err := Collect(context.Background(), f, window(t), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if want := "metric discovery: server warning: store 10.0.0.7:10901 is down"; !slices.Contains(snap.Notes, want) {
		t.Errorf("notes lack %q: %v", want, snap.Notes)
	}
	// The server's own words, like any other warning's: redaction finds the address in them.
	snapshot.RedactWithKey(snap, []byte("k"))
	if joined := strings.Join(snap.Notes, "\n"); strings.Contains(joined, "10.0.0.7") {
		t.Errorf("the address survived redaction: %s", joined)
	}
}
