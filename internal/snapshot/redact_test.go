package snapshot

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
)

func TestRedact(t *testing.T) {
	s := sample()
	s.Source = "https://prometheus.corp.example"
	s.Range["pod_gpu_requests"] = []prom.Series{{Labels: prom.Labels{"namespace": "payments-ml", "pod": "fraud-model-0", "node": "gke-prod-a100-7", "resource": "nvidia_com_gpu"}}}
	s.Range["gpu_activity"] = []prom.Series{{Labels: prom.Labels{"exported_namespace": "payments-ml", "exported_pod": "fraud-model-0", "Hostname": "gke-prod-a100-7", "modelName": "NVIDIA A100-SXM4-80GB", "UUID": "GPU-1234"}}}
	s.Instant["pod_owner"] = []prom.Sample{{Labels: prom.Labels{"namespace": "payments-ml", "pod": "fraud-model-0", "owner_kind": "ReplicaSet", "owner_name": "fraud-model-6d5"}}}
	RedactWithKey(s, []byte("k"))

	var buf bytes.Buffer
	Encode(&buf, s)
	out := buf.String()
	for _, secret := range []string{"payments-ml", "fraud-model", "gke-prod", "GPU-1234", "corp.example"} {
		if strings.Contains(out, secret) {
			t.Errorf("redacted snapshot still contains %q", secret)
		}
	}
	for _, kept := range []string{"nvidia_com_gpu", "NVIDIA A100-SXM4-80GB", "ReplicaSet"} {
		if !strings.Contains(out, kept) {
			t.Errorf("redaction removed %q, which the analysis needs", kept)
		}
	}
	req := s.Range["pod_gpu_requests"][0].Labels
	act := s.Range["gpu_activity"][0].Labels
	if req["pod"] != act["exported_pod"] || req["namespace"] != act["exported_namespace"] || req["node"] != act["Hostname"] {
		t.Errorf("one name got two pseudonyms: %v vs %v", req, act)
	}
	if !strings.HasPrefix(req["pod"], "pod-") || !strings.HasPrefix(req["node"], "node-") {
		t.Errorf("pseudonyms = %v", req)
	}
}

// ResourceClaims carry names too: a claim made from a template is named after its pod, and a pool after its node.
func TestRedactResourceClaims(t *testing.T) {
	s := sample()
	s.Range["dra_claim_pods"] = []prom.Series{{Labels: prom.Labels{"namespace": "payments-ml", "resourceclaim": "fraud-model-0-gpus-x7k2p", "pod": "fraud-model-0", "node": "gke-prod-h100-3"}}}
	s.Range["dra_claim_devices"] = []prom.Series{{Labels: prom.Labels{"namespace": "payments-ml", "resourceclaim": "fraud-model-0-gpus-x7k2p", "pool": "gke-prod-h100-3", "device": "gpu-2-mig-1g24gb-19-0"}}}
	s.Range["node_dra_devices"] = []prom.Series{{Labels: prom.Labels{"node": "gke-prod-h100-3", "pool": "gke-prod-h100-3"}}}
	// The DCGM exporter names the claim, its namespace and the pool on the series of a GPU held through one.
	s.Range["gpu_activity"] = []prom.Series{{Labels: prom.Labels{
		"Hostname": "gke-prod-h100-3", "exported_namespace": "payments-ml", "exported_pod": "fraud-model-0",
		"dra_claim_name": "fraud-model-0-gpus-x7k2p", "dra_claim_namespace": "payments-ml", "dra_pool_name": "gke-prod-h100-3",
		"dra_driver_name": "gpu.nvidia.com", "dra_device_name": "gpu-2-mig-1g24gb-19-0", "dra_mig_profile": "1g.24gb", "dra_mig_device_uuid": "MIG-9f3c",
	}}}
	RedactWithKey(s, []byte("k"))
	if l := s.Range["gpu_activity"][0].Labels; l["dra_claim_name"] != s.Range["dra_claim_pods"][0].Labels["resourceclaim"] || l["dra_pool_name"] != l["Hostname"] ||
		l["dra_claim_namespace"] != l["exported_namespace"] || l["dra_driver_name"] != "gpu.nvidia.com" || l["dra_mig_profile"] != "1g.24gb" {
		t.Errorf("exporter labels = %v", l)
	}

	var buf bytes.Buffer
	Encode(&buf, s)
	for _, secret := range []string{"payments-ml", "fraud-model", "gke-prod", "MIG-9f3c"} {
		if strings.Contains(buf.String(), secret) {
			t.Errorf("redacted snapshot still contains %q", secret)
		}
	}
	pods, devs, node := s.Range["dra_claim_pods"][0].Labels, s.Range["dra_claim_devices"][0].Labels, s.Range["node_dra_devices"][0].Labels
	if pods["resourceclaim"] != devs["resourceclaim"] || !strings.HasPrefix(pods["resourceclaim"], "claim-") {
		t.Errorf("claim pseudonyms: %q and %q", pods["resourceclaim"], devs["resourceclaim"])
	}
	// The pool still names the pod's node, and the device still says what it is.
	if devs["pool"] != pods["node"] || node["pool"] != node["node"] || devs["device"] != "gpu-2-mig-1g24gb-19-0" {
		t.Errorf("devices = %v, pods = %v, node = %v", devs, pods, node)
	}
}

func TestRedactKeysDiffer(t *testing.T) {
	a, b := sample(), sample()
	a.Range["x"] = []prom.Series{{Labels: prom.Labels{"pod": "p"}}}
	b.Range["x"] = []prom.Series{{Labels: prom.Labels{"pod": "p"}}}
	Redact(a)
	Redact(b)
	if a.Range["x"][0].Labels["pod"] == b.Range["x"][0].Labels["pod"] {
		t.Error("two redactions gave the same pseudonym: the key is not random")
	}
}
