# Changelog

## [Unreleased]

### Added
- `activity_measured` in the JSON of `gpucost diff`, and on each point of `gpucost trend`: false where a report
  measured no GPU activity, whose 0 is then no figure.
- `diff` and `trend` note a rule that was turned off for only some of the reports. Its findings were listed as
  resolved, and its waste as saved, without a word.
- `cost_priced` in the JSON of `gpucost diff`, and on each point of `gpucost trend`: false where no requested GPU-hour
  had a price, whose cost of 0 is then no figure. The CSV of `trend` leaves that cell empty.

### Fixed
- `scan` refuses a mistaken `--skip-rule`, `--accept`, `--pushgateway`, `--carbon-intensity` or namespace flag before it
  queries Prometheus. The mistake was found after the whole window was collected and `--save-snapshot` written, and with
  the server down the exit code was 1, not 2.
- A prices CSV row split by a decimal comma or a thousands separator (`l4,0,70`) is an error. It was read as a price
  of 0, and every L4 was free.
- Waste that has a price is shown when no pod in scope has one. The report said "No prices" while `--fail-over-cost`
  tripped on the cost it left out.
- `diff` and `trend` do not read a report without GPU activity as one at 0%: the row is left out of `diff`, `trend`
  shows n/a, and the CSV cell is empty.
- `diff` and `trend` take reports priced in `eur` and `EUR` as one currency.
- A line of the `--accept` file whose rule is off, or whose namespace the scan leaves out, is no longer said to cover
  no finding and to be ready to go.
- `explain` says only of GPU006 that its GPU-hours are reported as idle time; it said so of every advice rule.
- The findings reference gives the severities advice findings really have: GPU012 can be high, so `--fail-on high`
  trips on it, and GPU009 and GPU014 reach medium.
- `diff` and `trend` show waste that has a price when no pod in scope has one, as `scan` does, and refuse two
  currencies there too.
- GPU014 no longer says GPU004 counted its GPU-hours when GPU004 is turned off. Accepting every finding on a pod that
  two rules share leaves no rounding behind as waste.
- The docs give the window at which the step widens (10,000 steps, 34 days at the default), and the comment of
  `examples/prices.csv` lists `pool:`.
- **Hours that nobody measured are no longer counted as waste.** A server scraped for only part of its pod's time was
  called a model without traffic (GPU002) or asleep all along (GPU003), and a replica that reported no load was taken
  for idle (GPU008). GPU005 leaves a workload alone whose queue was not read. So GPU008 no longer judges a workload with
  a replica that exports no metrics, such as the workers of a multi-node server.
- GPU006: hours in which a request was running are not reported as idle when another rule has taken other hours of the
  same pod.

## [0.5.0] - 2026-12-30

### Added
- `-o prometheus` writes `gpucost_model_cost_per_million_input_tokens` for a model that generates no tokens (an
  embedding model, reranker or classifier), the figure the other formats already gave.

### Changed
- The model metrics carry an `engine` label. A Deployment rolled from one model server to another inside the
  window serves one model name from both, and without the label the two were one series written twice.
- The RTX 6000 Ada Generation is `rtx-6000-ada`, apart from the Quadro RTX 6000 (`rtx-6000`); "Ada" is kept on
  every RTX card. A price set for `rtx-6000` no longer prices the Ada card.
- `gpucost diff -o json` has an `engine` field on each model row: the models are paired by engine too.
- With no GPU pod in scope, `priced_share` and `gpucost_priced_ratio` are the priced share of the nodes'
  GPU-hours.
- GPU006 idle GPU-hours leave out the hours another rule counted as waste, not only an idle stretch's: a pod of 11
  GPU-hours could read 8 wasted and 10 idle.
- `doctor` refuses `--snapshot` together with `--prometheus`, as `scan` does, and `record` and `doctor` refuse an
  argument that is not a flag. `record -o FILE --verbose true --redact` stopped reading at `true` and saved the
  snapshot unredacted.
- A report that `--out` replaces keeps that file's permissions; one kept at 0600 became 0644 on every rewrite.
- **A limit of 0 is a limit.** `--fail-over-cost`, `--fail-over-gpu-hours`, `--fail-over-increase` and
  `--fail-over-share` at 0 trip on any waste, as their help says ("more than this"). 0 was read as no gate. A script
  that passes 0 to turn the gate off must leave the flag out.
- `--fail-over-cost` is an error, exit 1, when there is waste and none of it has a price: the budget cannot be
  checked. It always passed.
- Flags that were dropped without a word are usage errors: `--window`, `--step` and `--end` beside `--snapshot`, and
  `--pushgateway-job` without `--pushgateway`. So is a `--namespace` that no namespace can have, an empty one or
  `a,b`: it matched no pod, and a gate passed because a variable was not set.
- `--out` creates a file as the umask allows, no longer 0644 whatever it is, and writes through a symbolic link
  instead of replacing the link. For a textfile collector that runs as another user, check the umask gpucost runs
  under.
- A prices CSV with two `gpu` or two `price_per_gpu_hour` columns is refused; the last one was used. So is a
  snapshot with a step it cannot have been recorded at, which read as 0.0 GPU-hours.
- New exits, for scripts: an empty `--fail-on` or `--fail-on-new` (an unset variable) is a usage error, exit 2,
  where it meant no gate. `trend --fail-over-share` is an error, exit 1, when there is waste and no GPU-hours
  offered are known. `doctor` fails when a required query failed; it said "Ready". A Pushgateway that answers 301,
  302 or 303 is an error: a login page's 200 read as a push. A file with two reports in it, or a damaged `.json.gz`,
  is refused.
- `diff` and `trend` JSON: `priced` on changed findings, models and standing findings.

### Fixed
- `gpucost diff` paired a model by namespace, workload and name. A Deployment rolled from vLLM to SGLang has two
  report rows under one name: both were compared with one earlier row, and the engine that went was never listed
  as gone.
- The hour-of-day averages left out the steps in which the fleet had no GPUs. A fleet that scales to zero was
  averaged over its hours up alone: 4 GPUs up one day in two read as 4, not 2.
- A model server scraped twice (two jobs, two Prometheus replicas) had its tokens and requests counted twice,
  which halved its cost per million tokens. The methodology said such a server is counted once; now it is.
- `--redact` left the `service`, `cluster` and `project_id` labels as they were, and a failed query's note named
  the Prometheus server. All four are replaced.
- A node without a price that no pod in scope ran on gave a GPU004 with no cost and no blind spot. B002 names it.
- A priced fleet with no GPU pod in scope was reported as "No prices": the cost totals and metrics were dropped
  and `diff` and `trend` took the report for an unpriced one.
- An `--accept` file that starts with a byte order mark was refused with `no rule "\ufeff#"`.
- An error in a prices CSV named the count of rows read, not the line in the file, so comments and blank lines
  put it off.
- A mixed MIG node's offered GPU-hours, and the hours of GPU005 and GPU012, were summed in Go's map order and
  differed in their last digits from run to run.
- `gpucost diff --fail-on-new` said "1 new findings".
- An OpenCost price of +Inf (one +Inf sample in the window makes its average +Inf) was taken as the node's price,
  and made the node's cost and the fleet's totals infinite. The node falls through to the next price.
- `NaN` and `Inf` were read as numbers by every number flag. NaN passes every range check, so a NaN threshold
  changed the findings without a word and made `-o json` fail after the scan; a NaN budget limit
  (`--fail-over-cost`, `--fail-over-gpu-hours`, `diff --fail-over-increase`, `trend --fail-over-share`) switched
  the gate off; `diff --min-change NaN` listed every finding as changed. All are usage errors now.
- `gpucost diff --min-change 0` used the default 0.1, so a finding that moved by less was counted unchanged. Zero
  lists every change.
- Models of equal GPU-hours, the same Deployment in two namespaces for one, were listed in Go's map order, which
  changes from run to run. The trend's resolved GPU-hours a day were summed in that order too, and differed in
  their last digits.
- A MIG slice of a profile with a suffix (`1g.10gb+me`, `-me`, `+me.all`, `+gfx`) was counted as a whole GPU. The
  device plugin names its resource `nvidia.com/mig-1g.10gb.me`, which kube-state-metrics writes
  `nvidia_com_mig_1g_10gb_me`; on an A100, seven of its slice-hours were seven GPU-hours, in cost and in waste,
  instead of one.
- A ResourceClaim with administrative access to a GPU (a monitoring agent's) was counted as holding it: its pod
  became a GPU pod and the GPU's real holder was given half of it. Claims with `admin_access="true"` are left out,
  and the `dra` scenario of the end-to-end test now has one.
- `-o prometheus` wrote the same series twice when a rule found two pods of one workload, two idle pods of a
  Deployment for instance; the Pushgateway refuses such a push and the textfile collector drops the file. They are
  one series now, their sum.
- `gpucost diff` and `gpucost trend` matched such findings one against another: a workload whose idle pods went
  from two to one was reported unchanged, and stood twice in the trend. They are merged by rule and target first.
- A model's kWh per million tokens divided the energy of the replicas that reported power by the tokens of every
  replica, and came out too low when some reported none.
- A GKE node labelled `gke-provisioning=standard` is on-demand capacity, as EKS, AKS and Karpenter nodes are, not
  "standard".
- `--step` under a second gave PromQL ranges of `[0s]`, which Prometheus refuses; a step is now at least a second
  and rounded up to whole seconds.
- Prices: `inf` and `Infinity` were accepted as a price; a prices CSV saved by Excel or Numbers, which starts with
  a byte order mark, was refused; and one GPU priced twice in a file took the later price silently. It is now an
  error that names both lines.
- Token counts that round up to the next unit read 1.0M, not 1000.0K.
- GPU010 counted a whole GPU for each idle GPU of a pod that holds a time-sliced slot or shares a ResourceClaim: the
  waste was double, and counted once for each pod of the claim.
- When the queries for a model server's window counters failed and its per-step series were there, a server that
  answered requests got GPU011 "answered no request", and GPU001 and GPU002 with it.
- A finding of 24.0 GPU-hours was medium, not high: 288 five-minute steps sum to 23.99999999999993. Every hour
  threshold has the tolerance the idle stretch had, so `--fail-on high` and `--min-hours` hold at the figure
  printed.
- With `--min-hours 0`, GPU005, GPU008, GPU009 and GPU012 reported findings of 0 GPU-hours.
- GPU004 wrote a node's slots or MIG slices as GPUs ("8 GPUs at most" on a node of two time-sliced GPUs). GPU006,
  GPU007 and GPU008 name the ResourceClaim their pods hold, as the other rules do.
- `gpucost diff` showed the first pod alone of a workload's accepted per-pod findings, and `gpucost trend` counted a
  finding the latest report accepts as resolved.
- An acceptance that ran out and was renewed by a later line was noted as "the finding is back".
- A prices CSV with a byte order mark before a quoted header is read. `Pool:` and `INSTANCE:` in any case are the
  `pool:` and `instance:` prefixes; they were read as GPU model names and priced nothing.
- `--redact` left a pod, node or workload name in clear under a label it does not list
  (`statefulset_kubernetes_io_pod_name`, `app`, `k8s_node_name`), and in the server's own words in a note of a
  failed query. A name the snapshot holds is replaced wherever it stands.
- A password in a Prometheus or Pushgateway URL was printed in the error that refuses the URL, in a refused push and
  under `--verbose`.
- A NaN or infinite instant sample made `record` and `scan --save-snapshot` fail and save nothing. A +Inf power
  average or a NaN activity point gave "+Inf W" or "NaN%" and made `scan -o json` fail.
- A gateway's refusal in JSON of its own (`{"message": ...}`) was reported as `HTTP 403:` with nothing after it.
- A pod's not-ready share of a shared GPU, and the KV cache use of three or more vLLM engines, were summed in Go's
  map order and differed in their last digits from run to run.
- `gpucost diff` and `gpucost trend` take flags after the reports, as `render` does; `trend a.json b.json -o csv`
  looked for a file called `-o`. `diff - -` says that standard input can be one report.
- A pod whose hours another rule had counted in full got a second finding of 0 GPU-hours, from GPU003 for a sleeping
  vLLM engine or from what rounding left over, and `--fail-on low` tripped on it.
- The Markdown reports show a model's name, an acceptance's reason or a server's error as text. HTML, a link or an
  image in one was rendered.
- `--redact` left Helm release, app, chart, cluster, tenant and team labels in clear, and the addresses of stores
  and DNS servers in a note.
- A NaN or infinite GPU memory sample read as a known peak of 0%, or as +Inf.
- `--out /dev/stdout` works when the shell sends standard output to a file, and an error of `--out` names the path
  given, not a temporary file.
- `doctor`, `record` and the note on two windows of different length write `1d`, not `24h0m0s`.
- SECURITY.md and the Pushgateway section said a push carries no credentials. A `user:password@` in the
  Pushgateway's URL is sent, as basic authentication.
- Hours counted as waste twice, or that did work: GPU005 took the one replica that was needed after GPU008 or GPU002
  had taken its idle hours, so a workload could read as 100% waste; GPU008, GPU003 and GPU010 took hours an earlier
  rule had counted from the hours the pod worked.
- A StatefulSet's pod replaced on another node held 1 GPU, not 2, and counts on each node for its time there; the
  node it left was reported as unrequested. One that got another GPU has that GPU's memory peak, and not the power
  of both.
- Slices advertised as `nvidia.com/gpu` (the `single` MIG strategy) count as slices; an A100 cut in seven was seven
  GPUs. A time-sliced node that joined within the window counts its slots, whichever of its label sets comes last.
- A DCGM exporter scraped twice no longer doubles a GPU's measured time. GPU002 does not call a server that read
  prompt tokens one with no traffic. GPU005 does not judge a workload with a replica that reported nothing. GPU009
  does not take unconfirmed ResourceSlice devices for free GPUs.
- `trend --fail-on-rising` does not trip on a rise in the last digits, the currency is the priced reports', and
  overlapping windows are noted. `diff` and `trend` show no cost where a report has no price.
- A line feed at the end of `GPUCOST_PROMETHEUS_TOKEN`, which failed every request, is cut off. `--header 'Host:
  name'` reaches the server. A server's warning on metric discovery is noted.
- Markdown: stars and underscores in names are not emphasis. `--energy-price 0.085` is printed as given. `gpucost
  explain -h` prints its help.
- Docs: an RTX PRO 6000 divides into 4 MIG slices, and GPU007 reads activity at the 95th percentile, both as the
  code does.

### Security
- `gpucost -h`, or any mistyped flag, no longer prints the password held in `GPUCOST_PROMETHEUS_URL`. A key in the
  URL's query (`?token=`, `?api_key=`) stays out of reports, snapshots and errors, and a refused `--header` is not
  printed.
- A snapshot written over an existing file is readable by its owner only, as a new one is.

## [0.4.0] - 2026-12-13

### Added
- GPUs handed out through Dynamic Resource Allocation are counted. A pod that holds GPUs through a ResourceClaim
  requests no `nvidia.com/gpu`, and a node that publishes them in ResourceSlices advertises none; both were
  invisible before. gpucost reads the claims and slices of NVIDIA's DRA driver from kube-state-metrics 2.21
  (`kube_resourceclaim_status_allocation_device_info`, `kube_resourceclaim_status_reserved_for`,
  `kube_resourceslice_devices`): whole GPUs and MIG devices, a claim shared by several pods counted once, a
  request met through DRA not counted twice, and a node's device count capped at the GPUs the DCGM exporter
  reports. Findings name the claim, the report says how much of the fleet holds GPUs this way, and
  `record --redact` replaces claim and pool names. Tested on synthetic metrics against a real Prometheus, not on a
  cluster with GPUs: see the methodology.
- `gpucost trend REPORT.json...` lines up two or more saved JSON reports by their windows: the waste a day in
  each, drawn as a row of bars; the waste by rule in the first against the latest; how long each finding of the
  latest report has stood and what it wasted in that time; and what was resolved since the first. Windows of
  different lengths compare by the day and as a share of the GPU-hours offered. Output as a table, Markdown, JSON
  (schema `gpucost.trend/v1`) or CSV with one row for each report. `--fail-over-share` exits 3 when the latest
  report wastes more than that share of the GPU-hours offered, and `--fail-on-rising N` when the waste a day rose
  in each of the last N reports.
- Node pools. gpucost reads each node's pool, and whether it is spot, on-demand or reserved capacity, from the
  node labels Karpenter, GKE, EKS and AKS set, when kube-state-metrics exports them
  (`--metric-labels-allowlist=nodes=[...]`). The report gains a node pools table in the table, Markdown, HTML and
  JSON formats, `-o prometheus` writes `gpucost_pool_*` series, a GPU004 finding names the node's pool, and
  `record --redact` replaces pool names.
- GPU014, node pool could run on fewer nodes: a pool of two nodes or more whose pods, each placed whole and the
  largest first, would have fitted on fewer of its nodes at every step of the window. The finding gives the nodes
  to spare and their node-hours. It is advice and counts no waste, since GPU004 counts the same GPU-hours node by
  node. Pools of mixed node sizes, MIG slices or shared GPUs are not judged.
- A price for a node pool, `pool:NAME` in the price file or `--price pool:NAME=0.28`, which comes before every
  other price: a spot pool no longer has to be priced at its GPU model's on-demand rate.
- `gpucost doctor` says how many nodes it found a pool for, and lists the labels to export when it found none.
- Blind spot B006: pods refer to ResourceClaims and kube-state-metrics exports none, so their GPUs are in no
  figure.
- `gpucost doctor` says whether ResourceClaims and ResourceSlices are exported and whether the DCGM exporter names
  the pods that hold GPUs through claims, with what to turn on.
- GPU013, pod held GPUs while not ready: a pod that was Running and not Ready for `--min-hours` or more while it
  held GPUs, such as a model server whose readiness check never passes or one that takes hours to load. A Service
  sends it no request. The hours it was not ready count as waste when its GPUs were idle in them; a pod whose GPUs
  worked meanwhile gets the finding with no waste. Reads `kube_pod_status_ready`.
- `gpucost doctor` says whether pod readiness is reported and how many GPU pods stayed not Ready.

### Changed
- The note for a signal that was skipped names the least the signal needs, not every combination of metrics it
  could have used.

### Fixed
- A report's figures could differ in their last digits from one run to the next on the same snapshot: unrequested
  GPU-hours and a pod's power were added up in the order Go walks a map, which changes each run. They are now added
  in a fixed order, and a test analyses each recorded fleet sixty times and wants one report.

## [0.3.0] - 2026-12-11

### Added
- GPU010, pod used only some of its GPUs: a pod that held two or more GPUs, drove some and left the others under
  `--idle-activity` for its whole time, such as a job that asks for four GPUs and trains on two. The pod's average
  activity hides it; each GPU is now read on its own. The idle GPUs count as waste for the hours the pod ran.
- GPU011, pod kept restarting while holding GPUs: a pod whose containers restarted `--restart-loop` (5) times or
  more in the window. A pod in CrashLoopBackOff stays Running and keeps its GPUs; when it did no work between
  restarts all its GPU-hours count as waste, under this rule and not as an idle pod or a model without traffic.
  The evidence gives the restart count, the interval and the last termination reason, and the advice differs for
  OOMKilled. Reads `kube_pod_container_status_restarts_total` and `kube_pod_container_status_last_terminated_reason`.
- GPU012, GPUs busy that no pod requested: a node's GPUs ran work at times the scheduler believed them free, from a
  container that reaches GPUs without requesting them or a process on the host. The finding gives the GPU-hours in
  use, what they cost, the GPUs, and the pods the DCGM exporter names on them. It counts no waste.
- GPUs by hour of day: the report draws, for each hour (UTC), the GPUs offered, requested and active, and names
  the hours with the fewest and the most GPUs at work. The JSON report carries the same as `hours`. Over a window
  of several days each hour is the average of the days.
- `gpucost scan --accept FILE` takes findings the fleet's owners have decided to keep out of the findings, the
  totals, the tables' waste columns and the gates. Each line of the file is a rule, a target or a pattern for one, an optional last day and a
  reason. Accepted findings are listed apart with their reason; one whose day has passed is back in the report, and
  a line that covers no finding is pointed out. `examples/accepted.txt` is a file to start from.
- `gpucost render REPORT.json -o FORMAT` writes a report saved with `-o json` in any other format, without
  querying or analysing again: one scan can feed a job summary, an HTML page and a metrics file.
- `-o html` writes the report as one self-contained page: summary tiles, findings with their evidence folded
  under each, the tables, and a chart of GPUs offered, requested and active by hour of day with a hover readout
  and a table view. It fetches nothing, so it opens from a file or a CI artifact; it follows the reader's light or
  dark setting.
- `-o prometheus` writes the report's figures in the Prometheus text format, for the node exporter's textfile
  collector or a Pushgateway: totals, findings by severity, each finding's waste, and per-namespace and per-model
  figures, as gauges in base units (GPU-seconds, joules). The end-to-end script checks them with `promtool`.
- `--pushgateway URL` sends those metrics to a Prometheus Pushgateway as well, under `--pushgateway-job`
  (default `gpucost`), replacing the job's earlier metrics, so a CronJob with no disk can publish them. The push
  carries none of the credentials given for Prometheus.
- `examples/alerts.yml`: alerting rules over those metrics (waste over a monthly budget, a high finding standing
  for three days, a scan that stopped), unit-tested with `promtool test rules` in the end-to-end script.
- The summary gives the waste at the window's rate over a month of 730 hours, in money when priced and in
  GPU-hours otherwise (`waste_cost_per_month`, `waste_gpu_hours_per_month` in the JSON).
- Waste by rule: what each rule's findings add up to, shown when some rule has more than one finding, so a fleet
  with a hundred findings says first where the waste is. `waste_by_rule` in the JSON.
- A GPU model table, for fleets of more than one product: nodes, GPUs, GPU-hours offered and requested, activity,
  cost and waste for each, which shows the kind of GPU there is too much of. `gpu_models` in the JSON.
- A node table in the report, for fleets of more than one node: each node's GPU, GPUs offered and requested,
  activity, cost and wasted GPU-hours, the node with the most unrequested GPU-hours first. `nodes` in the JSON.
- `--carbon-intensity` (grams of CO2e per kWh) and `--energy-price` (per kWh) turn the energy the GPUs drew into
  kilograms of CO2e and into an electricity cost, in the summary and the JSON report.
- `--exclude-namespace` leaves a namespace's pods out of a scan, and `--skip-rule` turns a rule off by ID or name.
  The report lists the rules that were off.
- `gpucost doctor` says whether container restarts are counted and how many GPU pods are in a restart loop.

### Changed
- Built with Go 1.27.5, which fixes four standard-library vulnerabilities `govulncheck` finds reachable from
  gpucost (GO-2026-7038, GO-2026-7049, GO-2026-7051, GO-2026-7052).
- The methodology says how NVIDIA NIM for LLMs is read: as the vLLM or SGLang engine inside it, whose metrics
  it serves unchanged.
- `--out FILE` writes the report beside the file and renames it into place, so a reader never sees half a report
  and a failed write leaves the last one. Devices such as `/dev/stdout` are written directly.
- GPU004 no longer counts as waste the unrequested GPU-hours that ran work (GPU012): only those that sat idle.
- The demo fleet has a distillation job that asks for two GPUs and trains on one, so its report shows GPU010. Its
  totals moved with it: 11 GPU pods, $727.41 of recoverable waste over 226.3 GPU-hours, 10 findings.

### Fixed
- Counts read in the singular: "1 node", "1 GPU pod", "1 more finding".
- SECURITY.md said every call to Prometheus was a POST; the label values call has been a GET since 0.2.0.
- The README and the methodology counted eight workloads in the demo fleet; it has ten.

## [0.2.0] - 2026-12-10

### Added
- GPU008, model idle for hours at a stretch: a serving workload that had traffic and then no request running on
  any replica for `--idle-stretch` hours (2) or more in a row, while its pods kept their GPUs. Each stretch counts
  as waste less its first 30 minutes, for the delay before scaling down and the start after; the evidence gives
  the stretches' times. A step is idle only when the request counter did not move in it either, read step by step
  by the new signals `vllm_finished` and `sglang_finished`, so a request that came and went between two samples
  of the running gauge is not missed. GPU006 no longer reports idle hours GPU008 counted.
- GPU009, GPU pods unschedulable while GPUs sat free: for pods kube-state-metrics marks unschedulable, the hours
  a node had enough GPUs free (so something other than the GPU count kept the pod off), the hours the fleet had
  enough in all and no node did (the free GPUs were in pieces), and the hours fewer were free than the pod asks
  for, with the fix for the longest. Advice: GPU004 already counts the free GPU-hours. Read by the new signal
  `pod_gpu_unschedulable`.
- Hugging Face Text Generation Inference as a serving engine: requests in the batch and in the queue, requests
  answered, and tokens from its per-request histograms' sums. TGI reports no KV cache use, so GPU005 does not size
  its replicas, and no model name, so its models are listed by workload.
- llama.cpp's server (`llama-server --metrics`) as a serving engine: busy slots, deferred requests and its token
  counters. It counts no requests, so a step it processed a token in, prompt or generated, is a step it worked
  in, and a server that answers only embeddings is not reported as serving no traffic.
- Hugging Face Text Embeddings Inference as a serving engine, for embeddings, rerankers and classifiers on GPUs.
  It has no gauge of requests running, so its load is the requests it answered in each step; GPU002, GPU006 and
  GPU008 read that, and GPU007 judges it on GPU activity alone.
- NVIDIA Triton Inference Server as a serving engine: requests answered and pending, over all the models a pod
  serves. The pod is listed under its one model's name, or as "3 models". A Triton pod that also exports vLLM's
  metrics (the vLLM backend) is read as vLLM.
- Cost per million input tokens for a model that reads tokens and generates none: embeddings, rerankers and
  classifiers. The models table marks the figure `input`, and the JSON report has
  `cost_per_million_input_tokens` and `gpu_hours_per_million_input_tokens`.

- Energy. The summary, and the models, workloads and namespaces tables, give the kilowatt-hours the requested GPUs
  drew, from the power the DCGM exporter reports for each GPU and the pod holding it. The JSON report adds
  `kwh_per_million_tokens` for each model.

- `gpucost diff BEFORE.json AFTER.json` compares two JSON reports of the same fleet: findings that are new,
  resolved and changed, the fleet's waste, cost, activity and energy before and after, and each model's cost per
  million tokens. Output as a table, Markdown or JSON (schema `gpucost.diff/v1`). `--fail-on-new` and
  `--fail-over-increase` exit 3 when waste got worse, for CI.

### Changed
- `gpucost doctor` says whether the DCGM exporter reports power, and names the model servers it did not find on
  one line, not one each.

### Fixed
- `gpucost record --redact` replaces the model names in Triton's `model` label too. (Triton is new in this
  release: no released version wrote them to a redacted snapshot.)
- A pod's power draw, shown in the idle findings, counted a GPU's draw under another pod, or under none, when the
  GPU changed hands in the window.
- A fleet that serves models with a server other than vLLM was shown a collection gap for each vLLM signal it
  does not have. A model server's missing signals are now a blind spot only for a server the fleet runs, and a
  fleet with no model server at all is told so once.
- Metrics that stopped before the window's end were not collected. gpucost asks the server which of its metrics
  exist in the window through the label API, and sent that request as a POST, which Prometheus answers with 405
  Method Not Allowed. Every scan then fell back to asking what exists at the window's end, so a model server
  removed, or a pod deleted, before the scan ended was left out of the report. The label API is now read with
  GET, and a scan that still has to fall back (a server that does not filter label values by matcher) says so as
  a blind spot.

## [0.1.0] - 2026-11-12

The first release: find the GPUs a Kubernetes inference cluster pays for and does not use, and what each model
costs per hour and per million tokens, from the metrics the cluster already exports.

### Added
- `gpucost scan`: collects one window (24 hours by default) from any Prometheus-compatible server, or reads a
  recorded snapshot, and reports the fleet, findings with evidence and fixes, cost per model and per million output
  tokens, cost and waste per workload and per namespace, and blind spots. Output as a terminal table, Markdown, JSON
  (schema `gpucost.report/v1`) or CSV.
- Seven rules, run from the most specific cause to the most general so each GPU-hour is counted as waste once:
  GPU003 engine asleep, GPU002 no traffic, GPU001 idle GPU, GPU005 excess replicas (sized on KV cache use), GPU004
  GPUs no pod requested, and the advice rules GPU006 low duty and GPU007 oversized GPU.
- Sources: kube-state-metrics (requests, owners, allocatable GPUs, node labels), the DCGM exporter before and after
  4.9.0's renaming (activity, memory, power; pod labels as `exported_pod`, `pod` or `pod_name`), vLLM (including the
  renamed KV cache gauge and sleep mode), SGLang, and OpenCost's GPU prices. MIG slices count as their share of a GPU,
  and so do time-sliced or MPS-shared replicas when GPU Feature Discovery's node labels are exported.
- Prices from a CSV file or `--price` flags by GPU model in any spelling, family, instance type or default, then
  OpenCost; gpucost ships no price list and reports unpriced GPUs in GPU-hours.
- `gpucost record` saves a window's raw metrics for offline analysis; `--redact` replaces names with pseudonyms for
  sharing. `gpucost doctor` checks what the cluster exports and says what to fix. `gpucost explain` documents each
  rule.
- Budget gates for CI (`--fail-over-cost`, `--fail-over-gpu-hours`, `--fail-on`, exit 3) and `--step-summary` for
  GitHub Actions job summaries.
- Bearer tokens (file or environment), extra headers for multi-tenant Thanos and Mimir, a custom CA.
- A read-only in-cluster CronJob (no service account token, no RBAC, network policy to Prometheus only) and a
  distroless image.
- A synthetic fleet with known answers, backfilled into Prometheus 3.15.1 and scanned in CI; golden reports in every
  format; fuzz tests; a 1,600-GPU benchmark.
