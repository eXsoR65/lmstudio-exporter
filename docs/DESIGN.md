# Design

## Goals

`lmstudio-exporter` provides Prometheus telemetry for a local LM Studio/llmster
instance without becoming part of the inference request path.

## Data flow

```text
clients ───────────────────────────────> LM Studio / llmster
                                             │
                  ┌──────────────────────────┴──────────────────────────┐
                  │                                                     │
      lms daemon status --json                              lms log stream
      lms ps --json                              --source model --filter output
                  │                                      --stats --json
                  │                                                     │
                  └──────────────────────┬──────────────────────────────┘
                                         v
                                lmstudio-exporter
                                  :9103/metrics
                                         │
                                         v
                                    Prometheus
                                         │
                                         v
                                      Grafana
```

## Polling versus streaming

Daemon and model state are gauges, so they are polled every five seconds by
default. Prediction statistics are event data and are consumed continuously
from `lms log stream` so counters and histograms are updated once each completed
output event is emitted.

Prometheus scrapes an in-memory snapshot. A scrape never runs an `lms` command,
which keeps scrape latency independent of LM Studio CLI latency.

## Failure behavior

- If `lms daemon status` fails, `lmstudio_exporter_poll_success` becomes `0`.
- If llmster reports itself stopped, `lmstudio_up` becomes `0` and the current
  loaded-model set is cleared.
- If `lms ps` fails while llmster is running, the previous model snapshot is
  preserved and poll success becomes `0`.
- A polling `lms` call is killed after `--lms.command-timeout`; a scrape never
  runs `lms`, so a hung CLI cannot block `/metrics`.
- If the log-stream subprocess exits, its up metric becomes `0` and the exporter
  restarts it with exponential backoff (1s doubling to 30s). The backoff resets
  after a run that stayed up for a minute, so a restart of LM Studio hours
  after an earlier outage is picked up within a second.
- Counters live in the exporter's store, not in the stream reader, so a
  reconnect neither resets nor double-counts them.
- With log-stream collection enabled, a local LLM's inference series are
  created at 0 when `lms ps` first lists the model, with
  `lmstudio_requests_total` at 0 for the known stop reasons, and histograms
  are exported before their first observation.
  LLM types are matched case-insensitively; model state labels retain the
  reported type.
  Prometheus counts an increase only between two samples, so a series first
  scraped at 1 loses that request from `rate()`. Live, on a lightly used
  model, that hid 5 of 7 requests. Embedding and LM Link models are left
  out because the log stream never reports their predictions.
- A log line over 32 MiB is drained and counted as
  `lmstudio_exporter_log_parse_errors_total{reason="too_long"}`; the stream
  keeps running.
- When the exporter stops reading a stream (read error or shutdown), it kills
  the `lms` child before waiting for it, and closes its end of the pipe if a
  descendant keeps it open. On SIGTERM, `main` waits (up to 5s) for this so no
  `lms` process is orphaned.
- Unknown JSON fields are ignored. Unknown log event types are ignored.

## Privacy

`lms log stream --filter output` includes every full reply; without the filter
it also emits `llm.prediction.input` events holding the rendered prompt. Rules:

- Lines are decoded into a struct with no field for `output` or `input`, so
  `encoding/json` skips that text without allocating it. The line buffer is
  zeroed after each line.
- Parse errors are fixed sentinel errors. `encoding/json` errors are dropped
  because they can quote the input.
- Unparseable lines are counted, never logged.
- Stderr from every `lms` command goes to `/dev/null`. Polling errors carry
  only the command name and exit status.
- `stopReason` becomes a label only if it looks like an identifier (at most 48
  characters of letters, digits, `_`, `-`, `.`); otherwise it is `other`.

`TestCanaryNeverReachesLogsOrMetrics` feeds malformed lines and `lms` stderr
carrying a canary string and asserts it reaches neither logs (at debug level)
nor `/metrics`.

## Labels

- `model`, `type`, `remote` on model state; `remote` comes from `lms ps`
  `deviceIdentifier` (non-null for LM Link models) and is part of the series
  key, so a local and a remote model with the same identifier stay distinct.
- `model`, `stop_reason` on `lmstudio_requests_total`.
- `reason` on `lmstudio_exporter_log_parse_errors_total`, a fixed set of three.

Request IDs, session IDs, prompts, response IDs, stop strings and tool names
are deliberately not Prometheus labels.

## Log-stream schema

The parser decodes the shape captured from LM Studio 0.4.x:

```json
{"timestamp":1796483212458,"data":{"type":"llm.prediction.output","output":"…","stats":{"stopReason":"eosFound","tokensPerSecond":51.85,"timeToFirstTokenSec":0.5845,"totalTimeSec":1.0281,"promptTokensCount":26,"predictedTokensCount":24,"totalTokensCount":50},"modelIdentifier":"qwen/qwen4-35b-a3b"}}
```

Only `llm.prediction.output` events count as requests. The same fields at the
top level (no `data` wrapper) are also accepted. `acceptedDraftTokensCount` is
read when present (speculative decoding only). LM Studio reports no reasoning
token count or model-load time in these stats, so the exporter has no metrics
for them.

## Dependencies

Version 0.1 intentionally uses only the Go standard library. Prometheus' text
exposition format is generated directly. This keeps the initial binary small
and avoids introducing third-party runtime/build dependencies before the LM
Studio integration is proven against real headless workloads.
