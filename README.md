<p align="center">
  <img src="assets/logo.svg" alt="runqy logo" width="80" height="80">
</p>

<h1 align="center">runqy</h1>

<p align="center">
  <strong>Open-source task queue for AI workloads. Deploy workers anywhere, from your laptop to the cloud.</strong>
</p>

<p align="center">
  <a href="https://github.com/Publikey/runqy/stargazers"><img src="https://img.shields.io/github/stars/Publikey/runqy?style=flat&logo=github" alt="GitHub Stars"></a>
  <a href="https://github.com/Publikey/runqy/blob/main/LICENSE"><img src="https://img.shields.io/github/license/Publikey/runqy" alt="License"></a>
  <a href="https://golang.org/"><img src="https://img.shields.io/badge/Go-1.21+-00ADD8?style=flat&logo=go" alt="Go Version"></a>
  <a href="https://github.com/Publikey/runqy-python"><img src="https://img.shields.io/badge/Python_SDK-Available-3776AB?style=flat&logo=python" alt="Python SDK"></a>
  <a href="https://github.com/Publikey/runqy/actions"><img src="https://img.shields.io/github/actions/workflow/status/Publikey/runqy/release.yml" alt="Build Status"></a>
</p>

<p align="center">
  <a href="https://runqy.com/docs/"><strong>Documentation</strong></a> · 
  <a href="https://runqy.com"><strong>Website</strong></a> · 
  <a href="#examples">Examples</a> · 
  <a href="CONTRIBUTING.md">Contributing</a>
</p>

---

<p align="center">
  <img src="assets/demo.gif" alt="Runqy demo — from zero to task result in 90 seconds" width="800">
</p>

---

## Why Runqy?

🌍 **Workers run anywhere** — Your laptop, on-prem servers, AWS, Azure, Runpod, any machine with an internet connection. [Learn more →](https://runqy.com/docs/worker/)  
🚀 **Zero-touch deployment** — Workers pull code from Git, install dependencies, and start processing automatically. No manual setup. [Learn more →](https://runqy.com/docs/worker/deployment/)  
📄 **Simple YAML config** — Define a queue in a few lines. One YAML file, one queue. [Learn more →](https://runqy.com/docs/server/configuration/#queue-worker-definitions-yaml)  
🔐 **Built-in secrets** — Pass secrets to workers via encrypted env vars. [Learn more →](https://runqy.com/docs/server/configuration/#configuration-methods)  
🐍 **Go server + Python SDK** — Robust Go server, familiar Python developer experience. [Learn more →](https://runqy.com/docs/python-sdk/)  
📊 **Web monitoring UI** — Real-time dashboard with Prometheus metrics. [Learn more →](https://runqy.com/docs/guides/monitoring/)  

### Feature Comparison

| Feature | Runqy | Celery | Temporal | Modal | BullMQ | Inngest |
|---------|-------|--------|----------|-------|--------|---------|
| **Self-hosted** | ✅ | ✅ | ✅ | ❌ | ✅ | ❌ |
| **Workers anywhere** | ✅ | ❌ | ❌ | ❌ | ❌ | ❌ |
| **Auto-deploy from Git** | ✅ | ❌ | ❌ | ✅ | ❌ | ❌ |
| **Deployment YAML** | ✅ | ❌ | ❌ | ✅ | ❌ | ❌ |
| **Built-in secrets** | ✅ | ❌ | ❌ | ✅ | ❌ | ❌ |
| **Monitoring UI** | ✅ | ❌ | ✅ | ✅ | ✅ | ✅ |

---

## Quick Start

Get Runqy running in under 60 seconds:

```bash
# 1. Start the stack
curl -O https://raw.githubusercontent.com/Publikey/runqy/main/docker-compose.quickstart.yml
docker-compose -f docker-compose.quickstart.yml up -d

# 2. Enqueue a task
pip install runqy-python
python -c "
from runqy_python import RunqyClient
client = RunqyClient('http://localhost:3000', api_key='dev-api-key')
task = client.enqueue('quickstart-oneshot', {'message': 'Hello World!'})
print(f'Task ID: {task.task_id}')
"

# 3. Check results
open http://localhost:3000/monitoring/
```

See the [Quickstart Guide](https://runqy.com/docs/getting-started/quickstart/) for the full walkthrough.

## Define a Queue

A queue is a simple YAML file:

```yaml
queues:
  image-resize:
    priority: 5
    deployment:
      # Worker code: https://github.com/acme/image-worker
      git_url: "https://github.com/acme/image-worker.git"
      branch: "main"
      startup_cmd: "python main.py"
      mode: "one_shot"
```

Deploy it:

```bash
runqy config create -f queue.yaml
```

See the [Queue Configuration Reference](https://runqy.com/docs/server/configuration/#queue-worker-definitions-yaml) for all options.

## Write a Task

```python
from runqy import task, load

@load
def setup():
    """Load models once when worker starts"""
    import torch
    return torch.load('my_model.pt')

@task
def process_image(image_url: str, model) -> dict:
    """Runs on every task execution"""
    result = model.predict(image_url)
    return {"prediction": result, "confidence": 0.95}
```

See the [Python SDK Reference](https://runqy.com/docs/python-sdk/) for the full API.

## Enqueue Tasks

Three ways to enqueue:

```bash
# CLI
runqy task enqueue -q image-resize -p '{"image":"img001.jpg","size":256}'

# REST API
curl -s POST localhost:3000/queue/add \
  -H "X-API-Key: dev-api-key" \
  -d '{"queue":"image-resize","data":{"image":"img002.jpg"}}'

# Python SDK
from runqy_python import RunqyClient
client = RunqyClient('http://localhost:3000', api_key='dev-api-key')
task = client.enqueue('image-resize', {'image': 'img003.jpg'})
```

See the [API Reference](https://runqy.com/docs/server/api/) for all endpoints.

### Queue position and estimated wait

While a task is pending, `GET /queue/{id}` (and the response of `POST /queue/add`, `runqy task get`, the dashboard task page and the Python SDK) returns a `queue_position` object:

```json
"queue_position": {
  "position": 2,
  "queue_pending": 2,
  "estimated_tasks_ahead": 5,
  "estimated_wait_seconds": 20,
  "estimated_run_seconds": 4,
  "estimated_total_seconds": 24,
  "estimated_start_at": "2026-12-01T09:48:11Z",
  "estimated_completion_at": "2026-12-01T09:48:15Z",
  "workers": 1,
  "slots": 2
}
```

- `position` and `queue_pending` are **exact**: the task's rank in its own sub-queue (1 = next one).
- Everything prefixed with `estimated_` is an **estimate**. Workers share their slots between sub-queues by priority, so tasks of other queues (higher priorities, strict parents, weighted draws) may be picked first. The server simulates how the live workers will empty the queues they serve, using the current pending counts, the workers' concurrency and in-flight tasks, and the mean run time of each sub-queue's recent tasks. `estimated_tasks_ahead` counts every task expected to be picked before this one; `estimated_wait_seconds` is the time before a worker picks it and `estimated_total_seconds` adds its own run time.
- Tasks that arrive later in a higher-priority queue are not predicted, so the estimate can grow. Scale-ups by the autoscaler are not predicted either.
- When there is no estimate the fields are `null` and `reason` says why: `queue_paused`, `no_workers` (no live worker serves the sub-queue) or `no_duration_data` (no task of these queues has completed yet; run times are recorded by runqy-worker releases that include this feature).

### Task timings

`GET /queue/{id}` also returns a `timings` object (shown by `runqy task get`, the dashboard task page and Tasks list, and the Python SDK):

```json
"timings": {
  "enqueued_at": "2026-12-01T10:24:01.666Z",
  "first_started_at": "2026-12-01T10:24:05.474Z",
  "started_at": "2026-12-01T10:24:05.474Z",
  "finished_at": "2026-12-01T10:24:06.976Z",
  "pending_seconds": 3.805,
  "run_seconds": 1.5,
  "last_run_seconds": 1.5,
  "total_seconds": 5.31
}
```

- `enqueued_at`: when the server accepted the task. `started_at`: start of the latest attempt (`first_started_at` differs only after a retry). `finished_at`: when it completed or failed for good.
- `pending_seconds`: time spent waiting for a worker; `run_seconds`: time spent running. Both add up all attempts; `last_run_seconds` is the latest attempt alone.
- `total_seconds`: from `enqueued_at` to `finished_at`. With retries it also includes the delays between attempts, so it can exceed pending + run.
- While the task is not finished, the duration of its current step and the total are measured up to the request.
- A value that was not recorded is left out: tasks enqueued before this version have no `enqueued_at`, and the start, run and end values need a runqy-worker release that records them. They are kept as long as the task itself (`ttl_completed` / `ttl_archived`), and not at all for queues with `redis_storage: false`.

---

## Examples

Explore real-world use cases:

- **[quickstart-oneshot](examples/quickstart-oneshot/)** — Simple task execution
- **[quickstart-longrunning](examples/quickstart-longrunning/)** — Long-running worker processes
- **[data-pipeline](examples/data-pipeline/)** — Multi-step data processing (API calls, ETL)
- **[webhook-processor](examples/webhook-processor/)** — Event-driven webhook handling (Stripe, GitHub)
- **[scheduled-tasks](examples/scheduled-tasks/)** — Cron-like healthchecks, reports, and cleanup
- **[multi-queue](examples/multi-queue/)** — Priority-based routing (critical, standard, bulk)
- **[gpu-inference](examples/gpu-inference/)** — GPU-accelerated image generation with Stable Diffusion
- **[star-runqy](examples/star-runqy/)** — Vault secrets management tutorial

---

## Installation

### Quick Install

**Linux/macOS:**
```bash
curl -fsSL https://raw.githubusercontent.com/publikey/runqy/main/install.sh | sh
```

**Windows (PowerShell):**
```powershell
iwr https://raw.githubusercontent.com/publikey/runqy/main/install.ps1 -useb | iex
```

### Docker

```bash
docker pull ghcr.io/publikey/runqy:latest
```

### From Source

```bash
git clone https://github.com/Publikey/runqy.git
cd runqy
go build -o runqy ./app
```

See the [Installation Guide](https://runqy.com/docs/getting-started/quickstart/) for detailed instructions.

## Requirements

- Redis + PostgreSQL

## Server Configuration

Configure the server via environment variables:

```bash
export REDIS_HOST=localhost:6379
export RUNQY_API_KEY=your-secret-key
```

See the [Configuration Reference](https://runqy.com/docs/server/configuration/?h=redis_host#1-environment-variables-envsecret-file) for all options.

## CLI Reference

Manage your deployment locally or remotely:

```bash
runqy queue list                    # List all queues
runqy config create -f queue.yaml   # Deploy a queue

runqy task enqueue -q myqueue -p '{"key":"value"}'  # Enqueue task
runqy task list myqueue                              # List tasks
runqy task get myqueue <task_id>                     # Get task result

runqy worker list                   # List active workers
```

See the [CLI Reference](https://runqy.com/docs/server/cli/) for all commands.

## Monitoring

Access the built-in web dashboard at `/monitoring`:

<p align="center">
  <img src="docs/images/monitoring-dashboard.png" alt="Runqy Dashboard" width="700">
</p>

<details>
<summary>📊 More screenshots</summary>

**Queue Overview** — Status, pending/active/completed counts, latency per queue:

<p align="center">
  <img src="docs/images/monitoring-queues.png" alt="Runqy Queues" width="700">
</p>

**Workers** — CPU/RAM usage, assigned queues, heartbeat status:

<p align="center">
  <img src="docs/images/monitoring-workers.png" alt="Runqy Workers" width="700">
</p>

</details>

Runqy also exposes Prometheus metrics at `/metrics`. See the [Monitoring Guide](https://runqy.com/docs/guides/monitoring/) for Grafana dashboards and alerting.

## Architecture

Tasks flow from clients → runqy server → queues → workers running anywhere. Workers are stateless and pull code from Git on startup.

<p align="center">
  <img src="assets/architecture.png" alt="runqy architecture" width="700">
</p>

**Zero-touch Deployment:** Workers connect to the server, pull your code from Git, install dependencies, and start processing — no manual setup required.

<p align="center">
  <img src="assets/code_pull.png" alt="zero-touch deployment" width="700">
</p>

## Links

- 📖 **[Documentation](https://runqy.com/docs/)** — Complete guides and API reference
- 🌐 **[Website](https://runqy.com)** — Project homepage  
- 🐍 **[Python SDK](https://github.com/Publikey/runqy-python)** — Client library
- 🔧 **[Worker Runtime](https://github.com/Publikey/runqy-worker)** — Task processor
- 🤝 **[Contributing](CONTRIBUTING.md)** — How to contribute
- 📄 **[License](LICENSE)** — MIT License

---

<p align="center">
  <strong>Your workers, your machines, your rules.</strong><br>
  Built on <a href="https://github.com/hibiken/asynq">asynq</a> • Made with ❤️ for AI developers
</p>
