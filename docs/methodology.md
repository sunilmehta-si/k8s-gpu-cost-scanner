# Methodology

How gpucost turns metrics into GPU-hours, costs and findings, and what it cannot see. Every number in a report
comes from the steps below; the PromQL for each signal is in the [metrics reference](metrics.md) and in every
report run with `--verbose`.

## The window

A scan covers one window, 24 hours by default (`--window`), ending now or at `--end`. The end is rounded down to
the step (`--step`, 5 minutes by default), so two scans of the same span line up. Range signals are sampled at every
step: a 24-hour window at 5 minutes has 289 points. Prometheus refuses more than 11,000 points per series: the step of
a window longer than 10,000 steps is widened.

## GPU-hours

A pod's **GPU-hours** are the GPUs it requested, summed over every step it was running, times the step's length.
They come from kube-state-metrics: `kube_pod_container_resource_requests` for `nvidia.com/gpu` and
`nvidia.com/mig-*`, joined with `kube_pod_status_phase{phase="Running"}` so pending and finished pods count
nothing. Duplicate kube-state-metrics replicas are collapsed before a pod's containers are added up.

Summing per step, not averaging, matters: a pod that ran for one hour of a day counts one GPU-hour, not a day's
worth. The sum is a Riemann sum, so a pod's first and last steps can be off by up to one step each.

A **MIG slice** counts as its share of the physical GPU's compute: `3g.40gb` on an A100 or H100 is 3/7 of a GPU, on
an A30 or an RTX PRO 6000 a profile's slices are out of 4. When the GPU model is unknown, 7 is assumed and the
report says so (blind spot B004). A node that hands its slices out as `nvidia.com/gpu` (the device plugin's `single`
MIG strategy) is told by its `nvidia.com/gpu.product` label, which names the profile, when kube-state-metrics exports
it. These **GPU-equivalent hours** are the unit prices and waste are counted in.

A node's **offered GPU-hours** are its allocatable GPUs (`kube_node_status_allocatable`) summed the same way.

## Dynamic Resource Allocation

A cluster can hand out GPUs through Dynamic Resource Allocation (DRA) instead of the device plugin. A pod then
holds its GPUs through a ResourceClaim and requests no `nvidia.com/gpu`, and a node publishes its GPUs in
ResourceSlices and advertises none, so neither shows in the two signals above. gpucost reads both from
kube-state-metrics, for the devices of NVIDIA's DRA driver (`driver="gpu.nvidia.com"`):

- **Pods.** `kube_resourceclaim_status_allocation_device_info` has one series for each device a claim holds, and
  `kube_resourceclaim_status_reserved_for` one for each pod a claim is reserved for. A running pod's GPUs are the
  devices of the claims reserved for it, read from the device's name: `gpu-0` is a whole GPU and
  `gpu-0-mig-1g24gb-19-0` a MIG device of profile `1g.24gb`, counted as its share of the GPU like any MIG slice.
  A claim reserved for several pods is shared: each pod counts an equal part of its devices, so the GPU is
  counted once. A claim that stays allocated with no running pod counts for nobody.
- **Requests met through DRA.** On a cluster that meets `nvidia.com/gpu` requests through DRA, a pod shows both as
  a request and as the claim the scheduler made for it. They are the same GPUs: only what a pod's claims hold
  beyond its request is added.
- **Nodes.** `kube_resourceslice_devices` gives the number of devices in each of a node's slices, and not what
  they are. NVIDIA's driver lists more devices than the node has GPUs when it publishes MIG devices, with dynamic
  MIG on (every GPU and every way to partition it) and with passthrough on (every GPU twice). So the count is
  capped at the physical GPUs the DCGM exporter reports on the node. On a node the exporter reports no GPU of,
  the count cannot be checked: the node's GPUs no pod claimed are then not reported (GPU004) nor taken for free
  (GPU009), and the report says so.
- **Activity.** The DCGM exporter names the pod on a GPU allocated through a claim when it runs with
  `--kubernetes-enable-dra`. It repeats a shared GPU's series for each pod that shares it, and the pods split the
  GPU's power between them.

kube-state-metrics exports ResourceClaims and ResourceSlices from 2.21.0, and only when `resourceclaims` and
`resourceslices` are added to its `--resources`. When pods refer to ResourceClaims and none is exported, the
report has a blind spot (B006), and `gpucost doctor` says what to turn on.

## Activity

GPU activity comes from NVIDIA's DCGM exporter. gpucost prefers the graphics-engine activity profiling field
(`DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO` from exporter 4.9, `DCGM_FI_PROF_GR_ENGINE_ACTIVE` before), the share of time
any kernel occupied the GPU's engine. When only the coarser utilization field is exported
(`DCGM_FI_DEV_GPU_UTIL_RATIO`, or `DCGM_FI_DEV_GPU_UTIL` in percent before 4.9), it is used and reads higher, since
it counts a GPU busy whenever one kernel runs.

Exporter 4.9.0 renamed its fields and changed their units (percent to ratio, MiB to bytes). gpucost queries
whichever names the server has and converts the old units, so reports read the same before and after an upgrade.

Each DCGM series is tied to a pod by the exporter's pod mapping. When Prometheus scrapes the exporter without
`honor_labels`, the workload's labels arrive as `exported_pod` and `exported_namespace`, and plain `pod` and
`namespace` name the exporter itself; gpucost reads the exported labels first, then `pod`, then the older
`pod_name`, and only counts a sample for a pod that requested GPUs, so the exporter's own pod is never taken for a
workload.

A pod's activity at a step is the average over its GPUs; its **activity stats** (average, 95th percentile by the
nearest-rank method, peak) cover only the steps it held the GPUs. **Coverage** is the share of those steps with a
value. A pod is judged idle only when at least half its GPU time was measured (`MinCoverage`).

## Serving engines

vLLM, SGLang, Hugging Face's Text Generation Inference (TGI) and Text Embeddings Inference (TEI), llama.cpp's
server and NVIDIA's Triton Inference Server export what they are doing: requests running and waiting, KV cache use (vLLM and SGLang), and counters of
finished requests and tokens. Their series are tied to pods by the scrape's target labels (`namespace` and `pod`
from a PodMonitor or ServiceMonitor, or the older `kubernetes_namespace` and `kubernetes_pod_name`).

- vLLM's data-parallel engines (the `engine` label) each run their own batch, so their running and waiting requests
  add up; their KV cache use is averaged.
- SGLang repeats the scheduler's numbers on every tensor-parallel rank, so its ranks are not added.
- NVIDIA NIM for LLMs needs nothing of its own: it serves its engine's metrics unchanged, under the `vllm:` or
  `sglang:` names, so a NIM pod is read as that engine. It serves them at `/v1/metrics` (checked against NIM for
  LLMs 2.1.7), which is the path its PodMonitor has to name.
- TGI names no model in its metrics, so its models are listed by workload, and has no KV cache gauge, so GPU005
  does not size its replicas. Its token counts are the sums of its per-request histograms.
- llama.cpp's server (started with `--metrics`) counts tokens and no requests. A step it processed a token in,
  prompt or generated, is a step it worked in, so a server that answers only embeddings is not taken for idle.
- TEI has no gauge of requests running. Its load is the requests it answered in each step, so its busy share is
  the share of steps it answered one in: an upper bound on the time it was busy, since one short request marks
  its whole step. With no KV cache to read, GPU007 judges it on GPU activity alone.
- Triton has one series per model and often serves several from one pod. A pod's load is all its models together,
  and it is listed under the one model's name or as "3 models". It counts requests and no tokens, so it has a cost
  and no cost per token. With its vLLM backend it exports vLLM's metrics too, and the pod is read as vLLM.
- A server scraped twice (two jobs, two Prometheus replicas) is collapsed.
- Token and request counts are `increase()` over the window, which handles counter resets.
- A pod's **busy share** is the share of the steps it held GPUs with at least one request running.
- vLLM's `vllm:engine_sleep_state{sleep_state="awake"}` gives the steps the engine slept.

## Waste, counted once

Findings come from 14 rules, run from the most specific cause to the most general. When a rule counts a pod's
GPU-hours as waste, no later rule counts them again, so the findings add up to the total without double counting.
The [findings reference](findings.md) has each rule's exact test.

| Order | Rule | Waste |
|---|---|---|
| 1 | GPU011 restart loop | all the pod's GPU-hours, when it did no work between restarts |
| 2 | GPU013 not ready | the pod's GPU-hours at the steps it was Running and not Ready, when its GPUs were idle in them |
| 3 | GPU003 engine asleep | the pod's GPU-hours × the share of time asleep, when its GPU was idle while asleep |
| 4 | GPU002 no traffic | all the pod's GPU-hours |
| 5 | GPU008 idle stretch | each stretch of `--idle-stretch` hours or more with no request on any replica, less its first 30 minutes |
| 6 | GPU001 idle GPU | all the pod's GPU-hours not yet counted |
| 7 | GPU010 partly idle | the pod's idle GPUs × the hours it ran, less hours already counted, when its other GPUs were busy |
| 8 | GPU005 excess replicas | replicas beyond the peak need, at every step, less hours already counted |
| 9 | GPU012 unrequested use | none: the GPU-hours were in use; GPU004 leaves them out |
| 10 | GPU004 stranded GPUs | a node's offered GPU-hours no pod requested and nothing used |
| 11 | GPU014 pool spare nodes | none: GPU004 counts the same GPU-hours node by node |
| 12 | GPU009 unschedulable while free | none: GPU004 counts the free GPU-hours |
| 13 | GPU006 low duty | none: idle GPU-hours are reported apart, less those any rule counted as waste |
| 14 | GPU007 oversized | none: advice |

Stranded GPU-hours belong to no pod, so they never overlap the pod rules.

**Idle stretches (GPU008).** A step is idle for a workload when every replica holding GPUs reported nothing
running and finished no request since the step before. The second test reads the request counter's increase per
step, because a gauge sampled once a step misses a request that came and went between two samples; snapshots
recorded before 0.2.0 lack it, and then the gauge alone decides. Consecutive idle steps make a stretch. A step an
engine did not report, or spent in sleep mode, ends one, and a stretch in which the GPUs' activity averaged twice
`--idle-activity` or more is dropped. Each stretch of at least `--idle-stretch` hours (2) is waste, less its first
30 minutes: an autoscaler waits before it scales to zero, and the model has to load again at the end. Shorter gaps
stay with GPU006 as advice, since recovering them costs a cold start each.

**Restart loops (GPU011).** A pod whose container crashes is restarted in place, with a back-off that grows to
five minutes; through all of it the pod's phase is Running and its GPUs are requested. gpucost counts restarts with
`increase()` of kube-state-metrics' restart counter over the window, for pods that requested GPUs, and calls
`--restart-loop` (5) or more a loop. Whether the GPU-hours are waste depends on what happened between restarts: a
model server that answered nothing, or any other pod whose GPUs stayed idle, wasted all of them; a pod that did
work, or whose GPUs nothing measured, gets the finding without waste. The rule runs first, so such a pod is reported
by its cause and not as a model nobody calls.

**Pods that used some of their GPUs (GPU010).** A pod's activity is the average of its GPUs, so a pod that drives
two of four at 90% reads 45% and no rule on the average faults it. GPU010 reads each GPU on its own over the steps
the pod held it: under `--idle-activity` at the 95th percentile is idle, anything else busy, and a GPU measured for
less than half the pod's time is neither. A pod with idle and busy GPUs wastes the idle ones for the hours it ran.
The evidence names them by their index on the node and says, when the exporter reports memory, whether anything was
loaded on them while the pod held them. MIG slices are not judged this way.

**GPUs in use without a request (GPU012).** A GPU no pod requested is waste only if it sat idle. A container can
reach GPUs it never requested, and a process can run on the host; the scheduler sees neither. gpucost reads each
whole GPU's activity at the steps no requesting pod held it and counts the steps at `--idle-activity` or above. At
each step a node is credited no more busy GPUs than it had unrequested, which keeps a broken pod mapping in the
exporter from looking like this. The GPU-hours found are reported as in use, with the pods the exporter names on
the GPUs, and GPU004 counts only the unrequested GPU-hours that were left idle.

**Node pools with nodes to spare (GPU014).** GPU004 reports unrequested GPU-hours node by node, and a pool of ten
nodes each a quarter empty reads as ten small findings that no one can act on: a quarter of a node cannot be
removed. Where node labels name the pools, gpucost asks the question an owner asks: how many of the pool's nodes
did its pods need? At each step it places the pool's running pods whole onto as few nodes as hold them, the
largest pod first and each onto the first node with room. The sum of the requests is not enough: nine GPUs in
pods of three need three nodes of four GPUs. The nodes that offered GPUs at the step, less those needed, were
spare, and the finding gives the fewest spare at any step, which is what the pool could have run without for the
whole window, and the node-hours spare in all. It is advice, with no waste of its own, because GPU004 has counted
the same GPU-hours. Largest-first packing can use a node more than the best packing would, so the count of spare
nodes is never too high. It moves pods freely between the pool's nodes, which a real scheduler does only if their
selectors, affinities and local disks allow, and it leaves no headroom for a node failure: the finding says what
the GPU requests allow, and the owner decides what to keep. Pools whose nodes differ in size, offer MIG slices or
time-sliced GPUs, or hold a pod with part of a GPU are not judged.

**Pods that could not be scheduled (GPU009).** kube-state-metrics marks a pod the scheduler could place on no node
(`kube_pod_status_unschedulable`). For each such pod asking for whole GPUs, and each step it waited, gpucost
compares what it asks for with the GPUs each node had unrequested. If a node had enough, the GPU count was not the
obstacle: a taint, a selector, CPU, memory or a quota was. If the fleet had enough in all and no node did, the
free GPUs were in pieces. If fewer were free than the pod asks for, the fleet was short while some GPUs sat
unrequested. The finding gives the hours of each and the fix for the longest. It is advice: the free GPU-hours
are GPU004's, and counting the waiting pod's too would count them twice. A pod that waits on a full fleet is not
reported, and MIG slices are not judged.

**Replica sizing (GPU005).** At each step, the replicas needed are the KV cache in use across all replicas divided
by the target share one replica may fill (`--kv-target`, 80%), rounded up, and at least one. The workload's peak
need is the most needed at any step; every replica beyond it, at any step, is waste. KV cache use is the capacity
measure because an LLM server runs out of KV cache before it runs out of compute. A workload that queued a request
at any replica, has one whose queue was not reported, or lacks KV data on more than a fifth of the steps its replicas held GPUs, one that reported nothing
among them, is not judged.

**Per month.** Under the total the report gives the waste at the window's rate over a month of 730 hours: the
window's waste times 730 over the window's hours. It is a rate, not a forecast: a day's scan of a fleet with a
weekly rhythm projects that day thirty times over. Scan a week before quoting the monthly figure.

**Severity** follows the wasted GPU-hours, not their price, so it means the same with or without prices: high
from 24 GPU-hours, medium from 4, low below that. Advice findings waste nothing and are ranked by hours of their
own, GPU012 up to high: the [findings reference](findings.md#severity) says which.

## Cost

A GPU-hour's price comes from you or from OpenCost; gpucost ships no price list, because list prices differ by
cloud, region, commitment and contract, and a made-up price would make every dollar in the report wrong. A node
takes the most specific price that applies: your price for its node pool, for its instance type, for its exact
GPU model, for the model's family (`a100` covers both memory sizes), OpenCost's `node_gpu_hourly_cost` for the
node, then your `*` default. A node with no price is reported in GPU-hours and named as a blind spot. See
[pricing](pricing.md).

**Cost per million tokens** is a model's cost over the window divided by the output tokens it generated, times a
million: what a million tokens cost at the utilization actually seen, idle time included. A model that read tokens
and generated none (embeddings, a reranker, a classifier) is priced per million input tokens instead, and the report
says so; a model with output is never priced per input token, since its cost is not split between the two.

**Energy** is what the requested GPUs drew, in kilowatt-hours. The DCGM exporter reports each GPU's power with the
pod that held it; gpucost averages that over the time the pod held the GPU, adds up the pod's GPUs, and multiplies
by the hours the pod ran. The report gives it per model, workload and namespace, per million tokens in the JSON
report (`kwh_per_million_tokens`), and says for what share of requested GPU-hours power was reported. It is the
GPUs' draw alone: not the node's CPUs, memory or fans, not cooling, and not the GPUs no pod requested. MIG slices
are left out, since the exporter reports the whole GPU's power on each slice. Prometheus knows neither
what a kilowatt-hour emits where the GPUs run nor what it costs, so gpucost turns energy into emissions or money
only with a figure from you: `--carbon-intensity` in grams of CO2e per kWh gives kilograms of CO2e, and
`--energy-price` per kWh gives the electricity bill for the GPUs. Both use one figure for the whole window, where
a grid's intensity moves by the hour: take the result as an estimate of that precision. A cloud GPU's price already
includes its electricity; the energy price is for fleets that pay their own.

## The tables

Each table cuts the same GPU-hours another way, and their waste columns come from the findings, so they agree
with the total.

- **Waste by rule** adds each rule's findings up. It is shown when some rule has more than one finding; with one
  finding to a rule it would repeat the list of findings. A rule with a finding on an unpriced node gives its cost
  as "at least".
- **GPU models** adds the nodes up by GPU product: the L4s may be all requested and a tenth active while the H100s
  sit a quarter unrequested, and those call for different fixes.
- **Node pools** adds the nodes up by the pool their labels name, with how the pool is bought. A node's pool is
  the value of `karpenter.sh/nodepool`, `cloud.google.com/gke-nodepool`, `eks.amazonaws.com/nodegroup` or
  `kubernetes.azure.com/agentpool`, the first of them the node carries, so a node Karpenter launched on EKS is in
  Karpenter's pool. Its capacity is `karpenter.sh/capacity-type`, `eks.amazonaws.com/capacityType`, GKE's
  `gke-spot` and `gke-preemptible`, or AKS's `scalesetpriority`, spelled one way: `spot`, `on-demand`, `reserved`,
  `preemptible`. A pool whose nodes differ says `mixed`. Nodes with no pool label are one row, and a fleet where no
  node has one gets no table. kube-state-metrics exports node labels only when its
  `--metric-labels-allowlist` names them.
- **Nodes** has, for each node, what it offered and what pods requested of it, the node with the most unrequested
  GPU-hours first. A node's waste is its pods' and its unrequested GPUs' together. A node's GPUs are shared by
  every namespace, so its pods and requested GPU-hours count all of them even in a scan limited with
  `--namespace`; otherwise a full node would look empty.
- **Namespaces** and **workloads** have what their pods requested and wasted. A node's unrequested GPUs belong to
  no namespace and are not shared out, so the namespaces' waste adds up to the total less GPU004's.

An accepted finding's GPU-hours are out of every waste column.

## By hour of day

The report lays the window out by hour of the day, UTC. For every step it adds up the GPUs nodes offered, the GPUs
pods requested, and the requested GPUs weighted by their activity; a pod's MIG slices and time-sliced slots count
as their share of a GPU. Each hour's figure is the average of the steps that fell in it, on every day of the
window. Where the exporter measured only some of the requested GPUs in an hour, their activity stands for the rest;
where it measured none, the hour has no active figure. A scan limited with `--namespace` counts those namespaces'
pods against every node.

## Blind spots

A report lists what it could not see and how many GPU-hours that covers: GPU time without activity data (B001),
without a price (B002), nodes of unknown GPU model (B003), MIG slices of assumed size (B004), gaps in
collection (B005), and pods that refer to ResourceClaims on a cluster whose kube-state-metrics exports none
(B006). A blind spot can only hide waste. gpucost never counts a GPU-hour as waste on a guess.

## Limits

- **Memory is not used to size GPUs.** vLLM and SGLang reserve most of the GPU's memory at start whatever the
  model needs, so DCGM's memory use shows the reservation. GPU007 is advice for that reason.
- **Activity is not efficiency.** A GPU 100% active on a badly batched workload is busy, not efficient. gpucost
  finds GPUs doing nothing or little; it does not grade kernels.
- **The window is what it sees.** A model idle all of this window may be busy at month's end. Scan the windows that
  matter, and use `--min-hours` and the thresholds to match your workloads.
- **Time-sliced and MPS-shared GPUs.** Several pods share one physical GPU, each requesting one `nvidia.com/gpu`
  replica. When kube-state-metrics exports GPU Feature Discovery's `nvidia.com/gpu.sharing-strategy`,
  `nvidia.com/gpu.count` and `nvidia.com/gpu.replicas` node labels, a replica counts as its share of a GPU (the
  physical count over the allocatable replicas). Without those labels each replica counts as a whole GPU, which
  overstates GPU-hours and cost on shared nodes.
- **Dynamic Resource Allocation is tested on synthetic metrics only.** The queries run against a real Prometheus
  in the end-to-end test, on series shaped like those in the source of kube-state-metrics 2.21.0, NVIDIA's DRA
  driver 0.5.1 and the DCGM exporter 4.10.0. No part of it has run on a cluster with GPUs. Only the devices of
  NVIDIA's driver are read; a device that several claims consume by shares counts as shared equally, whatever
  the shares.

- **Node pools are read from labels, and tested on synthetic metrics.** The label names and values are those in
  the source and documentation of kube-state-metrics 2.21.0, Karpenter 1.15, GKE, EKS and AKS; the fleet they are
  tested on is synthetic. GPU014 moves pods between a pool's nodes by their GPU requests alone: it does not know
  their CPU and memory, their affinities, or a PodDisruptionBudget that would keep a node from draining.

## How it is tested

- Each rule and each step above has unit tests on hand-built snapshots.
- A synthetic fleet (four nodes and ten workloads, nine of them with one problem each) is backfilled into a real
  Prometheus 3.15.1 with promtool and scanned by gpucost. Each finding is checked against the answer the scenario
  was built to have, and nothing else may count as waste (`hack/e2e.sh`, run in CI). Five more fleets go the same
  way: the same fleet a week on, for `gpucost diff`; one of every other model server; one of faults, a crash
  loop and GPUs used without a request; one whose GPUs are handed out through Dynamic Resource Allocation,
  with metrics shaped like those kube-state-metrics 2.21 and the DCGM exporter write for ResourceClaims and
  ResourceSlices; and one of node pools on EKS, two of Karpenter's and a managed node group.
- The same script checks the metrics gpucost writes, and the example alerting rules over them, with promtool.
- The recording of that fleet is committed, so the same checks and the golden reports in every format run in
  `go test` without Prometheus.
- Fuzz tests cover the parsers.
