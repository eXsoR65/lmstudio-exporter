# lmstudio-exporter

A small Prometheus exporter for LM Studio / llmster. It runs alongside LM
Studio, reads machine-readable state from the `lms` CLI, and exposes metrics for
Prometheus without proxying inference traffic.

## What it collects

State is polled from:

- `lms daemon status --json` — daemon availability and PID.
- `lms ps --json` — loaded models, generation state, queue depth, and other
  model settings when LM Studio reports them.

Inference statistics are streamed from:

```text
lms log stream --source model --filter output --stats --json
```

The exporter extracts numerical statistics and intentionally does **not**
persist or expose prompts, responses, tool arguments, or request IDs.

## Platform status

| Platform | Status | Notes |
| --- | --- | --- |
| macOS Apple Silicon (arm64) | **Tested** | Validated with LM Studio/llmster and a real MLX inference workload. |
| macOS Intel (amd64) | Expected to work | Not currently tested. |
| Linux amd64 | Expected to work | Not currently tested. |
| Linux arm64 | Expected to work | Not currently tested. |

The exporter is written in portable Go and does not intentionally depend on
macOS-specific APIs. Linux support is therefore expected, provided the installed
LM Studio/llmster release exposes the same `lms` CLI commands and JSON fields.
However, Linux has **not yet been validated on real hardware**, so it should not
be considered a tested platform for this release.

Linux users who try the exporter are encouraged to report successful setups or
compatibility issues.

## Requirements

- LM Studio/llmster with the `lms` CLI installed.
- Go 1.23+ to build from source.
- LM Studio with JSON log streaming and prediction statistics support. LM
  Studio introduced log-stream JSON/stats in 0.3.26 and model generation/queue
  status in `lms ps --json` in 0.3.27.

## Build

```sh
git clone https://github.com/eXsoR65/lmstudio-exporter.git
cd lmstudio-exporter
make check
make build
```

The binary is written to `bin/lmstudio-exporter`.

## Run

Start LM Studio/llmster first, then run:

```sh
./bin/lmstudio-exporter --lms.path="$HOME/.lmstudio/bin/lms"
```

By default the exporter listens on `:9103` (all interfaces). To expose it
only on the interface Prometheus scrapes, bind to that address:

```sh
./bin/lmstudio-exporter \
  --lms.path="$HOME/.lmstudio/bin/lms" \
  --web.listen-address=192.168.1.20:9103
```

The exporter never talks to LM Studio's HTTP API (127.0.0.1:1234 by
default) and does not change where it listens. It serves exactly three
read-only endpoints; every other path returns 404 and `/metrics` answers
only `GET` and `HEAD`:

| Path | Purpose |
| --- | --- |
| `/metrics` | Prometheus metrics (path set by `--web.telemetry-path`). |
| `/healthz` | 200 while the exporter process is serving. |
| `/readyz` | 200 only after a successful poll reports llmster running, else 503. |

There is no authentication or TLS: allow TCP/9103 only from the
Prometheus host. On macOS the Application Firewall may ask whether
`lmstudio-exporter` may accept incoming connections the first time it
binds to a LAN address.

## Command-line options

| Flag | Default | Meaning |
| --- | --- | --- |
| `--web.listen-address` | `:9103` | Address to listen on. Use `IP:port` to bind one interface. |
| `--web.telemetry-path` | `/metrics` | Path for the metrics endpoint. Must start with `/`. |
| `--lms.path` | `lms` | Path to the `lms` CLI. Use an absolute path under launchd, which has no shell `PATH`. |
| `--lms.poll-interval` | `5s` | How often `lms daemon status` and `lms ps` run. Minimum `1s`. |
| `--lms.command-timeout` | `4s` | Kill a polling `lms` call after this long. |
| `--lms.disable-log-stream` | `false` | Skip `lms log stream`: state metrics only, no inference metrics. |
| `--log.level` | `info` | `debug`, `info`, `warn` or `error`. |
| `--log.format` | `text` | `text` or `json`. Logs go to stderr. |
| `--version` | | Print version and exit. |

## Metrics

Labels:

- `model`: the LM Studio model identifier (`qwen/qwen4-35b-a3b`, or
  `qwen/qwen4-35b-a3b:2` for a second loaded instance).
- `type`: model type from `lms ps` (`llm`, `embedding`).
- `remote`: `"true"` for a model served by another machine through LM Link
  (non-null `deviceIdentifier` in `lms ps`), else `"false"`.
- `stop_reason`: LM Studio's `stopReason` (`eosFound`, `toolCalls`,
  `maxPredictedTokensReached`, `userStopped`, ...). New values pass through
  as LM Studio adds them; a missing value is `unknown`, and one that is not
  a short identifier (letters, digits, `_`, `-`, `.`; at most 48 characters)
  is `other`.
- `reason`: parse-error class, one of `malformed`, `missing_stats`,
  `too_long`.

No label ever holds request IDs, prompt text or reply text.

### Daemon and model state (from `lms ps` / `lms daemon status`)

| Metric | Type | Labels | Notes |
| --- | --- | --- | --- |
| `lmstudio_up` | gauge | | 1 when llmster reports `running`. |
| `lmstudio_daemon_pid` | gauge | | 0 when unavailable. |
| `lmstudio_loaded_models` | gauge | | Includes LM Link remote models. |
| `lmstudio_model_loaded` | gauge | `model`, `type`, `remote` | Always 1; the series exists while the model is loaded. |
| `lmstudio_model_generating` | gauge | `model`, `type`, `remote` | 1 while `status` is `generating`. |
| `lmstudio_model_queue_depth` | gauge | `model`, `type`, `remote` | `queued` requests. |
| `lmstudio_model_context_length_tokens` | gauge | `model`, `type`, `remote` | Loaded context length (`contextLength`, not `maxContextLength`). |
| `lmstudio_model_parallelism` | gauge | `model`, `type`, `remote` | `parallel` slots. |
| `lmstudio_model_size_bytes` | gauge | `model`, `type`, `remote` | |

When a poll shows a model is gone, its state series disappear rather
than keep their last values. If `lms ps` fails while llmster is running,
the previous model set is kept and `lmstudio_exporter_poll_success` drops to 0.

### Inference (from `lms log stream`)

| Metric | Type | Labels | Notes |
| --- | --- | --- | --- |
| `lmstudio_requests_total` | counter | `model`, `stop_reason` | One per completed prediction. |
| `lmstudio_input_tokens_total` | counter | `model` | Sum of `promptTokensCount`. |
| `lmstudio_output_tokens_total` | counter | `model` | Sum of `predictedTokensCount`. |
| `lmstudio_accepted_draft_tokens_total` | counter | `model` | Can be absent (see below). |
| `lmstudio_tokens_per_second` | histogram | `model` | Buckets 2.5 to 200 tok/s. |
| `lmstudio_time_to_first_token_seconds` | histogram | `model` | Includes prompt processing. Buckets 0.05 to 120 s. |
| `lmstudio_generation_seconds` | histogram | `model` | `totalTimeSec`. Buckets 0.5 to 600 s. |
| `lmstudio_prompt_tokens` | histogram | `model` | Prompt size per request. Buckets 128 to 256Ki, powers of 2. |
| `lmstudio_context_utilization_ratio` | histogram | `model` | KV-cache pressure *approximation*, see below. |

Inference series keep their values after a model unloads, so counters
stay monotonic. They start from zero when the exporter restarts, which
`rate()` and `increase()` handle as a counter reset.

With log-stream collection enabled, when `lms ps` first reports a local
model of type `llm` (case-insensitive), its inference counters and histograms
appear at 0, with `lmstudio_requests_total` at 0 for `eosFound`,
`maxPredictedTokensReached`, `toolCalls` and
`userStopped`. This matters because Prometheus counts an increase only
between two samples: a series first scraped at 1 would lose that request
from `rate()` and `increase()`, which is a large error on a lightly used
local model. Some first requests still go uncounted:

- a request that completes before the first scrape after the model loads,
  for example one that triggered a just-in-time load;
- the first occurrence of any other stop reason;
- the first request of an embedding or LM Link model, or of a model whose
  type `lms ps` does not report. These get no series at load, because the
  log stream reports only this machine's LLM predictions.

`lmstudio_context_utilization_ratio` observes, per request,
`(promptTokensCount + predictedTokensCount) / contextLength` of the local
loaded model. It only approximates KV-cache pressure. It is not a
measurement of KV-cache memory. It sees one request at a time, while up to
`parallel` concurrent requests share the window. It is not observed when
the model's context length is unknown, so its count stays at 0.

### Exporter health

| Metric | Type | Labels | Notes |
| --- | --- | --- | --- |
| `lmstudio_exporter_build_info` | gauge | `version`, `commit`, `build_date` | Always 1. |
| `lmstudio_exporter_poll_success` | gauge | | 0 when the last `lms` poll failed or timed out. |
| `lmstudio_exporter_last_poll_timestamp_seconds` | gauge | | Last poll attempt. |
| `lmstudio_exporter_log_stream_enabled` | gauge | | 0 with `--lms.disable-log-stream`. |
| `lmstudio_exporter_log_stream_up` | gauge | | 1 while the `lms log stream` child is running. |
| `lmstudio_exporter_log_events_total` | counter | | Non-empty lines read from the stream. |
| `lmstudio_exporter_log_parse_errors_total` | counter | `reason` | All three reasons are exported from start-up, at 0. |

Parse-error reasons: `malformed` means a line that is not one JSON object
of the expected shape. `missing_stats` means an `llm.prediction.output`
event without `stats`, which signals LM Studio schema drift. `too_long`
means a line over 32 MiB, which is drained and skipped; the stream keeps
running.

### Metrics that can be absent

| Metric | Absent when | Why |
| --- | --- | --- |
| `lmstudio_accepted_draft_tokens_total` | No draft model is loaded | LM Studio reports `acceptedDraftTokensCount` only during speculative decoding. A constant 0 would read as "drafts are all rejected". |
| Inference histograms and counters for a model | Log-stream collection is disabled, or the model is not a local `llm` in `lms ps` and has completed no request since the exporter started | With collection enabled, local LLMs get series at 0 on load (see above); other models' series are created by their first event. |
| `lmstudio_model_context_length_tokens`, `_parallelism`, `_size_bytes` | `lms ps` omits the field or reports 0 | |

Not exported at all: reasoning-token counts and per-request model-load
time. LM Studio 0.4.x does not include them in log-stream `stats`. Even for
a thinking model whose `/v1` response reports
`completion_tokens_details.reasoning_tokens`, the stream has no such field,
and a metric that could only ever be 0 would mislead.

## Prometheus

The exporter runs on the Mac; Prometheus scrapes it over the LAN:

```yaml
scrape_configs:
  - job_name: lmstudio
    scrape_interval: 15s
    scrape_timeout: 5s
    static_configs:
      - targets:
          - mac-studio.lan:9103
        labels:
          host: mac-studio
```

A scrape reads an in-memory snapshot and never runs `lms`, so it answers
in milliseconds even when LM Studio is hung. Example alerts are in
[`examples/alerts.yml`](examples/alerts.yml).

Example queries:

```promql
# p95 time to first token per model, last 15 minutes
histogram_quantile(0.95, sum by (model, le) (rate(lmstudio_time_to_first_token_seconds_bucket[15m])))

# Requests cut off by the token limit, as a share of all requests
sum by (model) (rate(lmstudio_requests_total{stop_reason="maxPredictedTokensReached"}[1h]))
  / sum by (model) (rate(lmstudio_requests_total[1h]))
```

## Grafana

[`examples/grafana-dashboard.json`](examples/grafana-dashboard.json) is a
dashboard for Grafana 10 or later. Import it from **Dashboards → New →
Import**, or provision it from a file. It has these rows:

- **Overview**: daemon, poll and log-stream status, loaded and generating
  models, queue, and requests and output tokens in the selected range.
- **Activity**: which models are generating over time, requests by stop
  reason, and queue depth.
- **Throughput**: token volume, generation speed (p50 and p10), stop-reason
  share, requests per model, and draft acceptance.
- **Latency**: time to first token and total generation time (p50 and
  p95), and heatmaps of TTFT and generation speed.
- **Prompts and context**: prompt size, context utilization, and a table
  of loaded models.
- **Exporter health**: status history, poll age, version, parse errors
  and log-stream events.

The `datasource`, `job`, `instance` and `model` variables at the top choose
the Prometheus data source and filter every panel. The `model` list includes
loaded models and models that only have inference counters in range. An
annotation marks each llmster PID change, which is a daemon restart.

With `--lms.disable-log-stream`, the Log stream tile shows **Disabled** and
the inference panels stay empty, which is expected.

## macOS launchd

The exporter needs the local `lms` CLI and the user's LM Studio daemon, so
it runs as a per-user LaunchAgent, not in Docker and not as a system
daemon. The template is
[`packaging/launchd/io.github.exsor65.lmstudio-exporter.plist.example`](packaging/launchd/io.github.exsor65.lmstudio-exporter.plist.example).
It expects the binary at `~/bin/lmstudio-exporter` and `lms` at
`~/.lmstudio/bin/lms`, and logs to `~/Library/Logs/lmstudio-exporter.log`.
launchd does not expand `~`, so the install step renders absolute paths.

Install:

```sh
make build
mkdir -p ~/bin ~/Library/LaunchAgents ~/Library/Logs
install -m 0755 bin/lmstudio-exporter ~/bin/lmstudio-exporter
sed "s|__HOME__|$HOME|g" \
  packaging/launchd/io.github.exsor65.lmstudio-exporter.plist.example \
  > ~/Library/LaunchAgents/io.github.exsor65.lmstudio-exporter.plist
plutil -lint ~/Library/LaunchAgents/io.github.exsor65.lmstudio-exporter.plist
launchctl bootstrap "gui/$(id -u)" ~/Library/LaunchAgents/io.github.exsor65.lmstudio-exporter.plist
```

Check it:

```sh
launchctl print "gui/$(id -u)/io.github.exsor65.lmstudio-exporter" | grep -E 'state|pid'
curl -fsS http://127.0.0.1:9103/readyz
tail ~/Library/Logs/lmstudio-exporter.log
```

To change flags (such as `--web.listen-address`), edit the installed
plist, then `bootout` and `bootstrap` it again. After replacing the binary,
restart it:

```sh
launchctl kickstart -k "gui/$(id -u)/io.github.exsor65.lmstudio-exporter"
```

Uninstall:

```sh
launchctl bootout "gui/$(id -u)/io.github.exsor65.lmstudio-exporter"
rm ~/Library/LaunchAgents/io.github.exsor65.lmstudio-exporter.plist
rm ~/bin/lmstudio-exporter
rm ~/Library/Logs/lmstudio-exporter.log
```

On `bootout` or logout, launchd sends SIGTERM. The exporter stops serving,
kills and reaps its `lms log stream` child, and exits within about 10
seconds, inside the plist's 20-second `ExitTimeOut`.

## Privacy

`lms log stream --filter output` still includes each full reply, and
without the filter it includes the whole rendered prompt. The exporter:

- decodes each line into a struct that has no field for reply or prompt
  text, so that text is never copied into a Go value;
- zeroes its line buffer after each line;
- never logs a line, never wraps a line or a JSON decoder error (which can
  quote input) into an error, and counts unparseable lines instead;
- discards stderr of every `lms` command it runs, and reports only exit
  status;
- exports only numeric stats and the model identifier, and reduces
  `stopReason` to a label-safe token.

There is no verbose mode that changes this; `--log.level=debug` adds poll
failure messages only. A test feeds malformed lines and `lms` stderr
carrying a canary string, and asserts the canary reaches neither the logs
(at debug level) nor `/metrics`.

## Design notes

The exporter does not sit in front of LM Studio's REST or OpenAI-compatible
endpoints. Cline, scripts and LM Link keep talking directly to LM Studio;
`lmstudio-exporter` only observes.

The log-stream parser decodes the schema observed from LM Studio 0.4.x
(event under `data`, stats under `data.stats`, camelCase keys) and reads
only `llm.prediction.output` events. The `lms ps` parser is lenient about
field spellings and ignores unknown fields. `lmstudio_exporter_poll_success`
and `lmstudio_exporter_log_parse_errors_total` make schema changes visible.
See [docs/DESIGN.md](docs/DESIGN.md).

## License

MIT
