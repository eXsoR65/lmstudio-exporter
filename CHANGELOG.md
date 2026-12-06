# Changelog

All notable changes to this project will be documented in this file.

## [Unreleased]

### Changed (breaking)

- `lmstudio_requests_total` gains a `stop_reason` label.
- Model state series gain a `remote` label (`"true"` for LM Link models).
- `lmstudio_exporter_log_parse_errors_total` gains a `reason` label
  (`malformed`, `missing_stats`, `too_long`).
- Histogram buckets resized for local LLMs (tokens/s 2.5–200, TTFT
  0.05–120 s, generation 0.5–600 s).
- The `/` landing page is gone; only `/metrics`, `/healthz` and `/readyz`
  are served, and `/metrics` answers only `GET` and `HEAD`.

### Added

- `lmstudio_prompt_tokens` histogram (128 to 256Ki tokens).
- `lmstudio_context_utilization_ratio` histogram, documented as a
  KV-cache pressure approximation.
- launchd plist with absolute paths, log files and shutdown grace; README
  install and uninstall steps.
- Grafana dashboard, `examples/grafana-dashboard.json`.

### Removed

- `lmstudio_reasoning_tokens_total` and `lmstudio_model_load_seconds`:
  LM Studio's log-stream stats have no such fields, so they could only
  read 0 or stay empty.
- The unreleased `*_last` gauges (input, output, context tokens,
  context ratio, tokens/s). They froze after a model unloaded, showed one
  request out of many between scrapes, and duplicated the histograms.

### Fixed

- Model polling initializes inference series at 0 for uppercase and mixed-case
  LLM types while preserving the reported `type` label.
- Model polling no longer creates zero-valued inference series when
  `--lms.disable-log-stream` is set; state metrics remain available.
- `lms` stderr is no longer copied into error messages and logs.
- Log-stream parse errors never quote the input line.
- Log-stream lines are decoded against the observed LM Studio 0.4.x schema
  and only `llm.prediction.output` events count as requests.
- `lmstudio_accepted_draft_tokens_total` is absent until LM Studio reports
  draft tokens, instead of a constant 0.
- A line over the size limit is skipped and counted instead of stopping
  the log stream, and a stopped read no longer leaks the `lms` child.
- Shutdown waits for the `lms log stream` child to be killed and reaped.
- The restart backoff resets after a stream that stayed up for a minute.
- The `model` label preferred `modelKey` over `identifier` at random, so a
  second instance of a model (`x:2`) merged with the first.
- Flag validation errors are printed instead of exiting silently.
- `rate()` and `increase()` no longer miss a model's first request: a
  loaded local LLM's inference series appear at 0 (requests for the known
  stop reasons included), and histograms are exported before their first
  observation.

## [0.1.1] - 2026-08-17

### Fixed

- Parse the field names emitted by current LM Studio model-output logs:
  `promptTokensCount`, `predictedTokensCount`, `timeToFirstTokenSec`, and
  `totalTimeSec`.
- Recognize `acceptedDraftTokensCount` and additional token-count aliases
  for forward compatibility.

## [0.1.0] - 2026-08-17

### Added

- LM Studio/llmster availability from `lms daemon status --json`.
- Loaded-model state from `lms ps --json`.
- Completed-prediction statistics from `lms log stream --stats --json`.
- Prometheus metrics for requests, token counts, tokens/sec, TTFT, model load
  time, generation duration, model generation state, and queue depth.
- `/healthz` and `/readyz` endpoints.
- Privacy-preserving handling of model log events; raw prompt/response content
  is neither logged nor exported.
- launchd example for macOS.
- Unit tests, race-detector-safe state storage, CI workflow, and Makefile.
