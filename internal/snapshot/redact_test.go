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

// A query that failed leaves a note with the client's error, and a failed request's error names the server it was
// sent to. The source is redacted; the notes must not say it again.
func TestRedactNotesDoNotNameTheServer(t *testing.T) {
	s := sample()
	s.Source = "https://redacted@prometheus.corp.example:9090/prom"
	s.Note(`pod_gpu_requests: query failed: prometheus: Post "https://redacted@prometheus.corp.example:9090/prom/api/v1/query_range": context deadline exceeded`)
	s.Note(`metric discovery: the server did not list its metric names for the window (prometheus: Get "https://redacted@prometheus.corp.example:9090/prom/api/v1/label/__name__/values?start=1": EOF), so it was asked which it has at the window's end`)
	s.Note(`vllm_running: query failed: prometheus: Post "https://redacted@prometheus.corp.example:9090/prom/api/v1/query": dial tcp: lookup prometheus.corp.example: no such host`)
	RedactWithKey(s, []byte("k"))

	var buf bytes.Buffer
	Encode(&buf, s)
	if out := buf.String(); strings.Contains(out, "corp.example") {
		t.Errorf("redacted snapshot still names the server:\n%s", strings.Join(s.Notes, "\n"))
	}
	// What went wrong is still there to read.
	notes := strings.Join(s.Notes, "\n")
	for _, kept := range []string{"pod_gpu_requests: query failed", "context deadline exceeded", "no such host", "metric discovery:", "/api/v1/query_range"} {
		if !strings.Contains(notes, kept) {
			t.Errorf("redaction removed %q from the notes:\n%s", kept, notes)
		}
	}
}

// A query the server refused leaves a note with the server's words, and Prometheus names the series that broke
// it: a match that found two series on one side quotes the label sets of both. They are label sets like any in
// the snapshot, and get the same pseudonyms.
func TestRedactNotesDoNotNameTheSeriesOfAFailedQuery(t *testing.T) {
	s := sample()
	s.Range["pod_gpu_requests"] = []prom.Series{{Labels: prom.Labels{"namespace": "payments-ml", "pod": "fraud-model-0", "node": "gke-prod-a100-7", "resource": "nvidia_com_gpu"}}}
	s.Note(`dra_claim_pods: query failed: prometheus: execution: found duplicate series for the match group {namespace="payments-ml", pod="fraud-model-0"} ` +
		`on the right hand-side of the operation: [{namespace="payments-ml", node="gke-prod-a100-7", pod="fraud-model-0"}, ` +
		`{namespace="payments-ml", node="gke-prod-a100-9", pod="fraud-model-0"}];many-to-many matching not allowed: matching labels must be unique on one side`)
	s.Note(`tgi_finished: server warning: PromQL info: metric might not be a counter, name does not end in _total/_sum/_count/_bucket: "tgi_request_success" (1:10)`)
	s.Note(`vllm_running: server warning: no series for {app="fraud-model-0", resource="nvidia_com_gpu", quoted="a \"payments-ml\" b"}`)
	RedactWithKey(s, []byte("k"))

	notes := strings.Join(s.Notes, "\n")
	for _, secret := range []string{"payments-ml", "fraud-model", "gke-prod"} {
		if strings.Contains(notes, secret) {
			t.Errorf("the notes of a redacted snapshot still contain %q:\n%s", secret, notes)
		}
	}
	// The pod of the note is the pod of the series, and what went wrong is still there to read.
	l := s.Range["pod_gpu_requests"][0].Labels
	for _, kept := range []string{
		`found duplicate series for the match group {namespace="` + l["namespace"] + `", pod="` + l["pod"] + `"}`, `node="` + l["node"] + `"`,
		"many-to-many matching not allowed", `"tgi_request_success" (1:10)`, `app="` + l["pod"] + `"`, `resource="nvidia_com_gpu"`,
	} {
		if !strings.Contains(notes, kept) {
			t.Errorf("the notes lack %q:\n%s", kept, notes)
		}
	}
}

// The gauges are stored as the server returned them, with every label of the scrape target. A ServiceMonitor adds
// the Service's name, which is the model's or the workload's as a rule, and a managed or federated Prometheus adds
// the cluster's name and the cloud project's.
func TestRedactTargetLabelsThatNameThings(t *testing.T) {
	s := sample()
	target := prom.Labels{
		"__name__": "vllm:num_requests_running", "namespace": "payments-ml", "pod": "fraud-model-0", "container": "vllm",
		"job": "fraud-model-vllm", "service": "fraud-model-vllm", "endpoint": "http", "instance": "10.4.2.17:8000",
		"cluster": "acme-prod-us", "project_id": "acme-payments-prod", "location": "us-central1", "engine": "0",
	}
	s.Range["vllm_running"] = []prom.Series{{Labels: target}}
	RedactWithKey(s, []byte("k"))

	var buf bytes.Buffer
	Encode(&buf, s)
	for _, secret := range []string{"fraud-model", "payments", "acme", "10.4.2.17"} {
		if strings.Contains(buf.String(), secret) {
			t.Errorf("redacted snapshot still contains %q: %v", secret, s.Range["vllm_running"][0].Labels)
		}
	}
	l := s.Range["vllm_running"][0].Labels
	if l["endpoint"] != "http" || l["location"] != "us-central1" || l["engine"] != "0" || l["__name__"] != "vllm:num_requests_running" {
		t.Errorf("redaction changed labels that name nothing: %v", l)
	}
}

// A name is replaced wherever it appears, and a scrape puts names under labels no list can hold: the Prometheus
// chart's pod job maps every pod label to a target label, so a StatefulSet's pod carries its own name as
// statefulset_kubernetes_io_pod_name and its workload's as app; Google Managed Prometheus adds
// top_level_controller_name, and an OpenTelemetry collector k8s_node_name and k8s_deployment_name. Each is the
// name another label already gave a pseudonym, and gets the same one.
func TestRedactANameUnderAnyOtherLabel(t *testing.T) {
	s := sample()
	s.Range["pod_gpu_requests"] = []prom.Series{{Labels: prom.Labels{"namespace": "payments-ml", "pod": "fraud-model-0", "node": "gke-prod-a100-7", "resource": "nvidia_com_gpu"}}}
	s.Instant["pod_owner"] = []prom.Sample{{Labels: prom.Labels{"namespace": "payments-ml", "pod": "fraud-model-0", "owner_kind": "StatefulSet", "owner_name": "fraud-model"}}}
	s.Range["vllm_running"] = []prom.Series{{Labels: prom.Labels{
		"__name__": "vllm:num_requests_running", "namespace": "payments-ml", "pod": "fraud-model-0", "model_name": "acme/fraud-7b", "engine": "0",
		"statefulset_kubernetes_io_pod_name": "fraud-model-0", "app": "fraud-model", "top_level_controller_name": "fraud-model",
		"top_level_controller_type": "StatefulSet", "k8s_node_name": "gke-prod-a100-7", "k8s_deployment_name": "fraud-model", "served_by": "payments-ml",
	}}}
	// A label the analysis reads for what it describes keeps its value, even one spelled like a name: a pod of the
	// StatefulSet "gpu" is gpu-0, and so is the first device of NVIDIA's DRA driver.
	s.Range["dra_claim_devices"] = []prom.Series{{Labels: prom.Labels{"namespace": "payments-ml", "resourceclaim": "c", "pool": "gke-prod-a100-7", "device": "gpu-0"}}}
	s.Range["pod_ready"] = []prom.Series{{Labels: prom.Labels{"namespace": "payments-ml", "pod": "gpu-0"}}}
	s.Range["gpu_activity"] = []prom.Series{{Labels: prom.Labels{"exported_namespace": "payments-ml", "exported_pod": "0", "gpu": "0", "GPU_I_ID": "0", "modelName": "NVIDIA A100-SXM4-80GB"}}}
	RedactWithKey(s, []byte("k"))

	var buf bytes.Buffer
	Encode(&buf, s)
	for _, secret := range []string{"fraud-model", "payments", "gke-prod", "acme"} {
		if strings.Contains(buf.String(), secret) {
			t.Errorf("redacted snapshot still contains %q: %v", secret, s.Range["vllm_running"][0].Labels)
		}
	}
	l := s.Range["vllm_running"][0].Labels
	if l["statefulset_kubernetes_io_pod_name"] != l["pod"] || l["served_by"] != l["namespace"] || l["k8s_node_name"] != s.Range["pod_gpu_requests"][0].Labels["node"] ||
		l["app"] != s.Instant["pod_owner"][0].Labels["owner_name"] || l["top_level_controller_name"] != l["app"] || l["k8s_deployment_name"] != l["app"] {
		t.Errorf("one name got two pseudonyms: %v", l)
	}
	if l["top_level_controller_type"] != "StatefulSet" || l["engine"] != "0" || l["__name__"] != "vllm:num_requests_running" {
		t.Errorf("redaction changed labels that name nothing: %v", l)
	}
	if d := s.Range["dra_claim_devices"][0].Labels["device"]; d != "gpu-0" {
		t.Errorf("the device name gpu-0 became %q: the analysis reads it", d)
	}
	if g := s.Range["gpu_activity"][0].Labels; g["gpu"] != "0" || g["GPU_I_ID"] != "0" || g["modelName"] != "NVIDIA A100-SXM4-80GB" {
		t.Errorf("the GPU's index, MIG instance or model changed: %v", g)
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

// A node pool's name is its owner's: redacted, the same pseudonym on each of its nodes, and the capacity kept.
func TestRedactNodePools(t *testing.T) {
	s := sample()
	s.Instant["node_labels"] = []prom.Sample{
		{Labels: prom.Labels{"node": "gke-prod-a100-1", "label_cloud_google_com_gke_nodepool": "fraud-a100-pool", "label_cloud_google_com_gke_spot": "true"}},
		{Labels: prom.Labels{"node": "gke-prod-a100-2", "label_cloud_google_com_gke_nodepool": "fraud-a100-pool"}},
		{Labels: prom.Labels{"node": "ip-10-0-0-1", "label_karpenter_sh_nodepool": "fraud-spot", "label_karpenter_sh_capacity_type": "spot"}},
		{Labels: prom.Labels{"node": "ip-10-0-0-2", "label_eks_amazonaws_com_nodegroup": "fraud-ng", "label_eks_amazonaws_com_capacity_type": "ON_DEMAND"}},
		{Labels: prom.Labels{"node": "aks-1", "label_kubernetes_azure_com_agentpool": "fraudpool", "label_agentpool": "fraudpool", "label_kubernetes_azure_com_priority": "regular"}},
	}
	RedactWithKey(s, []byte("k"))
	var buf bytes.Buffer
	Encode(&buf, s)
	if strings.Contains(buf.String(), "fraud") {
		t.Errorf("redacted snapshot still names a pool:\n%s", buf.String())
	}
	l := s.Instant["node_labels"]
	if a, b := l[0].Labels["label_cloud_google_com_gke_nodepool"], l[1].Labels["label_cloud_google_com_gke_nodepool"]; a != b || !strings.HasPrefix(a, "pool-") {
		t.Errorf("one pool, two pseudonyms: %q and %q", a, b)
	}
	if l[0].Labels["label_cloud_google_com_gke_spot"] != "true" || l[2].Labels["label_karpenter_sh_capacity_type"] != "spot" ||
		l[3].Labels["label_eks_amazonaws_com_capacity_type"] != "ON_DEMAND" || l[4].Labels["label_kubernetes_azure_com_priority"] != "regular" {
		t.Errorf("redaction changed how the nodes are bought: %v", l)
	}
	if l[4].Labels["label_agentpool"] != l[4].Labels["label_kubernetes_azure_com_agentpool"] {
		t.Errorf("AKS's two labels for one pool differ: %v", l[4].Labels)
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

// The labels Kubernetes recommends for a workload, and those a collector adds for one, hold the name of a Helm
// release, an app or a cluster. It need not be the name of any pod or controller, and one that no other label
// repeats stayed in clear.
func TestRedactLabelsThatNameAWorkload(t *testing.T) {
	s := sample()
	s.Range["pod_gpu_requests"] = []prom.Series{{Labels: prom.Labels{"namespace": "payments-ml", "pod": "scorer-0", "node": "n1", "resource": "nvidia_com_gpu"}}}
	s.Instant["pod_owner"] = []prom.Sample{{Labels: prom.Labels{"namespace": "payments-ml", "pod": "scorer-0", "owner_kind": "StatefulSet", "owner_name": "scorer"}}}
	s.Range["vllm_running"] = []prom.Series{{Labels: prom.Labels{
		"__name__": "vllm:num_requests_running", "namespace": "payments-ml", "pod": "scorer-0", "engine": "0", "endpoint": "http",
		"app": "scorer", "app_kubernetes_io_instance": "fraud-eu", "app_kubernetes_io_name": "fraud", "app_kubernetes_io_part_of": "fraud-suite",
		"helm_sh_chart": "fraud-1.4.2", "release": "fraud-eu", "k8s_app": "fraud", "k8s_deployment_name": "fraud-eu-vllm", "k8s_cluster_name": "acme-prod",
		"serving_kserve_io_inferenceservice": "fraud-isvc", "tenant": "acme",
		"app_kubernetes_io_component": "server", "app_kubernetes_io_managed_by": "Helm",
	}}}
	s.Note(`vllm_waiting: server warning: no series for {app_kubernetes_io_instance="fraud-eu", app_kubernetes_io_name="fraud", app_kubernetes_io_component="server"}`)
	RedactWithKey(s, []byte("k"))

	var buf bytes.Buffer
	Encode(&buf, s)
	for _, secret := range []string{"fraud", "acme", "scorer", "payments"} {
		if strings.Contains(buf.String(), secret) {
			t.Errorf("the redacted snapshot still contains %q:\n%s", secret, buf.String())
		}
	}
	l := s.Range["vllm_running"][0].Labels
	if l["app_kubernetes_io_instance"] != l["release"] || l["app_kubernetes_io_name"] == l["app_kubernetes_io_instance"] || l["app"] != s.Instant["pod_owner"][0].Labels["owner_name"] {
		t.Errorf("one name got two pseudonyms, or two got one: %v", l)
	}
	if !strings.Contains(strings.Join(s.Notes, "\n"), `{app_kubernetes_io_instance="`+l["app_kubernetes_io_instance"]+`"`) {
		t.Errorf("the note names another: %v", s.Notes)
	}
	if l["app_kubernetes_io_component"] != "server" || l["app_kubernetes_io_managed_by"] != "Helm" || l["endpoint"] != "http" || l["engine"] != "0" {
		t.Errorf("redaction changed labels that name nothing: %v", l)
	}
}

// Thanos answers a query one of its stores failed with a warning that gives the store's address, and a request that
// could not be sent has the address it was sent to.
func TestRedactNotesDoNotGiveAddresses(t *testing.T) {
	s := sample()
	s.Source = "https://thanos.corp.example"
	s.Note(`gpu_activity: server warning: receive series from Addr: 10.4.2.17:10901 LabelSets: {cluster="acme-prod"} MinTime: 1793491200000 MaxTime: 1793577600000: ` +
		`rpc error: code = Unavailable desc = connection error: desc = "transport: Error while dialing: dial tcp 10.4.2.17:10901: connect: connection refused"`)
	s.Note(`vllm_running: server warning: receive series from Addr: thanos-store-0.acme.svc:10901 LabelSets: {}: context deadline exceeded`)
	s.Note(`vllm_waiting: server warning: receive series from Addr: [fd00:10:4::2a]:10901 LabelSets: {}: EOF`)
	s.Note(`vllm_kv_usage: server warning: receive series from Addr: acme-store LabelSets: {}: EOF`)
	s.Note(`pod_owner: query failed: prometheus: Post "https://thanos.corp.example/api/v1/query": dial tcp: lookup thanos.corp.example on 10.96.0.10:53: no such host`)
	s.Note(`tgi_finished: server warning: PromQL info: metric might not be a counter, name does not end in _total/_sum/_count/_bucket: "tgi_request_success" (1:10)`)
	RedactWithKey(s, []byte("k"))

	notes := strings.Join(s.Notes, "\n")
	for _, secret := range []string{"10.4.2.17", "acme", "fd00", "10.96.0.10", "corp.example"} {
		if strings.Contains(notes, secret) {
			t.Errorf("the notes of a redacted snapshot still contain %q:\n%s", secret, notes)
		}
	}
	for _, kept := range []string{
		"receive series from Addr: redacted LabelSets: {cluster=", "MinTime: 1793491200000", "dial tcp redacted: connect: connection refused",
		"context deadline exceeded", "/api/v1/query", "no such host", `"tgi_request_success" (1:10)`,
	} {
		if !strings.Contains(notes, kept) {
			t.Errorf("the notes lack %q:\n%s", kept, notes)
		}
	}
}
