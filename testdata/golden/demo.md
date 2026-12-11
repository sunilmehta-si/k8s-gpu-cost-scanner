## GPU cost report

1d window ending 2026-11-01 00:00 UTC, from `http://prometheus`.

| | |
|---|---|
| GPU-hours offered / requested | 505.7 / 461.8 (91.3%) |
| GPU activity | 36.7% |
| Cost of requested GPUs | $1,449.96 (100.0% priced) |
| **Recoverable waste** | **$727.41** · 226.3 GPU-hours |
| | at this rate $22,125.34 a month (6,884 GPU-hours over 730 hours) |
| Energy drawn by requested GPUs | 129.3 kWh (power reported for 100.0% of GPU-hours) |
| Idle time in serving pods | 21.0 GPU-hours (advice) |
| Findings | 10 findings (4 high, 3 medium, 1 low, 2 info) |

### Findings

| Severity | Rule | Finding | Target | Waste |
|---|---|---|---|---|
| high | GPU005 | More replicas than the peak load needed | `ml/Deployment/llama-70b` | $385.33 (96.3 GPU-h) |
| high | GPU004 | GPUs no pod requested | `node/gpu-h100-b` | $175.67 (43.9 GPU-h) |
| high | GPU002 | Model served no traffic | `ml/Deployment/legacy-mistral` | $16.86 (24.1 GPU-h) |
| high | GPU001 | GPUs held but never used | `research/Pod/notebook-ana` | $96.33 (24.1 GPU-h) |
| medium | GPU003 | Engine asleep while holding GPUs | `rl/Deployment/policy-server` | $11.78 (16.8 GPU-h) |
| medium | GPU008 | Model idle for hours at a stretch | `support/Deployment/helpdesk-phi4` | $9.10 (13.0 GPU-h) |
| medium | GPU010 | Pod used only some of its GPUs | `batch/Job/distill-bert` | $32.33 (8.1 GPU-h) |
| low | GPU006 | Serving pod busy for a small share of its time | `ml/Deployment/qwen-7b` | 21.0 idle GPU-h |
| info | GPU009 | GPU pods unschedulable while GPUs sat free | `eval/Job/sweep` | advice |
| info | GPU007 | Work much smaller than the GPU | `search/Deployment/embedder` | advice |

<details><summary>GPU005 More replicas than the peak load needed: <code>ml/Deployment/llama-70b</code></summary>

- ran up to 3 replicas of meta-llama/Llama-3.3-70B-Instruct
- the KV cache in use across all replicas peaked at 105.0% of one replica's cache
- at most 2 replicas were needed to keep each under 80.0% KV use, at the busiest step
- no request waited in a queue at any replica

**Fix:** Cap the workload at 2 replicas, or let an autoscaler follow the load: scale on KV cache use or requests in the system, which track an LLM server's capacity, not on CPU. Keep a replica of headroom if the peak in this window was not the busiest you expect.

</details>

<details><summary>GPU004 GPUs no pod requested: <code>node/gpu-h100-b</code></summary>

- offered 192.7 GPU-hours (8 GPUs at most); pods requested 148.7 GPU-hours, 6.2 GPUs on average
- 22.8% of the node's GPU time (43.9 GPU-hours) no pod requested
- the DCGM exporter measured the node's GPUs for 43.9 GPU-hours of that: they averaged 0.0% activity

**Fix:** Let the cluster autoscaler remove the node or shrink its node pool when GPUs sit unrequested, or pack GPU pods onto fewer nodes: KAI Scheduler bin-packs GPUs by default; Volcano needs its binpack plugin weighted for nvidia.com/gpu; the default scheduler needs MostAllocated scoring for it. If pods are pending at the same time, the free GPUs are split across nodes in pieces too small for them.

</details>

<details><summary>GPU002 Model served no traffic: <code>ml/Deployment/legacy-mistral</code></summary>

- held 1 GPU for 24.1 hours of the window
- vLLM (mistralai/Mistral-7B-Instruct-v0.3) finished 0 requests and generated 0 tokens in the window
- GPU activity averaged 0.0%

**Fix:** Scale the model to zero while nothing calls it (KServe minReplicas: 0, a KEDA ScaledObject with minReplicaCount: 0, or Knative), or remove it if nothing should. Check first that clients are not failing to reach it: a broken route also shows as no traffic.

</details>

<details><summary>GPU001 GPUs held but never used: <code>research/Pod/notebook-ana</code></summary>

- held 1 GPU for 24.1 hours of the window
- GPU activity: average 0.0%, 95th percentile 0.0%, peak 0.0% (DCGM, 100.0% of the time measured)
- average power draw 60 W across its GPUs
- GPU memory peaked at 2.0% of capacity: something was loaded, nothing ran on it

**Fix:** Find out why the pod holds GPUs it does not use (a finished job waiting to be cleaned up, a notebook left running, a GPU request on a container that needs none) and release them: delete the pod, set a TTL on finished Jobs, or cull idle notebooks.

</details>

<details><summary>GPU003 Engine asleep while holding GPUs: <code>rl/Deployment/policy-server</code></summary>

- held 1 GPU for 24.1 hours of the window
- vLLM engine for rl/policy-8b was asleep 69.9% of that time (vllm:engine_sleep_state)
- GPU activity averaged 0.0% while the engine slept

**Fix:** Sleep mode releases GPU memory, not the GPU. If the model sleeps this much, scale the pod to zero and back instead, or run the models that take turns sleeping in one pod so they share the GPU.

</details>

<details><summary>GPU008 Model idle for hours at a stretch: <code>support/Deployment/helpdesk-phi4</code></summary>

- vLLM (microsoft/phi-4) had no request running on any replica for 14.0 hours, in 2 stretches of 2.0 hours or more
- idle Oct 31 00:00 to 07:55 UTC (8.0 h), Oct 31 18:00 to Nov 1 00:00 UTC (6.0 h)
- GPU activity averaged 0.0% in those stretches
- counted without the first 30 minutes of each stretch, for the delay before scaling down and the start after

**Fix:** Scale the model to zero while nothing calls it and back when a request comes: KServe or Knative with minReplicas: 0, or a KEDA ScaledObject with minReplicaCount: 0 on the request rate at the gateway, or on a cron trigger when the idle hours are the same every day. The first request after a stretch waits for the model to load, so check that start time is acceptable.

</details>

<details><summary>GPU010 Pod used only some of its GPUs: <code>batch/Job/distill-bert</code></summary>

- held 2 GPUs for 8.1 hours and used 1 of them: GPU 6 stayed under 5.0% activity at the 95th percentile (peak 0.0%)
- the GPU it used averaged 88.5%
- the idle GPU had next to no memory in use: the workload never touched it

**Fix:** Request the GPUs the workload uses, or make it use the ones it has: check the tensor-parallel size or device list a model server was started with, the number of processes a training job launches (one per GPU for DDP), and CUDA_VISIBLE_DEVICES in the container.

</details>

<details><summary>GPU006 Serving pod busy for a small share of its time: <code>ml/Deployment/qwen-7b</code></summary>

- held 1 GPU for 24.1 hours of the window
- vLLM (Qwen/Qwen2.5-7B-Instruct) had a request running in 12.8% of the steps, at most 2 at once
- finished 1075 requests and generated 236444 tokens

**Fix:** If the traffic comes in bursts, scale to zero between them (KServe, KEDA or Knative), weighing the model's cold start against the idle hours. Otherwise share the GPU: run several small models on one GPU, use MIG slices, or route this model's traffic to a pool that serves others.

</details>

<details><summary>GPU009 GPU pods unschedulable while GPUs sat free: <code>eval/Job/sweep</code></summary>

- 1 pod asking for 4 GPUs could be scheduled on no node for 6.1 pod-hours
- for 6.1 of those hours 1 to 3 GPUs were free in the fleet, fewer than the pod asks for

**Fix:** The fleet was short of GPUs for this workload while some sat unrequested. Free the GPUs the other findings name (idle pods, a model nobody calls, replicas beyond the peak) before adding nodes, or let the workload run on fewer GPUs.

</details>

<details><summary>GPU007 Work much smaller than the GPU: <code>search/Deployment/embedder</code></summary>

- GPU activity: average 12.0%, 95th percentile 12.5% over 24.1 hours

**Fix:** Try a MIG slice or a smaller GPU type for this workload, or share the GPU with another workload. Check the model's weights fit first: GPU memory use does not show it, because inference servers reserve most of the memory up front.

</details>

### Models

| Model | Workload | Replicas | GPU-hours | Cost | kWh | Activity | Busy | Output tokens | Per 1M tokens |
|---|---|---|---|---|---|---|---|---|---|
| `meta-llama/Llama-3.3-70B-Instruct` | ml/Deployment/llama-70b | 3.0 (max 3) | 289.0 | $1,156.00 | 99.7 | 47.4% | 100.0% | 36.3M | $31.87 |
| `(unnamed)` | search/Deployment/embedder | 1.0 (max 1) | 24.1 | $16.86 | 3.2 | 12.0% | 100.0% | 15.6M input | $1.08 input |
| `microsoft/phi-4` | support/Deployment/helpdesk-phi4 | 1.0 (max 1) | 24.1 | $16.86 | 4.8 | 22.8% | 41.5% | 2.2M | $7.80 |
| `mistralai/Mistral-7B-Instruct-v0.3` | ml/Deployment/legacy-mistral | 1.0 (max 1) | 24.1 | $16.86 | 1.4 | 0.0% | 0.0% | 0 | no output |
| `rl/policy-8b` | rl/Deployment/policy-server | 1.0 (max 1) | 24.1 | $16.86 | 3.6 | 15.1% | 30.1% | 1.9M | $8.67 |
| `Qwen/Qwen2.5-7B-Instruct` | ml/Deployment/qwen-7b | 1.0 (max 1) | 24.1 | $16.86 | 2.5 | 7.7% | 12.8% | 236.4K | $71.30 |

### Namespaces

| Namespace | Pods | GPU-hours | Cost | kWh | Activity | Waste |
|---|---|---|---|---|---|---|
| ml | 5 | 337.2 | $1,189.72 | 103.7 | 41.2% | 120.4 GPU-h |
| research | 1 | 24.1 | $96.33 | 1.4 | 0.0% | 24.1 GPU-h |
| rl | 1 | 24.1 | $16.86 | 3.6 | 15.1% | 16.8 GPU-h |
| search | 1 | 24.1 | $16.86 | 3.2 | 12.0% | 0.0 GPU-h |
| support | 1 | 24.1 | $16.86 | 4.8 | 22.8% | 13.0 GPU-h |
| batch | 1 | 16.2 | $64.67 | 5.2 | 44.2% | 8.1 GPU-h |
| training | 1 | 12.2 | $48.67 | 7.4 | 92.0% | 0.0 GPU-h |

### GPU models

| GPU | Nodes | GPUs | Offered | Requested | Activity | Cost | Waste |
|---|---|---|---|---|---|---|---|
| h100-80gb | 2 | 16 | 385.3 | 341.4 (88.6%) | 45.5% | $1,541.33 | 172.4 GPU-h |
| l4 | 2 | 5 | 120.4 | 120.4 (100.0%) | 11.5% | $84.29 | 53.9 GPU-h |

### Nodes

| Node | GPU | GPUs | Pods | Offered | Requested | Activity | Cost | Waste |
|---|---|---|---|---|---|---|---|---|
| gpu-h100-b | h100-80gb | 8 | 4 | 192.7 | 148.7 (77.2%) | 43.1% | $770.67 | 76.1 GPU-h |
| gpu-h100-a | h100-80gb | 8 | 2 | 192.7 | 192.7 (100.0%) | 47.4% | $770.67 | 96.3 GPU-h |
| gpu-l4-a | l4 | 4 | 4 | 96.3 | 96.3 (100.0%) | 8.7% | $67.43 | 40.9 GPU-h |
| gpu-l4-b | l4 | 1 | 1 | 24.1 | 24.1 (100.0%) | 22.8% | $16.86 | 13.0 GPU-h |

### GPUs by hour of day (UTC)

```text
hour       00    06    12    18
offered    ████████████████████████  21.0 GPUs on average
requested  ▇▇██████▇▇▇▇▇▇▇▇████████  19.2 GPUs on average
active     ▂▂▂▂▃▃▃▃▃▃▄▄▄▄▄▄▄▄▄▃▃▃▃▂  7.0 GPUs on average
Fewest at work at 01:00: 3.3 active of 18.0 requested. Most at 16:00: 9.9 of 20.0.
```

<sub>gpucost VERSION · thresholds: idle under 5.0% activity at the 95th percentile, replicas sized to 80.0% KV cache use</sub>
