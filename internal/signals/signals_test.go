package signals

import (
	"strings"
	"testing"
	"time"
)

func TestNamesAreUnique(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range Catalog {
		if seen[s.Name] {
			t.Errorf("duplicate signal %s", s.Name)
		}
		seen[s.Name] = true
		if len(s.Variants) == 0 || s.Doc == "" || s.Source == "" {
			t.Errorf("%s: needs variants, a doc and a source", s.Name)
		}
		for _, v := range s.Variants {
			if len(v.Needs) == 0 || v.Query == "" {
				t.Errorf("%s: a variant without needs or query", s.Name)
			}
		}
	}
}

func TestChooseFollowsVariantOrder(t *testing.T) {
	s, _ := ByName("gpu_activity")
	cases := []struct {
		present []string
		want    string
	}{
		{[]string{"DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO", "DCGM_FI_DEV_GPU_UTIL"}, "DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO"},
		{[]string{"DCGM_FI_PROF_GR_ENGINE_ACTIVE", "DCGM_FI_DEV_GPU_UTIL"}, "DCGM_FI_PROF_GR_ENGINE_ACTIVE"},
		{[]string{"DCGM_FI_DEV_GPU_UTIL"}, "DCGM_FI_DEV_GPU_UTIL / 100"},
	}
	for _, c := range cases {
		present := map[string]bool{}
		for _, m := range c.present {
			present[m] = true
		}
		v, ok := s.Choose(present)
		if !ok || v.Query != c.want {
			t.Errorf("present %v: chose %q", c.present, v.Query)
		}
	}
	if _, ok := s.Choose(map[string]bool{}); ok {
		t.Error("chose a variant with nothing present")
	}
}

func TestOldMemoryFieldIsConvertedToBytes(t *testing.T) {
	s, _ := ByName("gpu_memory_used_bytes")
	v, _ := s.Choose(map[string]bool{"DCGM_FI_DEV_FB_USED": true})
	if !strings.Contains(v.Query, "* 1048576") {
		t.Errorf("MiB field not converted: %s", v.Query)
	}
}

func TestRender(t *testing.T) {
	s, _ := ByName("gpu_memory_total_bytes")
	v, _ := s.Choose(map[string]bool{"DCGM_FI_DEV_FB_USED": true, "DCGM_FI_DEV_FB_FREE": true})
	got := v.Render(24*time.Hour, 5*time.Minute)
	if !strings.Contains(got, "[86400s:300s]") || strings.Contains(got, "$") {
		t.Errorf("rendered %s", got)
	}
}

func TestMetricsListsEveryNeed(t *testing.T) {
	m := Metrics()
	for _, want := range []string{"DCGM_FI_DEV_FB_USED_BYTES", "vllm:kv_cache_usage_perc", "vllm:gpu_cache_usage_perc", "kube_pod_status_phase", "node_gpu_hourly_cost"} {
		found := false
		for _, x := range m {
			found = found || x == want
		}
		if !found {
			t.Errorf("Metrics() is missing %s", want)
		}
	}
}

// On a cluster that exports ResourceClaims, the signals about GPU pods also select the pods that hold GPUs through
// a claim; on any other cluster their queries are the ones they always were.
func TestClaimPodsJoinOnlyWithClaimMetrics(t *testing.T) {
	base := map[string]bool{
		"kube_pod_container_resource_requests": true, "kube_pod_container_status_restarts_total": true,
		"kube_pod_container_status_last_terminated_reason": true, "kube_pod_status_ready": true,
	}
	with := map[string]bool{"kube_resourceclaim_status_reserved_for": true, "kube_resourceclaim_status_allocation_device_info": true}
	for k := range base {
		with[k] = true
	}
	for _, name := range []string{"pod_restarts", "pod_last_terminated", "pod_ready"} {
		s, _ := ByName(name)
		v, ok := s.Choose(base)
		if !ok || strings.Contains(v.Query, "resourceclaim") {
			t.Errorf("%s without claim metrics: %v %s", name, ok, v.Query)
		}
		v, ok = s.Choose(with)
		if !ok || !strings.Contains(v.Query, `kube_resourceclaim_status_reserved_for{consumer_resource="pods"}`) || !strings.Contains(v.Query, `driver="gpu.nvidia.com"`) {
			t.Errorf("%s with claim metrics: %v %s", name, ok, v.Query)
		}
		// label_replace's "$1" is the only dollar a rendered query keeps.
		if got := strings.ReplaceAll(v.Render(24*time.Hour, 5*time.Minute), `"$1"`, ""); strings.Contains(got, "$") {
			t.Errorf("%s rendered with a placeholder left: %s", name, got)
		}
	}
	// One of the two claim metrics is not enough.
	delete(with, "kube_resourceclaim_status_allocation_device_info")
	s, _ := ByName("pod_ready")
	if v, _ := s.Choose(with); strings.Contains(v.Query, "resourceclaim") {
		t.Errorf("pod_ready with half the claim metrics: %s", v.Query)
	}
}

// A claim with administrative access to a device, a monitoring agent's, holds nothing: every query that reads what
// claims hold leaves it out.
func TestClaimsWithAdminAccessHoldNothing(t *testing.T) {
	reads := 0
	for _, sig := range Catalog {
		for _, v := range sig.Variants {
			for _, part := range strings.Split(v.Query, "kube_resourceclaim_status_allocation_device_info")[1:] {
				reads++
				if !strings.HasPrefix(part, `{driver="gpu.nvidia.com", admin_access!="true"}`) {
					t.Errorf("%s reads claims without leaving out admin access: ...%s", sig.Name, part[:min(60, len(part))])
				}
			}
		}
	}
	if reads < 4 {
		t.Errorf("%d queries read the claims' devices", reads)
	}
}
