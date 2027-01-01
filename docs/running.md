# Running gpucost

gpucost needs read access to one Prometheus-compatible server that has kube-state-metrics and the DCGM exporter
(and a model server's metrics or OpenCost if you run them). It needs no Kubernetes credentials and changes nothing. Run
`gpucost doctor` first: it says what the server has and what to fix.

## From a laptop

```bash
go install github.com/sunilmehta-si/k8s-gpu-cost-scanner/cmd/gpucost@latest
kubectl -n monitoring port-forward svc/prometheus-operated 9090   # in another terminal
gpucost doctor --prometheus http://localhost:9090
gpucost scan --prometheus http://localhost:9090 --prices prices.csv
```

Or download a release archive and check it came from this repository's release workflow:

```bash
gh attestation verify gpucost-v0.5.0-linux-amd64.tar.gz --repo sunilmehta-si/k8s-gpu-cost-scanner
```

## Against a hosted or multi-tenant Prometheus

| Server | How |
|---|---|
| Thanos, Cortex, Mimir | `--prometheus` the query frontend; `--header 'X-Scope-OrgID: tenant'` for a tenant |
| Grafana Cloud | the Prometheus endpoint, with a token in `GPUCOST_PROMETHEUS_TOKEN` or `--token-file` |
| Google Managed Service for Prometheus | the frontend proxy Google documents for PromQL clients, reached in the cluster or through port-forward |
| VictoriaMetrics | its Prometheus-compatible `/api/v1` endpoint |
| Amazon Managed Service for Prometheus | needs SigV4 signing, which gpucost does not do: put `aws-sigv4-proxy` in front of it |

A private CA is trusted with `--ca-file`; certificate checks are never turned off. A token file is read before every
request, so a rotated service account token keeps working.

## Inside the cluster, daily

[deploy/gpucost.yaml](../deploy/gpucost.yaml) runs the report as a CronJob. It mounts no service account token and
has no RBAC, since it never calls the Kubernetes API; its root filesystem is read-only, it drops every capability,
and its network policy reaches only Prometheus and DNS. Set the Prometheus URL, the network policy's namespace and
port, and your prices first, then:

```bash
kubectl apply -f deploy/gpucost.yaml
kubectl -n gpucost create job --from=cronjob/gpucost gpucost-now
kubectl -n gpucost logs -f job/gpucost-now
```

## In CI, with a budget

`--fail-over-cost`, `--fail-over-gpu-hours` and `--fail-on SEVERITY` exit 3 after printing the report when waste
passes the limit, apart from errors (1) and usage mistakes (2). A limit of 0 allows no waste at all; for no gate,
leave the flag out. A budget in money needs prices: with waste and no price for any of it, `--fail-over-cost` is an
error, exit 1. `--step-summary` appends the Markdown report to a file such as `$GITHUB_STEP_SUMMARY`.
[examples/github-actions.yml](../examples/github-actions.yml) is a weekly job that does both, keeps each week's
report as an artifact, as JSON and as an HTML page, and compares it with the week before
([Week over week](#week-over-week)).

## Week over week

`gpucost diff` compares two JSON reports of the same fleet, the earlier first: the waste that is new, the waste that
was fixed, each finding whose GPU-hours moved, and each model's cost per million tokens before and after. Keep
each scan's JSON and compare it with the one before:

```bash
gpucost scan --prometheus http://localhost:9090 --prices prices.csv -o json --out this-week.json
gpucost diff last-week.json this-week.json
```

This is the demo fleet and the same fleet a week on, after its owners culled the idle notebook, removed the model
nobody called and took the 70B model from three replicas to two:

```text
$ gpucost diff last-week.json this-week.json
gpucost diff · 1d window ending 2026-11-01 00:00 UTC → 1d window ending 2026-11-08 00:00 UTC

  Recoverable waste  $727.41 → $727.41 ($0.00) · 226.3 → 226.3 GPU-hours (0.0)
  Requested GPUs     461.8 → 317.3 GPU-hours (-144.5) · cost $1,449.96 → $951.43 (-$498.52)
  GPU activity       36.7% → 38.9% (+2.3 points)
  Energy             129.3 → 93.2 kWh (-36.1)

New (1)
  HIGH   GPU004 GPUs no pod requested · node/gpu-l4-a · 24.1 GPU-hours · $16.86

Resolved (4)
  HIGH   GPU005 More replicas than the peak load needed · ml/Deployment/llama-70b · 96.3 GPU-hours · $385.33
  HIGH   GPU002 Model served no traffic · ml/Deployment/legacy-mistral · 24.1 GPU-hours · $16.86
  HIGH   GPU001 GPUs held but never used · research/Pod/notebook-ana · 24.1 GPU-hours · $96.33
  INFO   GPU009 GPU pods unschedulable while GPUs sat free · eval/Job/sweep

Changed (1)
  HIGH   GPU004 GPUs no pod requested · node/gpu-h100-b · 43.9 → 164.3 GPU-hours (+120.4) · +$481.67

5 findings unchanged.
```

Three findings of waste are resolved and the sweep no longer waits for GPUs; 144.5 fewer GPU-hours are requested;
and the fleet wastes exactly what it did. Nobody removed a node, so the GPUs that were freed now show as GPUs no
pod requested. A finding is the same
finding when its rule and target are; `--min-change` sets how many GPU-hours one must move by to be listed as
changed (0.1 by default).

`-o markdown` writes the comparison for a pull request or a job summary and `-o json` for scripts (schema
`gpucost.diff/v1`). In CI, `--fail-on-new SEVERITY` exits 3 when a new finding is that severe or worse, and
`--fail-over-increase GPU-HOURS` when recoverable waste grew by more than that: a gate on what got worse, which
does not fail every week for the waste already known. The comparison says when the two reports are hard to
compare: windows of different length, another gpucost version or other thresholds, or prices in only one.

### Many weeks

`gpucost trend` takes two or more JSON reports, in any order, and lines them up by their windows: the waste a
day in each, the waste by rule in the first against the latest, and how long each finding of the latest report
has stood. A finding stands for the unbroken run of reports, back from the latest, that have it.

```bash
gpucost trend reports/*.json
```

The same two reports as above:

```text
$ gpucost trend last-week.json this-week.json
gpucost trend · 2 reports · 2026-11-01 to 2026-11-08 · http://prometheus

  Waste a day   ██  226.3 → 226.3 GPU-hours (0.0) · $727.41 → $727.41 ($0.00)
  Wasted        44.8% → 44.8% of the GPU-hours offered

Reports
  WINDOW ENDING     LENGTH  REQUESTED  ACTIVITY  COST       WASTE GPU-HOURS  WASTE    WASTED  FINDINGS
  2026-11-01 00:00  1d      461.8      36.7%     $1,449.96  226.3            $727.41  44.8%   7
  2026-11-08 00:00  1d      317.3      38.9%     $951.43    226.3            $727.41  44.8%   5

Waste by rule, GPU-hours a day
  RULE    WHAT                                     FIRST  LATEST  CHANGE
  GPU004  GPUs no pod requested                    43.9   188.4   +144.5
  GPU003  Engine asleep while holding GPUs         16.8   16.8    0.0
  GPU008  Model idle for hours at a stretch        13.0   13.0    0.0
  GPU010  Pod used only some of its GPUs           8.1    8.1     0.0
  GPU005  More replicas than the peak load needed  96.3   0.0     -96.3
  GPU001  GPUs held but never used                 24.1   0.0     -24.1
  GPU002  Model served no traffic                  24.1   0.0     -24.1

Standing findings (5 in the latest report, 4 of them in every report)
  HIGH   GPU004 GPUs no pod requested · node/gpu-h100-b
         2 reports, since 2026-11-01 · 164.3 GPU-hours now · 208.2 in all ($833.00)
  MEDIUM GPU003 Engine asleep while holding GPUs · rl/Deployment/policy-server
         2 reports, since 2026-11-01 · 16.8 GPU-hours now · 33.7 in all ($23.57)
  MEDIUM GPU008 Model idle for hours at a stretch · support/Deployment/helpdesk-phi4
         2 reports, since 2026-11-01 · 13.0 GPU-hours now · 26.0 in all ($18.20)
  MEDIUM GPU010 Pod used only some of its GPUs · batch/Job/distill-bert
         2 reports, since 2026-11-01 · 8.1 GPU-hours now · 16.2 in all ($64.67)
  HIGH   GPU004 GPUs no pod requested · node/gpu-l4-a
         1 report, since 2026-11-08 · 24.1 GPU-hours now ($16.86)

Resolved since the first report: 3 findings, 144.5 GPU-hours a day then.
```

Windows of different lengths compare by the day and as a share of the GPU-hours the nodes offered. `-o markdown`
writes the trend for a job summary, `-o csv` one row for each report for a spreadsheet, and `-o json` everything
(schema `gpucost.trend/v1`). In CI, `--fail-over-share 0.2` exits 3 when the latest report wastes more than a
fifth of the GPU-hours offered, and `--fail-on-rising 3` when the waste a day rose in each of the last three
reports. With waste and no GPU-hours offered, because no allocatable GPUs were scraped, `--fail-over-share` is an
error, exit 1.

## Offline, and shared

`gpucost record` saves a window's raw metrics; `gpucost scan --snapshot` analyses it later, anywhere, with
different prices or thresholds, without Prometheus:

```bash
gpucost record --prometheus http://localhost:9090 --window 168h --step 15m -o week.json.gz
gpucost scan --snapshot week.json.gz --prices prices.csv -o markdown --out week.md
```

`--redact` replaces namespaces, pods, nodes, models and GPU IDs with pseudonyms, the same one wherever a name
appears, so a snapshot can be shared, with a vendor or in a bug report, and still gives the same findings.

## On a cluster with Dynamic Resource Allocation

Pods that get their GPUs through ResourceClaims request no `nvidia.com/gpu`, so gpucost reads the claims. Two
things have to be turned on, and `gpucost doctor` checks both:

- kube-state-metrics 2.21.0 or later, with `resourceclaims` and `resourceslices` added to `--resources`. The flag
  replaces the default list, so name the resources you already use as well, and let its ClusterRole list and
  watch both in the `resource.k8s.io` API group.
- The DCGM exporter 4.3.1-4.4.0 or later, started with `--kubernetes-enable-dra` (or `KUBERNETES_ENABLE_DRA=true`),
  so that a GPU allocated through a claim carries its pod's name.

```console
$ gpucost doctor
  ✓ kube-state-metrics: ResourceClaims exported; 6 GPU pods hold GPUs through 5 claims
  ✓ kube-state-metrics: ResourceSlices exported; 2 nodes offer GPUs through them alone
```

The report then counts those pods and nodes like any other, names the claim on each finding, and says under its
totals how much of the fleet holds GPUs this way. Without the first, a pod that refers to a ResourceClaim is a
blind spot (B006) and its GPUs are in no figure. [How claims are counted](methodology.md#dynamic-resource-allocation).

## Node pools

GPUs are bought and resized by the node pool, so that is where a report has to end up. gpucost reads each node's
pool, and whether the pool is spot capacity, from the node labels GKE, EKS, AKS and Karpenter set. kube-state-metrics
exports node labels only when told to, so name the ones your nodes carry:

```text
--metric-labels-allowlist=nodes=[nvidia.com/gpu.product,karpenter.sh/nodepool,karpenter.sh/capacity-type]
```

| Where | Pool | Capacity |
|---|---|---|
| Karpenter | `karpenter.sh/nodepool` | `karpenter.sh/capacity-type` |
| GKE | `cloud.google.com/gke-nodepool` | `cloud.google.com/gke-spot`, `cloud.google.com/gke-preemptible` |
| EKS managed node groups | `eks.amazonaws.com/nodegroup` | `eks.amazonaws.com/capacityType` |
| AKS | `kubernetes.azure.com/agentpool` | `kubernetes.azure.com/scalesetpriority` |

`gpucost doctor` says how many nodes it found a pool for. With the labels in, the report gains a table of the
pools and a finding for each pool whose pods would have fitted on fewer of its nodes (GPU014). On the synthetic
fleet of pools the end-to-end test records, with the spot pool at its own price:

```text
$ gpucost scan --prometheus http://localhost:9090 --price l4=0.70 --price a100-80gb=3.00 --price pool:inference-spot=0.28
  MEDIUM GPU014 Node pool could run on fewer nodes · pool/inference-spot
         - 4 nodes of 4 GPUs each; at the fullest step (Dec 7 00:00 UTC) its pods requested 5 GPUs,
           which fit on 2 nodes when each pod is placed whole, the largest first
         - 2 nodes were spare at every step of the window; over the window the nodes its pods did
           not need add up to 48.2 node-hours, 192.7 GPU-hours
         - the pool's nodes are spot capacity
         - these GPU-hours are already counted, node by node, under GPU004: this finding adds no
           waste
         → Lower the pool's size, or its autoscaler's minimum, by 2 nodes, and make room first:
           cordon the emptiest node and let its pods move. For the pods to stay packed afterwards
           the scheduler has to fill nodes before it spreads: KAI Scheduler bin-packs GPUs by
           default; the default scheduler needs MostAllocated scoring for nvidia.com/gpu. Keep the
           spare if it is headroom you want for a node failure or a burst, and accept this finding.

Node pools
  POOL            CAPACITY   GPU        NODES  GPUS  OFFERED  REQUESTED      ACTIVITY  COST       WASTE GPU-HOURS
  inference-spot  spot       l4         4      16    385.3    120.4 (31.2%)  69.9%     $107.89    264.9
  research        on-demand  l4         2      8     192.7    48.2 (25.0%)   70.0%     $134.87    144.5
  train-a100      on-demand  a100-80gb  3      24    578.0    433.5 (75.0%)  90.0%     $1,734.00  144.5
```

Each node of `train-a100` has two GPUs free as well, and the pool gets no finding: its jobs take six GPUs each,
and no two fit on a node of eight. On GKE a pool that is not spot shows no capacity: GKE labels only the nodes
that are spot or preemptible.

## When the GPUs work

Every report ends its tables with the fleet by hour of the day, UTC. This is the demo fleet's:

```text
GPUs by hour of day (UTC)
hour       00    06    12    18
offered    ████████████████████████  21.0 GPUs on average
requested  ▇▇██████▇▇▇▇▇▇▇▇████████  19.2 GPUs on average
active     ▂▂▂▂▃▃▃▃▃▃▄▄▄▄▄▄▄▄▄▃▃▃▃▂  7.0 GPUs on average
Fewest at work at 01:00: 3.3 active of 18.0 requested. Most at 16:00: 9.9 of 20.0.
```

Each column is an hour. The rows share one scale, so the gap between requested and active is what the fleet holds
and does not use, hour by hour: a flat requested row over an active row that rises and falls is a fleet that does
not scale with its load. Over a window of several days each hour is the average of the days, which shows a daily
pattern and hides a weekly one. Active GPUs are requested GPUs weighted by the activity the DCGM exporter measured;
an hour it measured nothing in is drawn as a dot.

## Accepting a finding

Some waste is a decision: headroom kept for a launch, a model held as a rollback target. List such findings in a
file and pass it with `--accept`, so they stop tripping the gates and hiding the findings nobody has decided on:

```text
# RULE  TARGET  [until=YYYY-MM-DD]  [reason]
GPU004 node/gpu-h100-b until=2027-01-31 reserved for the January launch
GPU001 research/Pod/notebook-* until=2027-03-31 culled weekly by the notebook controller
```

```bash
gpucost scan --prometheus http://localhost:9090 --prices prices.csv --accept accepted.txt --fail-on high
```

The target is the one the report prints; `*` stands for any run of characters but a slash, so `research/*/*`
covers a namespace and `research/*` covers nothing. An accepted finding leaves the findings, the recoverable
waste and the gates, and is listed under "Accepted findings" with its reason. Its GPU-hours leave the waste columns
of the namespace, workload and node tables too, so the columns still add up to the total.

Give every line a last day. The day after it the finding is back in the report, with a note that the acceptance
ran out; a line that covers no finding any more is pointed out so the file does not outlive what it was written
for, unless its rule is off or its namespace out of the scan's scope. `gpucost diff` lists a finding accepted between two reports apart from the resolved ones.
[`examples/accepted.txt`](../examples/accepted.txt) is a file to start from.

## Narrowing a scan

`--namespace ml` reports only that namespace's pods, and `--exclude-namespace kube-system` leaves a namespace's
out; both repeat. Nodes are judged on every pod either way, since a node's GPUs are shared. `--skip-rule GPU007`
turns a rule off, by ID or by name (`oversized-gpu`), and the report says which rules were off. A rule that is off
claims no waste, so a later, more general rule may report what it would have: with GPU011 off, a pod in a restart
loop is reported as idle.

## Graphs and alerts

A report is a document; to graph waste over months or be paged about it, put its figures back into Prometheus.
`-o prometheus` writes them in the text format: totals, findings by severity, each finding's waste, and
per-namespace, per-model and per-node-pool figures, all gauges over the scanned window, in base units (GPU-seconds
and joules: divide by 3,600 for GPU-hours and by 3.6 million for kWh). A model's figures are its GPU time and its
cost per million output tokens, or per million input tokens for a model that generates none, such as an embedding
model. There are two ways in.

On a machine with the node exporter, write the file into its textfile collector's directory. `--out` replaces the
file whole, so the collector never reads half of one:

```bash
gpucost scan --prometheus http://localhost:9090 --prices prices.csv -o prometheus --out /var/lib/node_exporter/textfile/gpucost.prom
```

From a CronJob, which has no such directory, push them to a Pushgateway while the report goes to the log as
before:

```bash
gpucost scan --prometheus http://prometheus:9090 --prices prices.csv -o markdown --pushgateway http://pushgateway.monitoring:9091
```

The push replaces everything the job `gpucost` pushed before, so a finding that is fixed disappears. It carries
neither the token nor the headers given for Prometheus; for a Pushgateway behind basic authentication, write
`user:password@` in its URL. In the cluster, `deploy/gpucost.yaml` has the flag and the Pushgateway's port in the
NetworkPolicy's egress, which allows only Prometheus and DNS as shipped, both commented out: uncomment the two.

[`examples/alerts.yml`](../examples/alerts.yml) has three rules over these metrics: waste running over a monthly
budget, a high finding that has stood for three days, and gpucost itself gone quiet, which matters because a
Pushgateway keeps serving the last figures for ever. Each is unit-tested in
[`examples/alerts.test.yml`](../examples/alerts.test.yml).

The metrics name namespaces, workloads and models, like the report. Each finding is one series, so the count
grows with findings, not with pods.

## Choosing a window

A day finds idle GPUs and stranded nodes; a week catches models busy only on some days and workloads that scale
over the week. Beyond 10,000 steps, 34 days at the default step, the step widens, to stay clear of Prometheus' limit
of 11,000 points per series. Scans of long windows ask Prometheus for more; four queries run at a time.

## Outputs

`-o table` (the default) for a terminal, `-o markdown` for a pull request, wiki or job summary, `-o json` for scripts
and dashboards (schema `gpucost.report/v1`), `-o csv` for one row per finding, `-o html` for a page to open or
attach. `--out FILE` writes to a file. `gpucost diff` reads the JSON back.

The HTML report is one file that fetches nothing: no script, font or style comes from a network, so it opens from
a laptop, a CI artifact or a bastion with no way out. It has the summary, every finding with its evidence and fix
folded under it, the node, model, namespace and workload tables, and GPUs offered, requested and active by hour of
day as a chart: point at an hour, or focus the chart and use the arrow keys, for its figures; "Table view" under it
has the same numbers. The page follows the reader's light or dark setting. Names from the cluster are escaped.

```bash
gpucost scan --prometheus http://localhost:9090 --prices prices.csv -o html --out gpu-report.html
```

One scan can feed every format. Save the JSON, then `gpucost render` writes it as anything else without asking
Prometheus again; what it writes is, byte for byte, what the scan would have written in that format. It also reads
a report long after Prometheus has dropped the metrics behind it.

```bash
gpucost scan --prometheus http://localhost:9090 --prices prices.csv -o json --out report.json
gpucost render -o html --out report.html report.json
gpucost render -o prometheus --out /var/lib/node_exporter/textfile/gpucost.prom report.json
```
