# k8s-gpu-cost-scanner

Find the GPUs a Kubernetes inference cluster pays for and does not use, and what each model costs per hour and per
million tokens.

`gpucost` reads the metrics your cluster already exports from Prometheus: kube-state-metrics for which pods held
GPUs, NVIDIA's DCGM exporter for how busy each GPU was, the model servers' own metrics (vLLM, SGLang, TGI, TEI, llama.cpp
or Triton) for what each did, and OpenCost for prices if you run it. It never talks to the Kubernetes API and changes nothing. Every finding comes with its
evidence, the GPU-hours and money it wastes, and the fix.

```text
$ gpucost scan --prometheus http://localhost:9090 --prices prices.csv

GPU fleet
  4 nodes · 11 GPU pods · 505.7 GPU-hours offered · 461.8 requested (91.3%)
  GPU activity 36.7%, over the 100.0% of requested GPU-hours DCGM measured
  Cost $1,449.96 for requested GPUs · $1,625.62 for every allocatable GPU (100.0% of GPU-hours priced)
  Energy 129.3 kWh drawn by requested GPUs (power reported for 100.0% of their GPU-hours)
  Recoverable waste $727.41 · 226.3 GPU-hours · 10 findings (4 high, 3 medium, 1 low, 2 info)
         at this rate $22,125.34 a month (6,884 GPU-hours over 730 hours)

Findings
  HIGH   GPU005 More replicas than the peak load needed · ml/Deployment/llama-70b · 96.3 GPU-hours · $385.33
         - ran up to 3 replicas of meta-llama/Llama-3.3-70B-Instruct
         - the KV cache in use across all replicas peaked at 105.0% of one replica's cache
         - at most 2 replicas were needed to keep each under 80.0% KV use, at the busiest step
         - no request waited in a queue at any replica
         → Cap the workload at 2 replicas, or let an autoscaler follow the load: scale on KV cache
           use or requests in the system, which track an LLM server's capacity, not on CPU. Keep a
           replica of headroom if the peak in this window was not the busiest you expect.
  HIGH   GPU004 GPUs no pod requested · node/gpu-h100-b · 43.9 GPU-hours · $175.67
  HIGH   GPU002 Model served no traffic · ml/Deployment/legacy-mistral · 24.1 GPU-hours · $16.86
  HIGH   GPU001 GPUs held but never used · research/Pod/notebook-ana · 24.1 GPU-hours · $96.33
  MEDIUM GPU003 Engine asleep while holding GPUs · rl/Deployment/policy-server · 16.8 GPU-hours · $11.78
  MEDIUM GPU008 Model idle for hours at a stretch · support/Deployment/helpdesk-phi4 · 13.0 GPU-hours · $9.10
  MEDIUM GPU010 Pod used only some of its GPUs · batch/Job/distill-bert · 8.1 GPU-hours · $32.33
  LOW    GPU006 Serving pod busy for a small share of its time · ml/Deployment/qwen-7b · 21.0 idle GPU-hours

Models
  MODEL                               WORKLOAD                          REPLICAS     GPU-HOURS  COST       KWH   ACTIVITY  BUSY    OUTPUT TOKENS  PER 1M TOKENS
  meta-llama/Llama-3.3-70B-Instruct   ml/Deployment/llama-70b           3.0 (max 3)  289.0      $1,156.00  99.7  47.4%     100.0%  36.3M          $31.87
  (unnamed)                           search/Deployment/embedder        1.0 (max 1)  24.1       $16.86     3.2   12.0%     100.0%  15.6M input    $1.08 input
  microsoft/phi-4                     support/Deployment/helpdesk-phi4  1.0 (max 1)  24.1       $16.86     4.8   22.8%     41.5%   2.2M           $7.80
  mistralai/Mistral-7B-Instruct-v0.3  ml/Deployment/legacy-mistral      1.0 (max 1)  24.1       $16.86     1.4   0.0%      0.0%    0              no output
  rl/policy-8b                        rl/Deployment/policy-server       1.0 (max 1)  24.1       $16.86     3.6   15.1%     30.1%   1.9M           $8.67
  Qwen/Qwen2.5-7B-Instruct            ml/Deployment/qwen-7b             1.0 (max 1)  24.1       $16.86     2.5   7.7%      12.8%   236.4K         $71.30
```

That report is the [synthetic demo fleet](internal/synth/scenario.go), trimmed: four GPU nodes and ten workloads,
nine of them built to have one problem each, at illustrative prices of $4.00 per H100-hour and $0.70 per L4-hour. CI backfills
it into a real Prometheus and scans it on every push; the full output in every format is in
[testdata/golden](testdata/golden).

## What it finds

| Rule | Finding | Counted as waste |
|---|---|---|
| GPU011 | **Pod kept restarting while holding GPUs**: five restarts or more; a pod in CrashLoopBackOff keeps its GPUs | all its GPU-hours, when it did no work between restarts |
| GPU013 | **Pod held GPUs while not ready**: Running and not Ready for an hour or more, a server still loading or one whose readiness check never passes | the hours not ready, when its GPUs were idle in them |
| GPU008 | **Model idle for hours at a stretch**: had traffic, then no request on any replica for 2 hours or more | the stretches, less 30 minutes each |
| GPU001 | **GPUs held but never used**: activity under 5% at the 95th percentile for the pod's whole time | all its GPU-hours |
| GPU010 | **Pod used only some of its GPUs**: asked for four, drove two, the rest under 5% | the idle GPUs, for the hours the pod ran |
| GPU002 | **Model served no traffic**: no request finished, no token generated | all its GPU-hours |
| GPU003 | **Engine asleep while holding GPUs**: vLLM sleep mode frees memory, not the GPU | the time asleep |
| GPU004 | **GPUs no pod requested**: allocatable on a node, requested by nothing | the unrequested GPU-hours |
| GPU005 | **More replicas than the peak load needed**: sized on KV cache use, never when requests queued | replicas beyond the peak need |
| GPU012 | **GPUs busy that no pod requested**: work the scheduler cannot see, on GPUs it believes free | no: in use, and left out of GPU004 |
| GPU014 | **Node pool could run on fewer nodes**: its pods, placed whole, fit on fewer of its nodes at every step | no: GPU004 counts the same GPU-hours node by node |
| GPU009 | **GPU pods unschedulable while GPUs sat free**: a node had room, the free GPUs were in pieces, or too few were free | no: GPU004 counts the free GPU-hours |
| GPU006 | **Serving pod busy for a small share of its time** | no: idle GPU-hours, reported apart |
| GPU007 | **Work much smaller than the GPU**: a MIG slice or smaller GPU may do | no: advice |

Each GPU-hour is counted as waste once: rules run from the most specific cause to the most general, and hours one
rule counts are not counted again. `gpucost explain RULE` and the [findings reference](docs/findings.md) say how
each is found and fixed.

It also reports cost per model and per million output tokens at the utilization actually seen; cost and waste per
workload, namespace, node and GPU model; the GPUs offered, requested and at work by hour of the day; what the waste
comes to in a month; the energy the GPUs drew in kilowatt-hours, and with a figure from you its emissions and its
price; and its **blind spots**: GPU time it had no activity data or price for, and anything it could not collect.
A blind spot can only hide waste; gpucost never counts a GPU-hour as waste on a guess.

A finding you have decided to live with goes in a file with a reason and a last day
([accepting a finding](docs/running.md#accepting-a-finding)), and is then out of the totals and the gates until
that day.

## Quick start

```bash
go install github.com/sunilmehta-si/k8s-gpu-cost-scanner/cmd/gpucost@latest

gpucost doctor --prometheus http://localhost:9090        # what the cluster exports, and what to fix
gpucost scan   --prometheus http://localhost:9090 --price h100-80gb=4.10 --price l4=0.71
gpucost scan   --prometheus http://localhost:9090 --prices prices.csv -o markdown --out report.md
gpucost scan   --prometheus http://localhost:9090 --prices prices.csv -o html --out report.html
gpucost diff   last-week.json this-week.json             # two JSON reports: what is new, fixed, changed
gpucost trend  reports/*.json                            # many JSON reports: how waste moved, what has stood longest
gpucost render this-week.json -o markdown                # a saved JSON report in any other format
```

Release archives for Linux, macOS and Windows (amd64 and arm64) and a container image are built by the release
workflow, with provenance you can check with `gh attestation verify`. [Running gpucost](docs/running.md) covers
Thanos, Mimir, Grafana Cloud and managed Prometheus, an in-cluster CronJob, a scheduled CI job with a budget gate,
comparing one week's report with the next, the HTML report, putting the figures back into Prometheus as metrics
with [alerting rules](examples/alerts.yml), and recording a window to analyse offline or share redacted.

## What it needs

| Source | For | Without it |
|---|---|---|
| kube-state-metrics | which pods held GPUs, on which node, for which workload | nothing to analyse |
| DCGM exporter, with pod mapping | how busy each GPU was | no idle GPU can be found |
| vLLM, SGLang, TGI, TEI, llama.cpp or Triton metrics, scraped by a PodMonitor | traffic, KV cache, tokens | no model costs or serving rules |
| OpenCost (optional) | GPU prices per node | give prices with `--prices` or `--price` |

The DCGM exporter renamed its fields and changed their units in 4.9.0; gpucost reads both naming schemes and converts
the old units, so reports read the same across the upgrade. It also handles the exporter's pod labels arriving as
`exported_pod`, MIG slices, vLLM's data-parallel engines and SGLang's tensor-parallel ranks. The
[metrics reference](docs/metrics.md) lists every query.

On a cluster that hands out GPUs through Dynamic Resource Allocation, pods hold GPUs through ResourceClaims and
request no `nvidia.com/gpu`. gpucost counts those GPUs from the ResourceClaims and ResourceSlices that
kube-state-metrics 2.21 exports once `resourceclaims` and `resourceslices` are added to its `--resources`, and
`gpucost doctor` says when they are missing. This part is tested on synthetic metrics only: see the
[methodology](docs/methodology.md#dynamic-resource-allocation).

Where kube-state-metrics exports the node labels that name a node's pool (Karpenter, GKE, EKS and AKS each set
one), the report adds the fleet by node pool, spot or on-demand, and says which pools would have run on fewer
nodes. `gpucost doctor` lists the labels to export: see [node pools](docs/running.md#node-pools).

## Prices

gpucost ships no price list: list prices differ by cloud, region, commitment and contract, and a made-up number would
make every dollar wrong. Prices come from you, by GPU model in any spelling, family, instance type or a default, or
from OpenCost; an unpriced node is reported in GPU-hours. See [pricing](docs/pricing.md).

## How it works

```mermaid
flowchart LR
  P[(Prometheus)] -->|discover metrics, run PromQL| C[collect]
  C --> S[snapshot]
  S -->|optional: record, redact, share| S
  S --> F[fleet: pods, GPUs, engines, nodes]
  F --> A[analyse: 14 rules, waste counted once]
  PR[prices: file, flags, OpenCost] --> A
  A --> R[report: table, Markdown, HTML, JSON, CSV, Prometheus metrics]
```

A scan first collects a snapshot of one window's raw metrics, then analyses it. Keeping the two apart means a window
can be recorded once and analysed again with other prices or thresholds, offline, and that every test of the
analysis runs on a fixed input. The [methodology](docs/methodology.md) explains each number and the limits.

## Trust

- **Read-only.** Only the Prometheus query and label APIs are called. The in-cluster CronJob mounts no service
  account token and has no RBAC. The one thing gpucost can send is its own metrics, to a Pushgateway you name
  with `--pushgateway`.
- **No dependencies.** The binary is the Go standard library and this repository; there is nothing else to audit.
- **Tested against a real Prometheus.** A synthetic fleet is backfilled into Prometheus 3.15.1 and scanned in CI, and
  each finding is checked against the answer the fleet was built to have. Unit tests cover every rule, golden files
  every output format, fuzz tests the parsers, and a benchmark a 1,600-GPU day (0.16 s on an Apple M5 Pro: `go test -bench ScanLargeFleet ./internal/analyze`).
- **Pinned.** Every GitHub Action is pinned by commit and every pin waits 14 days after its release, except
  security fixes; the release attests the provenance of its binaries and image.

## Project

- [CHANGELOG](CHANGELOG.md), [contributing](CONTRIBUTING.md), [security policy](SECURITY.md).
- Related: [k8s-gpu-scheduler-benchmark](https://github.com/sunilmehta-si/k8s-gpu-scheduler-benchmark) measures
  which scheduler wastes fewest GPUs; [k8s-inference-autoscaling-benchmark](https://github.com/sunilmehta-si/k8s-inference-autoscaling-benchmark)
  which autoscaling signal holds a latency objective for the fewest replicas.

## License

Apache 2.0. See [LICENSE](LICENSE).
