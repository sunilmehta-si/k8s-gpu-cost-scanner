package snapshot

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
)

// identifying maps label names whose values name something in your cluster to the prefix their pseudonym gets.
// Labels that describe rather than name, such as the resource, the owner's kind, the phase or the GPU model, are
// kept, so a redacted snapshot analyses exactly like the original.
var identifying = map[string]string{
	"namespace": "ns", "exported_namespace": "ns", "pod_namespace": "ns", "kubernetes_namespace": "ns", "k8s_namespace_name": "ns",
	"pod": "pod", "exported_pod": "pod", "pod_name": "pod", "kubernetes_pod_name": "pod", "k8s_pod_name": "pod",
	"node": "node", "Hostname": "node", "hostname": "node", "kubernetes_node": "node",
	"replicaset": "rs", "owner_name": "owner", "container": "ctr", "exported_container": "ctr",
	// model is Triton's label for a model's name; the DCGM exporter's modelName, the GPU product, is kept.
	"model_name": "model", "model": "model", "UUID": "gpu", "uuid": "gpu", "gpu_uuid": "gpu", "pci_bus_id": "pci",
	"instance": "inst", "job": "job", "provider_id": "pid", "uid": "uid",
	// A ServiceMonitor puts the Service's name on every series of its targets, and it is the workload's or the
	// model's as a rule. A managed or federated Prometheus adds the cluster's name and the cloud project's.
	"service": "svc", "cluster": "cluster", "project_id": "project",
	// Node pools are named by their owners.
	"label_karpenter_sh_nodepool": "pool", "label_cloud_google_com_gke_nodepool": "pool", "label_eks_amazonaws_com_nodegroup": "pool",
	"label_kubernetes_azure_com_agentpool": "pool", "label_agentpool": "pool",
	// A ResourceClaim made from a template is named after its pod, and NVIDIA's DRA driver names a pool after its
	// node: the pool gets the node's pseudonym, so the two still meet. Device names (gpu-0) name nothing.
	"resourceclaim": "claim", "pool": "node",
	// The DCGM exporter's labels for a GPU held through a claim, when it runs with --kubernetes-enable-dra.
	"dra_claim_name": "claim", "dra_claim_namespace": "ns", "dra_pool_name": "node", "dra_mig_device_uuid": "gpu",
}

// ofWorkload are the labels that name what a pod belongs to: Kubernetes' recommended labels and Helm's, which a pod
// monitor copies to the series, and those a collector adds. The name may be one the labels above carry, and then it
// has that name's pseudonym; when it is not, a Helm release's for one, it gets its own. The analysis reads none of
// them.
var ofWorkload = map[string]bool{
	"app": true, "k8s_app": true, "release": true, "helm_sh_chart": true, "chart": true,
	"app_kubernetes_io_name": true, "app_kubernetes_io_instance": true, "app_kubernetes_io_part_of": true,
	"deployment": true, "statefulset": true, "daemonset": true, "workload": true, "controller": true, "top_level_controller_name": true,
	"k8s_deployment_name": true, "k8s_statefulset_name": true, "k8s_daemonset_name": true, "k8s_replicaset_name": true,
	"k8s_job_name": true, "k8s_container_name": true, "k8s_node_name": true, "service_name": true, "service_namespace": true,
	"serving_kserve_io_inferenceservice": true, "inferenceservice": true, "leaderworkerset_sigs_k8s_io_name": true, "ray_io_cluster": true,
	"cluster_name": true, "k8s_cluster_name": true, "project": true, "tenant": true, "tenant_id": true, "team": true,
}

// describing are the labels the analysis reads for what they describe. They keep their value even when it is
// spelled like a name: the first device of NVIDIA's DRA driver is gpu-0, and so is the first pod of a StatefulSet
// called gpu. Node labels (label_*) describe too, apart from the pools' above.
var describing = map[string]bool{
	"__name__": true, "resource": true, "owner_kind": true, "reason": true, "modelName": true, "gpu": true, "device": true,
	"GPU_I_ID": true, "engine": true, "instance_type": true,
}

// Redact replaces every name in the snapshot with a pseudonym, the same one wherever the name appears, so the
// redacted snapshot can be shared and still analyses to the same findings. The pseudonyms are keyed by a random
// secret that is not kept: they cannot be reversed or matched against another snapshot.
func Redact(s *Snapshot) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		panic("snapshot: no randomness for redaction: " + err.Error())
	}
	RedactWithKey(s, key)
}

// RedactWithKey is Redact with a chosen key, for tests and for redacting several snapshots consistently.
func RedactWithKey(s *Snapshot, key []byte) {
	pseudo := func(prefix, v string) string {
		if v == "" {
			return v
		}
		m := hmac.New(sha256.New, key)
		m.Write([]byte(v))
		return prefix + "-" + hex.EncodeToString(m.Sum(nil))[:10]
	}
	var all []prom.Labels
	for _, series := range s.Range {
		for _, x := range series {
			all = append(all, x.Labels)
		}
	}
	for _, samples := range s.Instant {
		for _, x := range samples {
			all = append(all, x.Labels)
		}
	}
	// The names, and the pseudonym of each: a name is replaced wherever it appears, and a scrape puts names under
	// labels no list can hold. A pod label mapped to a target label, a collector's own label for the workload or
	// the node: each repeats a name one of the labels above carries. A name of two kinds has the pseudonym that
	// sorts first, so that the choice is the same every run.
	names := map[string]string{}
	for _, l := range all {
		for k, v := range l {
			if prefix, ok := identifying[k]; ok && v != "" {
				if p := pseudo(prefix, v); names[v] == "" || p < names[v] {
					names[v] = p
				}
			}
		}
	}
	redacted := func(k, v string) string {
		if prefix, ok := identifying[k]; ok {
			return pseudo(prefix, v)
		}
		p, named := names[v]
		switch {
		case describing[k] || strings.HasPrefix(k, "label_"):
			return v
		case named:
			return p
		case ofWorkload[k]:
			return pseudo("app", v)
		}
		return v
	}
	for _, l := range all {
		for k, v := range l {
			l[k] = redacted(k, v)
		}
	}
	// A note of a query that failed, of a warning or of the discovery carries the server's own words, and
	// Prometheus quotes the series that broke a query: their label sets get the pseudonyms the snapshot's have,
	// and a name the snapshot holds is replaced wherever those words say it.
	known := make([]string, 0, len(names))
	for n := range names {
		known = append(known, n)
	}
	sort.Slice(known, func(i, j int) bool {
		if len(known[i]) != len(known[j]) {
			return len(known[i]) > len(known[j])
		}
		return known[i] < known[j]
	})
	for i, n := range s.Notes {
		at := -1
		for _, mark := range []string{": query failed: ", ": server warning: ", "metric discovery: "} {
			if j := strings.Index(n, mark); j >= 0 && (at < 0 || j+len(mark) < at) {
				at = j + len(mark)
			}
		}
		if at < 0 {
			continue
		}
		words := labelPair.ReplaceAllStringFunc(n[at:], func(m string) string {
			sub := labelPair.FindStringSubmatch(m)
			k, v := sub[1], sub[2]
			if u, err := strconv.Unquote(`"` + v + `"`); err == nil {
				v = u
			}
			if to := redacted(k, v); to != v {
				return k + `="` + to + `"`
			}
			return m
		})
		for _, name := range known {
			words = replaceName(words, name, names[name])
		}
		s.Notes[i] = n[:at] + words
	}
	// A failed query's note carries the client's error, and the error of a failed request names the server.
	for _, name := range serverNames(s.Source) {
		for i, n := range s.Notes {
			s.Notes[i] = strings.ReplaceAll(n, name, "redacted")
		}
	}
	// The servers behind it are named by their addresses: Thanos' warning gives the store that failed, and a request
	// that could not be sent the address it was for and the DNS server's.
	for i, n := range s.Notes {
		n = address.ReplaceAllString(n, "redacted")
		s.Notes[i] = addressee.ReplaceAllString(n, "${1}redacted")
	}
	s.Source = "redacted"
	s.Note("names redacted: namespaces, pods, nodes, models and GPU IDs are pseudonyms")
}

// labelPair is a label and its quoted value, as PromQL and Prometheus' errors write them.
var labelPair = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*)="((?:[^"\\]|\\.)*)"`)

// address is an IP address with or without a port, or a host's full name with one. addressee is a host named by what
// comes before it, in Thanos' warnings and in Go's DNS errors.
var (
	address = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b(?::\d{1,5}\b)?` +
		`|\[[0-9A-Fa-f]*:[0-9A-Fa-f]*:[0-9A-Fa-f:.]*\](?::\d{1,5}\b)?` +
		`|\b[A-Za-z0-9](?:[A-Za-z0-9-]*\.)+[A-Za-z0-9-]+:\d{2,5}\b`)
	addressee = regexp.MustCompile(`(\bAddr: |\blookup )[^\s:]+`)
)

// replaceName replaces a name where it stands as a word of its own: "ml" in namespace "ml", and not in "html".
func replaceName(text, name, with string) string {
	partOfAName := func(c byte) bool {
		return c == '-' || c == '_' || c == '.' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
	}
	var b strings.Builder
	for {
		i := strings.Index(text, name)
		if i < 0 {
			break
		}
		end := i + len(name)
		if (i > 0 && partOfAName(text[i-1])) || (end < len(text) && partOfAName(text[end])) {
			b.WriteString(text[:i+1])
			text = text[i+1:]
			continue
		}
		b.WriteString(text[:i])
		b.WriteString(with)
		text = text[end:]
	}
	b.WriteString(text)
	return b.String()
}

// serverNames returns the ways a snapshot's source may be written in an error: the URL, its host with the port,
// and the host alone, the longest first. A source that is no URL, such as "synthetic", has none.
func serverNames(source string) []string {
	u, err := url.Parse(source)
	if err != nil || u.Host == "" {
		return nil
	}
	out := []string{source, u.Host}
	if h := u.Hostname(); h != u.Host && h != "" {
		out = append(out, h)
	}
	return out
}
