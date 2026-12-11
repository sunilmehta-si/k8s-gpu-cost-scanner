## gpucost diff

1d window ending 2026-11-01 00:00 UTC → 1d window ending 2026-11-08 00:00 UTC

| | Before → after |
|---|---|
| Recoverable waste | $727.41 → $727.41 ($0.00) · 226.3 → 226.3 GPU-hours (0.0) |
| Requested GPUs | 461.8 → 317.3 GPU-hours (-144.5) · cost $1,449.96 → $951.43 (-$498.52) |
| GPU activity | 36.7% → 38.9% (+2.3 points) |
| Energy | 129.3 → 93.2 kWh (-36.1) |
| Findings | 1 new · 4 resolved · 1 changed · 5 unchanged |

### New

| Severity | Rule | Finding | Target | Waste |
|---|---|---|---|---|
| high | GPU004 | GPUs no pod requested | `node/gpu-l4-a` | $16.86 (24.1 GPU-h) |

### Resolved

| Severity | Rule | Finding | Target | Waste |
|---|---|---|---|---|
| high | GPU005 | More replicas than the peak load needed | `ml/Deployment/llama-70b` | $385.33 (96.3 GPU-h) |
| high | GPU002 | Model served no traffic | `ml/Deployment/legacy-mistral` | $16.86 (24.1 GPU-h) |
| high | GPU001 | GPUs held but never used | `research/Pod/notebook-ana` | $96.33 (24.1 GPU-h) |
| info | GPU009 | GPU pods unschedulable while GPUs sat free | `eval/Job/sweep` | advice |

### Changed

| Severity | Rule | Finding | Target | Before → after |
|---|---|---|---|---|
| high | GPU004 | GPUs no pod requested | `node/gpu-h100-b` | 43.9 → 164.3 GPU-hours (+120.4) · +$481.67 |

### Models

| Model | Workload | GPU-hours | Cost | Per 1M tokens |
|---|---|---|---|---|
| `meta-llama/Llama-3.3-70B-Instruct` | ml/Deployment/llama-70b | 289.0 → 192.7 | $1,156.00 → $770.67 | $31.87 → $21.23 |
| `(unnamed)` | search/Deployment/embedder | 24.1 → 24.1 | $16.86 → $16.86 | $1.08 → $1.08 input |
| `microsoft/phi-4` | support/Deployment/helpdesk-phi4 | 24.1 → 24.1 | $16.86 → $16.86 | $7.80 → $7.80 |
| `rl/policy-8b` | rl/Deployment/policy-server | 24.1 → 24.1 | $16.86 → $16.86 | $8.67 → $8.67 |
| `Qwen/Qwen2.5-7B-Instruct` | ml/Deployment/qwen-7b | 24.1 → 24.1 | $16.86 → $16.86 | $71.30 → $71.30 |
| `mistralai/Mistral-7B-Instruct-v0.3` | ml/Deployment/legacy-mistral | 24.1 (gone) | $16.86 | n/a |

