# Metrics reference

<!-- Generated from internal/signals/signals.go by `go test ./internal/signals -update-docs`. Do not edit by hand. -->

Everything gpucost asks Prometheus for. For each signal the first variant whose metrics the server has is used; `gpucost doctor` says which. `$WINDOW` is the window and `$STEP` the step, in seconds. Range signals are sampled at every step of the window; instant signals are read once at its end.

## kube-state-metrics

Which pods held GPUs, for how long, on which node, for which workload. Required.

### `pod_gpu_requests` (range, GPUs or MIG slices)

GPUs (or MIG slices) each running pod requests, by node and resource. Duplicate kube-state-metrics replicas are collapsed before summing the pod's containers.

Needs `kube_pod_container_resource_requests`, `kube_pod_status_phase`:

```promql
sum by (namespace, pod, node, resource) (max by (namespace, pod, container, node, resource) (kube_pod_container_resource_requests{resource=~"nvidia_com_gpu|nvidia_com_mig_.+"})) * on (namespace, pod) group_left () (max by (namespace, pod) (kube_pod_status_phase{phase="Running"}) == 1)
```

### `pod_gpu_unschedulable` (range, GPUs or MIG slices)

GPUs (or MIG slices) requested by pods the scheduler could place on no node. kube-state-metrics exports kube_pod_status_unschedulable only while some pod is unschedulable, so the signal is skipped on a cluster where none was.

Needs `kube_pod_container_resource_requests`, `kube_pod_status_unschedulable`:

```promql
sum by (namespace, pod, resource) (max by (namespace, pod, container, resource) (kube_pod_container_resource_requests{resource=~"nvidia_com_gpu|nvidia_com_mig_.+"})) * on (namespace, pod) group_left () (max by (namespace, pod) (kube_pod_status_unschedulable) == 1)
```

### `pod_ready` (range, 0 or 1)

Whether each pod that requested GPUs is Ready (1) or not (0): whether it passes its readiness checks. A pod that is Running and not Ready keeps its GPUs and is sent no request by a Service.

Variant 1 needs `kube_pod_status_ready`, `kube_pod_container_resource_requests`, `kube_resourceclaim_status_reserved_for`, `kube_resourceclaim_status_allocation_device_info`:

```promql
max by (namespace, pod) (kube_pod_status_ready{condition="true"}) and on (namespace, pod) (max by (namespace, pod) (kube_pod_container_resource_requests{resource=~"nvidia_com_gpu|nvidia_com_mig_.+"}) or (max by (namespace, pod) (label_replace(kube_resourceclaim_status_reserved_for{consumer_resource="pods"}, "pod", "$1", "consumer_name", "(.+)") and on (namespace, resourceclaim) kube_resourceclaim_status_allocation_device_info{driver="gpu.nvidia.com", admin_access!="true"})))
```

Variant 2 needs `kube_pod_status_ready`, `kube_pod_container_resource_requests`:

```promql
max by (namespace, pod) (kube_pod_status_ready{condition="true"}) and on (namespace, pod) (max by (namespace, pod) (kube_pod_container_resource_requests{resource=~"nvidia_com_gpu|nvidia_com_mig_.+"}))
```

### `pod_restarts` (instant, restarts)

How many times the containers of each pod that requested GPUs restarted in the window. Only pods with a restart are returned.

Variant 1 needs `kube_pod_container_status_restarts_total`, `kube_pod_container_resource_requests`, `kube_resourceclaim_status_reserved_for`, `kube_resourceclaim_status_allocation_device_info`:

```promql
(sum by (namespace, pod) (max by (namespace, pod, container) (increase(kube_pod_container_status_restarts_total[$WINDOW]))) > 0.5) and on (namespace, pod) ((max by (namespace, pod) (max_over_time(kube_pod_container_resource_requests{resource=~"nvidia_com_gpu|nvidia_com_mig_.+"}[$WINDOW]))) or (max by (namespace, pod) (label_replace(max_over_time(kube_resourceclaim_status_reserved_for{consumer_resource="pods"}[$WINDOW]), "pod", "$1", "consumer_name", "(.+)") and on (namespace, resourceclaim) max_over_time(kube_resourceclaim_status_allocation_device_info{driver="gpu.nvidia.com", admin_access!="true"}[$WINDOW]))))
```

Variant 2 needs `kube_pod_container_status_restarts_total`, `kube_pod_container_resource_requests`:

```promql
(sum by (namespace, pod) (max by (namespace, pod, container) (increase(kube_pod_container_status_restarts_total[$WINDOW]))) > 0.5) and on (namespace, pod) (max by (namespace, pod) (max_over_time(kube_pod_container_resource_requests{resource=~"nvidia_com_gpu|nvidia_com_mig_.+"}[$WINDOW])))
```

### `pod_last_terminated` (instant)

Why a container of each pod that requested GPUs last terminated, such as OOMKilled or Error. kube-state-metrics marks the metric experimental and exports it only for containers that have terminated, so the signal is skipped on a cluster where none has.

Variant 1 needs `kube_pod_container_status_last_terminated_reason`, `kube_pod_container_resource_requests`, `kube_resourceclaim_status_reserved_for`, `kube_resourceclaim_status_allocation_device_info`:

```promql
max by (namespace, pod, reason) (last_over_time(kube_pod_container_status_last_terminated_reason[$WINDOW]) == 1) and on (namespace, pod) ((max by (namespace, pod) (max_over_time(kube_pod_container_resource_requests{resource=~"nvidia_com_gpu|nvidia_com_mig_.+"}[$WINDOW]))) or (max by (namespace, pod) (label_replace(max_over_time(kube_resourceclaim_status_reserved_for{consumer_resource="pods"}[$WINDOW]), "pod", "$1", "consumer_name", "(.+)") and on (namespace, resourceclaim) max_over_time(kube_resourceclaim_status_allocation_device_info{driver="gpu.nvidia.com", admin_access!="true"}[$WINDOW]))))
```

Variant 2 needs `kube_pod_container_status_last_terminated_reason`, `kube_pod_container_resource_requests`:

```promql
max by (namespace, pod, reason) (last_over_time(kube_pod_container_status_last_terminated_reason[$WINDOW]) == 1) and on (namespace, pod) (max by (namespace, pod) (max_over_time(kube_pod_container_resource_requests{resource=~"nvidia_com_gpu|nvidia_com_mig_.+"}[$WINDOW])))
```

### `node_gpu_allocatable` (range, GPUs or MIG slices)

GPUs (or MIG slices) each node offers to pods.

Needs `kube_node_status_allocatable`:

```promql
max by (node, resource) (kube_node_status_allocatable{resource=~"nvidia_com_gpu|nvidia_com_mig_.+"})
```

### `dra_claim_devices` (range, 1 per device)

The GPUs and MIG devices each ResourceClaim holds, for clusters that hand out GPUs through Dynamic Resource Allocation: one series for each device NVIDIA's DRA driver (gpu.nvidia.com) allocated, with its pool, which that driver names after the node, and its device name; not the devices a claim has administrative access to, which it does not hold. kube-state-metrics exports ResourceClaims from 2.21.0, and only when resourceclaims is added to its --resources.

Needs `kube_resourceclaim_status_allocation_device_info`:

```promql
max by (namespace, resourceclaim, pool, device, share_id) (kube_resourceclaim_status_allocation_device_info{driver="gpu.nvidia.com", admin_access!="true"})
```

### `dra_claim_pods` (range, 1 per pod)

The running pods each ResourceClaim that holds GPUs is reserved for, with the pod's node. A claim reserved for several pods is shared by them. The claim's status names its pods whether the pod refers to the claim or asked for nvidia.com/gpu and had it met through DRA.

Variant 1 needs `kube_resourceclaim_status_reserved_for`, `kube_resourceclaim_status_allocation_device_info`, `kube_pod_status_phase`, `kube_pod_info`:

```promql
(max by (namespace, resourceclaim, pod) (label_replace(kube_resourceclaim_status_reserved_for{consumer_resource="pods"}, "pod", "$1", "consumer_name", "(.+)")) and on (namespace, resourceclaim) kube_resourceclaim_status_allocation_device_info{driver="gpu.nvidia.com", admin_access!="true"} and on (namespace, pod) (max by (namespace, pod) (kube_pod_status_phase{phase="Running"}) == 1)) * on (namespace, pod) group_left (node) max by (namespace, pod, node) (kube_pod_info)
```

Variant 2 needs `kube_resourceclaim_status_reserved_for`, `kube_resourceclaim_status_allocation_device_info`, `kube_pod_status_phase`:

```promql
max by (namespace, resourceclaim, pod) (label_replace(kube_resourceclaim_status_reserved_for{consumer_resource="pods"}, "pod", "$1", "consumer_name", "(.+)")) and on (namespace, resourceclaim) kube_resourceclaim_status_allocation_device_info{driver="gpu.nvidia.com", admin_access!="true"} and on (namespace, pod) (max by (namespace, pod) (kube_pod_status_phase{phase="Running"}) == 1)
```

### `pod_resource_claims` (instant, claims)

The pods that referred to a ResourceClaim in the window, and to how many. kube-state-metrics exports this with its pod metrics, so it is there on a cluster whose ResourceClaims themselves are not exported: the scan then says that it cannot see what those pods hold.

Needs `kube_pod_resourceclaim_info`:

```promql
count by (namespace, pod) (last_over_time(kube_pod_resourceclaim_info[$WINDOW]))
```

### `node_dra_devices` (range, devices)

The devices NVIDIA's DRA driver publishes for each node in its ResourceSlices. With dynamic MIG or passthrough on, the driver publishes more devices than the node has GPUs, so the count is capped at the GPUs the DCGM exporter reports on the node. Needs resourceslices in kube-state-metrics' --resources.

Needs `kube_resourceslice_devices`:

```promql
sum by (node, pool) (max by (resourceslice, node, pool) (kube_resourceslice_devices{driver="gpu.nvidia.com"}))
```

### `pod_owner` (instant)

The controller that owns each pod, seen at any time in the window.

Needs `kube_pod_owner`:

```promql
max by (namespace, pod, owner_kind, owner_name) (last_over_time(kube_pod_owner{owner_is_controller="true"}[$WINDOW]))
```

### `replicaset_owner` (instant)

The Deployment (or other controller) that owns each ReplicaSet, to name a pod's workload.

Needs `kube_replicaset_owner`:

```promql
max by (namespace, replicaset, owner_kind, owner_name) (last_over_time(kube_replicaset_owner[$WINDOW]))
```

### `node_labels` (instant)

Node labels kube-state-metrics is allowed to export: the GPU product and instance type when the DCGM exporter does not name them; GPU Feature Discovery's sharing labels, so a time-sliced GPU's replicas count as shares of one GPU; and the labels GKE, EKS, AKS and Karpenter put on a node for its node pool and for whether it is spot capacity.

Needs `kube_node_labels`:

```promql
max by (node, label_nvidia_com_gpu_product, label_cloud_google_com_gke_accelerator, label_node_kubernetes_io_instance_type, label_karpenter_k8s_aws_instance_gpu_name, label_nvidia_com_gpu_count, label_nvidia_com_gpu_replicas, label_nvidia_com_gpu_sharing_strategy, label_karpenter_sh_nodepool, label_karpenter_sh_capacity_type, label_cloud_google_com_gke_nodepool, label_cloud_google_com_gke_spot, label_cloud_google_com_gke_preemptible, label_cloud_google_com_gke_provisioning, label_eks_amazonaws_com_nodegroup, label_eks_amazonaws_com_capacity_type, label_kubernetes_azure_com_agentpool, label_agentpool, label_kubernetes_azure_com_priority, label_kubernetes_azure_com_scalesetpriority) (last_over_time(kube_node_labels[$WINDOW]))
```

## dcgm-exporter

How busy each GPU was, with NVIDIA's dcgm-exporter and its Kubernetes pod mapping on. Required to find idle GPUs.

### `gpu_activity` (range, ratio 0-1)

How busy each GPU (or MIG instance) is. The graphics-engine activity profiling field when the exporter has it; otherwise the coarser utilization field, which counts any kernel running as busy and so reads higher.

Variant 1 needs `DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO`:

```promql
DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO
```

Variant 2 needs `DCGM_FI_PROF_GR_ENGINE_ACTIVE`:

```promql
DCGM_FI_PROF_GR_ENGINE_ACTIVE
```

Variant 3 needs `DCGM_FI_DEV_GPU_UTIL_RATIO`:

```promql
DCGM_FI_DEV_GPU_UTIL_RATIO
```

Variant 4 needs `DCGM_FI_DEV_GPU_UTIL`:

```promql
DCGM_FI_DEV_GPU_UTIL / 100
```

### `gpu_memory_used_bytes` (range, bytes)

GPU memory in use. Note that vLLM and SGLang reserve most of the memory at start, so this shows the reservation, not the model's need.

Variant 1 needs `DCGM_FI_DEV_FB_USED_BYTES`:

```promql
DCGM_FI_DEV_FB_USED_BYTES
```

Variant 2 needs `DCGM_FI_DEV_FB_USED`:

```promql
DCGM_FI_DEV_FB_USED * 1048576
```

### `gpu_memory_total_bytes` (instant, bytes)

Each GPU's memory capacity.

Variant 1 needs `DCGM_FI_DEV_FB_CAPACITY_BYTES`:

```promql
max_over_time(DCGM_FI_DEV_FB_CAPACITY_BYTES[$WINDOW])
```

Variant 2 needs `DCGM_FI_DEV_FB_USED`, `DCGM_FI_DEV_FB_FREE`:

```promql
max_over_time((DCGM_FI_DEV_FB_USED + DCGM_FI_DEV_FB_FREE)[$WINDOW:$STEP]) * 1048576
```

### `gpu_power_watts` (instant, watts)

Each GPU's average power draw over the window.

Variant 1 needs `DCGM_FI_DEV_BOARD_POWER_WATTS`:

```promql
avg_over_time(DCGM_FI_DEV_BOARD_POWER_WATTS[$WINDOW])
```

Variant 2 needs `DCGM_FI_DEV_POWER_USAGE`:

```promql
avg_over_time(DCGM_FI_DEV_POWER_USAGE[$WINDOW])
```

## vllm

What each vLLM server did. Needed for model costs and the serving rules.

### `vllm_running` (range, requests)

Requests in vLLM's running batch.

Needs `vllm:num_requests_running`:

```promql
vllm:num_requests_running
```

### `vllm_waiting` (range, requests)

Requests waiting in vLLM's queue.

Needs `vllm:num_requests_waiting`:

```promql
vllm:num_requests_waiting
```

### `vllm_kv_usage` (range, ratio 0-1)

Share of vLLM's KV cache in use.

Variant 1 needs `vllm:kv_cache_usage_perc`:

```promql
vllm:kv_cache_usage_perc
```

Variant 2 needs `vllm:gpu_cache_usage_perc`:

```promql
vllm:gpu_cache_usage_perc
```

### `vllm_awake` (range, 0 or 1)

Whether the vLLM engine is awake (1) or in sleep mode (0).

Needs `vllm:engine_sleep_state`:

```promql
vllm:engine_sleep_state{sleep_state="awake"}
```

### `vllm_generation_tokens` (instant, tokens)

Output tokens vLLM generated in the window.

Needs `vllm:generation_tokens_total`:

```promql
increase(vllm:generation_tokens_total[$WINDOW])
```

### `vllm_prompt_tokens` (instant, tokens)

Prompt tokens vLLM processed in the window.

Needs `vllm:prompt_tokens_total`:

```promql
increase(vllm:prompt_tokens_total[$WINDOW])
```

### `vllm_requests` (instant, requests)

Requests vLLM finished in the window, for any reason.

Needs `vllm:request_success_total`:

```promql
sum without (finished_reason) (increase(vllm:request_success_total[$WINDOW]))
```

### `vllm_finished` (range, requests)

Requests vLLM finished in each step. A gauge sampled once a step can miss a request that came and went between two samples; this counter cannot, so a step counts as idle only when both say so.

Needs `vllm:request_success_total`:

```promql
sum without (finished_reason) (increase(vllm:request_success_total[$STEP]))
```

## sglang

What each SGLang server did. Needed for model costs and the serving rules.

### `sglang_running` (range, requests)

Requests SGLang is running.

Needs `sglang:num_running_reqs`:

```promql
sglang:num_running_reqs
```

### `sglang_waiting` (range, requests)

Requests waiting in SGLang's queue.

Needs `sglang:num_queue_reqs`:

```promql
sglang:num_queue_reqs
```

### `sglang_kv_usage` (range, ratio 0-1)

Share of SGLang's token (KV) pool in use.

Needs `sglang:token_usage`:

```promql
sglang:token_usage
```

### `sglang_generation_tokens` (instant, tokens)

Output tokens SGLang generated in the window.

Needs `sglang:generation_tokens_total`:

```promql
sum without (is_streaming) (increase(sglang:generation_tokens_total[$WINDOW]))
```

### `sglang_prompt_tokens` (instant, tokens)

Prompt tokens SGLang processed in the window.

Needs `sglang:prompt_tokens_total`:

```promql
sum without (is_streaming) (increase(sglang:prompt_tokens_total[$WINDOW]))
```

### `sglang_requests` (instant, requests)

Requests SGLang finished in the window.

Needs `sglang:num_requests_total`:

```promql
sum without (is_streaming) (increase(sglang:num_requests_total[$WINDOW]))
```

### `sglang_finished` (range, requests)

Requests SGLang finished in each step.

Needs `sglang:num_requests_total`:

```promql
sum without (is_streaming) (increase(sglang:num_requests_total[$STEP]))
```

## tgi

What each Hugging Face Text Generation Inference server did. It reports no KV cache use, so replicas are not sized for it, and no model name.

### `tgi_running` (range, requests)

Requests in the batch Text Generation Inference is generating for.

Needs `tgi_batch_current_size`:

```promql
tgi_batch_current_size
```

### `tgi_waiting` (range, requests)

Requests waiting in TGI's queue.

Needs `tgi_queue_size`:

```promql
tgi_queue_size
```

### `tgi_finished` (range, requests)

Requests TGI answered in each step.

Needs `tgi_request_success`:

```promql
increase(tgi_request_success[$STEP])
```

### `tgi_generation_tokens` (instant, tokens)

Output tokens TGI generated in the window: the sum of its generated-tokens-per-request histogram.

Needs `tgi_request_generated_tokens_sum`:

```promql
increase(tgi_request_generated_tokens_sum[$WINDOW])
```

### `tgi_prompt_tokens` (instant, tokens)

Prompt tokens TGI processed in the window: the sum of its input-length-per-request histogram.

Needs `tgi_request_input_length_sum`:

```promql
increase(tgi_request_input_length_sum[$WINDOW])
```

### `tgi_requests` (instant, requests)

Requests TGI answered in the window.

Needs `tgi_request_success`:

```promql
increase(tgi_request_success[$WINDOW])
```

## llamacpp

What each llama.cpp server (llama-server --metrics) did. It counts tokens, not requests, and reports no KV cache use and no model name.

### `llamacpp_running` (range, requests)

Requests llama.cpp's server is processing: its busy slots.

Needs `llamacpp:requests_processing`:

```promql
llamacpp:requests_processing
```

### `llamacpp_waiting` (range, requests)

Requests llama.cpp's server deferred because every slot was busy.

Needs `llamacpp:requests_deferred`:

```promql
llamacpp:requests_deferred
```

### `llamacpp_finished` (range, tokens)

Tokens llama.cpp's server processed in each step, prompt and generated. The server counts no requests, so a step in which it processed a token is a step it worked in; prompt tokens count so that a server answering only embeddings is not taken for idle.

Needs `llamacpp:tokens_predicted_total`, `llamacpp:prompt_tokens_total`:

```promql
increase(llamacpp:tokens_predicted_total[$STEP]) + increase(llamacpp:prompt_tokens_total[$STEP])
```

### `llamacpp_generation_tokens` (instant, tokens)

Output tokens llama.cpp's server generated in the window.

Needs `llamacpp:tokens_predicted_total`:

```promql
increase(llamacpp:tokens_predicted_total[$WINDOW])
```

### `llamacpp_prompt_tokens` (instant, tokens)

Prompt tokens llama.cpp's server processed in the window, without those it reused from its cache.

Needs `llamacpp:prompt_tokens_total`:

```promql
increase(llamacpp:prompt_tokens_total[$WINDOW])
```

## tei

What each Hugging Face Text Embeddings Inference server did: embeddings, rerankers and classifiers. It has no gauge of requests running, so its busy steps are those it answered a request in.

### `tei_waiting` (range, inputs)

Inputs waiting in Text Embeddings Inference's queue.

Needs `te_queue_size`:

```promql
te_queue_size
```

### `tei_finished` (range, requests)

Requests TEI answered in each step. TEI has no gauge of requests running, so this is also how gpucost tells the steps it worked in.

Needs `te_request_success`:

```promql
sum without (method) (increase(te_request_success[$STEP]))
```

### `tei_prompt_tokens` (instant, tokens)

Input tokens TEI processed in the window: the sum of its input-length histogram.

Needs `te_request_input_length_sum`:

```promql
increase(te_request_input_length_sum[$WINDOW])
```

### `tei_requests` (instant, requests)

Requests TEI answered in the window, single and batch.

Needs `te_request_success`:

```promql
sum without (method) (increase(te_request_success[$WINDOW]))
```

## triton

What each NVIDIA Triton Inference Server did, over all the models it serves. It counts requests, not tokens, and has no gauge of requests running.

### `triton_waiting` (range, requests)

Requests waiting for a model instance in Triton Inference Server, over all its models.

Needs `nv_inference_pending_request_count`:

```promql
sum without (model, version) (nv_inference_pending_request_count)
```

### `triton_finished` (range, requests)

Requests Triton answered in each step, over all its models. Triton has no gauge of requests running, so this is also how gpucost tells the steps it worked in.

Needs `nv_inference_request_success`:

```promql
sum without (model, version) (increase(nv_inference_request_success[$STEP]))
```

### `triton_requests` (instant, requests)

Requests Triton answered in the window, for each model it serves.

Needs `nv_inference_request_success`:

```promql
sum without (version) (increase(nv_inference_request_success[$WINDOW]))
```

## opencost

GPU prices per node, when you run OpenCost. Optional: prices can come from a file instead.

### `opencost_gpu_hourly` (instant, currency per GPU-hour)

OpenCost's hourly price of one GPU on each node, averaged over the window.

Needs `node_gpu_hourly_cost`:

```promql
avg by (node, instance_type) (avg_over_time(node_gpu_hourly_cost[$WINDOW]))
```
