# Model and token routing

Specification for the routing engine in `pkg/routing/` and the `cmd/router-bench` benchmark in `context-and-routing-engine`.

## Why

Production AI systems either send every request to the most expensive frontier model (wasting spend and latency) or use ad-hoc rules that silently break when a cheap model fails or a provider throttles. A software architect evaluating an AI system cares about measurable cost per successful task, predictable fallbacks under failure, and hard budget caps—not one-off prompt demos.

## Outcome

Anyone who clones `context-and-routing-engine` can run `go test -race ./...` and one benchmark command offline to see a Go routing engine route requests across model tiers by difficulty and risk, automatically fall back on errors or validation failures, enforce hard spend caps, and report **cost per successful task** against an always-frontier baseline.

## What it must do

1. Route each request across at least three configurable model tiers (`fast`, `balanced`, `frontier`) based on explicit request difficulty, risk class, and remaining token/cost budget.
2. Implement automatic tier fallback and bounded retries when a provider returns a timeout, HTTP 429, 5xx error, or an output that fails a caller-supplied validator—escalating cleanly to an explicit unresolved error when all eligible tiers or retry budgets are exhausted.
3. Enforce hard per-request and per-run spend caps and token limits before dispatching any call; a request that would breach the cap is rejected or downgraded according to policy, never silently billed. `BudgetPolicy` defines `PerRequestMaxMicroUSD`, `PerRunMaxMicroUSD`, `PerRequestMaxTokens`, and `PerRunMaxTokens` (all `int64`). `routing.Request` also carries caller-supplied `MaxCostMicroUSD` and `MaxOutputTokens` (both `int64`); the effective per-request spend cap is the lower of `Request.MaxCostMicroUSD` and `BudgetPolicy.PerRequestMaxMicroUSD`.
4. Track a structured decision and cost ledger for every request (`request_id`, `selected_tier`, `fallback_chain`, `input_tokens`, `cached_tokens`, `output_tokens`, `cost_micro_usd`, `latency_ms`, `succeeded`, `failure_reason`) exportable as JSON. `telemetry.RoutingRecord` encodes these as flat top-level JSON fields, with `int64` token counts, `CostMicroUSD int64`, and `LatencyMs int64`.
5. Include a pluggable `Provider` interface with (a) a deterministic local/mock provider for offline tests and reproducible benchmarks, and (b) a standard `net/http` OpenAI-compatible client adapter for optional live runs using environment variables.
6. Provide a CLI benchmark (`cmd/router-bench`) that runs a synthetic multi-difficulty workload offline and outputs a side-by-side comparison of the router versus an always-frontier baseline on **cost per successful task**, **success rate**, **p50/p95 latency**, and **fallback rate** (in both Markdown and JSON).
7. Keep all fixtures and benchmark data synthetic or public—never referencing private or workplace data.

## Money and atomic budget reservation

- Store, calculate, and serialize all money as integer microdollars (`int64`, where `1 USD = 1_000_000` microdollars), including costs, prices, and caps. Never use `float64` for money. Tier prices are microdollars per 1,000,000 tokens; compute each attempt's cost with integer arithmetic and round the combined cost up once to a whole microdollar. Reject negative values and overflow as invalid input.
- Format human-readable USD only in CLI/report output. JSON reports keep integer `*_micro_usd` fields.
- `cached_tokens` is a subset of `input_tokens` and is priced at the cached rate; total tokens are `input_tokens + output_tokens`.
- Before every provider dispatch, including each retry and fallback, `Router.Execute` must atomically reserve estimated cost and tokens under one `sync.Mutex` (or an equivalent atomic CAS loop). The reservation covers estimated input tokens plus `MaxOutputTokens`, priced at the selected tier's uncached input and output rates.
- The input part of a live reservation is an estimate. For `OpenAIProvider`, the default is `100 + 24*N + 2*PromptTokens(req)`, where `N` counts messages and adds one for a nonempty system prefix. `Config.PromptEstimators` wins over the provider's per-tier estimator in `OpenAIConfig.PromptEstimators`, which wins over the default. A wrapper or embedding struct that implements `PromptEstimatorProvider` keeps the provider estimate. A wrapper can also pass `provider.PromptEstimator(tier)` through `Config.PromptEstimators`. Providers without an estimator use `PromptTokens(req)`.
- The OpenAI-compatible provider accepts plain HTTP base URLs only for localhost or a loopback IP address. HTTPS is allowed for any host.
- When constructing an `OpenAIConfig` directly, set its `APIKey` field with `routing.NewAPIKey(key)`.
- Use `NewPromptEstimator(fixedOverhead, perMessageOverhead, contentNumerator, contentDenominator)` to set the overheads and scale `PromptTokens(req)` by an integer ratio rounded up. The default is equivalent to `NewPromptEstimator(100, 24, 2, 1)`. Dense content such as digits, hex, or JSON can exceed the default. Configure `StrictOpenAIPromptEstimator` per tier to count one token per UTF-8 byte of content plus the same overheads.
- A live budget holds only while provider usage stays within the reservation. Usage above the reservation returns `ErrBudgetExceeded`.
- In the same critical section, check that settled usage plus outstanding reservations plus the new reservation stays within `PerRunMaxMicroUSD` and `PerRunMaxTokens`, and that the request's cumulative usage plus the new reservation stays within `PerRequestMaxMicroUSD`, `Request.MaxCostMicroUSD`, and `PerRequestMaxTokens`. If any check fails, reserve nothing and downgrade or reject according to policy. Never hold the lock during a provider call.
- After each attempt, atomically replace that reservation with actual usage, exactly once. Release the full reservation only if the call was never dispatched. If a dispatched attempt fails without reporting usage, charge the full reservation. If a provider reports usage above its reservation, record the actual usage and return `ErrBudgetExceeded`.
- The always-frontier baseline uses its own independent budget counters with the same policy.

## Deterministic offline behavior

- Both `cmd/router-bench` and `cmd/context-bench` accept `--seed` (`int64`, default `42`). The same seed and fixtures must produce byte-identical Markdown and JSON reports.
- `MockProvider` returns simulated `LatencyMs int64` without sleeping. If a fixture defines a fixed non-negative `latency_ms`, use it. Otherwise compute `LatencyMs = base_latency_ms + int64(binary.BigEndian.Uint64(h[:8]) % uint64(jitter_ms+1))`, where `h = sha256(decimal seed + "\n" + request_id + "\n" + tier + "\n" + decimal attempt)`, and the fixture's `base_latency_ms` and `jitter_ms` are non-negative integers. A routing record's `latency_ms` is the sum across its attempts. Only optional live runs use wall-clock time.
- `pkg/telemetry` provides the shared token estimator `EstimateTokens(text string) int64`, equal to `ceil(len(utf8_bytes)/4)`, implemented as `(int64(len(text)) + 3) / 4` (empty text is `0`). A prompt estimate is the sum of `EstimateTokens` over the system prompt and each message content.
- `pkg/telemetry` provides the shared `NearestRank(values []int64, p int)` percentile helper. Sort `n` samples ascending as `x[0..n-1]`; the nearest-rank percentile is `x[ceil(p*n/100) - 1]` for `p = 50` and `p = 95`. An empty sample reports `null` in JSON and `n/a` in Markdown. Sort benchmark report entries by input order, not goroutine completion order.

## Concurrency tests

- Run `go test -race ./...` with parallel goroutine tests for `Router.Execute` and `Ledger`. Each test starts at least 32 goroutines and releases them together through a closed start channel.
- `Router.Execute` tests must cover concurrent requests against both `PerRunMaxMicroUSD` and `PerRunMaxTokens`, including retries and failures, and assert that admitted reservations never exceed either cap, excess requests are rejected or downgraded, and final settled counters equal the recorded ledger totals with no outstanding reservations.
- `Ledger` tests must run concurrent `AppendJSONL`, `RecordRouting`, `ReadJSONL`, and `ExportJSON` calls and assert that every record is present exactly once and every JSONL line is valid.

## Limits

- Go 1.27.5 or later using the Go standard library first; avoid heavy third-party frameworks so `go test -race ./...` and `go vet ./...` run cleanly on macOS and Linux with zero external services.
- All automated tests and default benchmark runs must be 100% offline, deterministic, and $0 cost.
- Routing code lives in `pkg/routing/`, `cmd/router-bench/`, and `testdata/routing/`. Context code lives in `pkg/ctxengine/`, `cmd/context-bench/`, and `testdata/ctxengine/`. These two sets of paths are disjoint. Both build on the shared primitives in `pkg/telemetry/`.
- `pkg/telemetry/` contains only shared primitives (`Tier`, `TokenUsage`, generic JSONL ledger writer/reader helpers `AppendJSONL` and `ReadJSONL`, and the shared `EstimateTokens` and `NearestRank` helpers) plus routing's `RoutingRecord` / `RecordRouting`. `pkg/ctxengine/` defines `CompactionRecord` and `RecordCompaction` and calls `pkg/telemetry`'s generic `AppendJSONL` helper.
- `pkg/telemetry` imports neither `pkg/routing` nor `pkg/ctxengine`. `pkg/routing` and `pkg/ctxengine` import `pkg/telemetry` only among the project's packages and do not import each other. Callers/adapters at the application/CLI boundary map `ctxengine.AssembledPrompt` to `routing.Request`, including caller-supplied `MaxCostMicroUSD` and `MaxOutputTokens`.
- Every exported package and CLI command must have concise, accurate help text and error messages. Both `cmd/router-bench` and `cmd/context-bench` use the same exit codes: `0` pass, `1` threshold/budget/policy violation, `2` usage/invalid input/I/O error. If both a `1` and a `2` condition occur, exit with `2`.

## Not wanted

- A web UI, dashboard frontend, database server, or Kubernetes deployment.
- Provider-specific vendor SDKs (use standard `net/http` for the optional OpenAI-compatible adapter).
- Hardcoded API keys, live network calls in `go test`, or hidden retries that bypass the spend cap.

## Done

`go vet ./...` and `go test -race ./...` pass on `main`, `cmd/router-bench` reproduces the baseline-vs-router comparison offline in both Markdown and JSON, and a software engineer who has never seen the repository can run and understand the routing behavior from the README and CLI help text alone.
