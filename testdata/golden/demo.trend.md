## gpucost trend

2 reports · 2026-11-01 to 2026-11-08, from `http://prometheus`.

| | First → latest |
|---|---|
| Waste a day | 226.3 → 226.3 GPU-hours (0.0) · $727.41 → $727.41 ($0.00) |
| Wasted | 44.8% → 44.8% of the GPU-hours offered |

| Window ending | Length | Requested GPU-hours | Activity | Cost | Waste GPU-hours | Waste | Wasted | Findings |
|---|---|---|---|---|---|---|---|---|
| 2026-11-01 00:00 | 1d | 461.8 | 36.7% | $1,449.96 | 226.3 | $727.41 | 44.8% | 7 |
| 2026-11-08 00:00 | 1d | 317.3 | 38.9% | $951.43 | 226.3 | $727.41 | 44.8% | 5 |

### Waste by rule, GPU-hours a day

| Rule | What | First | Latest | Change |
|---|---|---|---|---|
| GPU004 | GPUs no pod requested | 43.9 | 188.4 | +144.5 |
| GPU003 | Engine asleep while holding GPUs | 16.8 | 16.8 | 0.0 |
| GPU008 | Model idle for hours at a stretch | 13.0 | 13.0 | 0.0 |
| GPU010 | Pod used only some of its GPUs | 8.1 | 8.1 | 0.0 |
| GPU005 | More replicas than the peak load needed | 96.3 | 0.0 | -96.3 |
| GPU001 | GPUs held but never used | 24.1 | 0.0 | -24.1 |
| GPU002 | Model served no traffic | 24.1 | 0.0 | -24.1 |

### Standing findings

5 in the latest report, 4 of them in every report.

| Severity | Rule | Finding | Target | Standing |
|---|---|---|---|---|
| high | GPU004 | GPUs no pod requested | `node/gpu-h100-b` | 2 reports, since 2026-11-01 · 164.3 GPU-hours now · 208.2 in all ($833.00) |
| medium | GPU003 | Engine asleep while holding GPUs | `rl/Deployment/policy-server` | 2 reports, since 2026-11-01 · 16.8 GPU-hours now · 33.7 in all ($23.57) |
| medium | GPU008 | Model idle for hours at a stretch | `support/Deployment/helpdesk-phi4` | 2 reports, since 2026-11-01 · 13.0 GPU-hours now · 26.0 in all ($18.20) |
| medium | GPU010 | Pod used only some of its GPUs | `batch/Job/distill-bert` | 2 reports, since 2026-11-01 · 8.1 GPU-hours now · 16.2 in all ($64.67) |
| high | GPU004 | GPUs no pod requested | `node/gpu-l4-a` | 1 report, since 2026-11-08 · 24.1 GPU-hours now ($16.86) |

Resolved since the first report: 3 findings, 144.5 GPU-hours a day then.
