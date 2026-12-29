# Context and Routing Engine

An offline-first Go engine for routing model requests with cost and token budget checks and for compacting multi-turn context without losing pinned constraints.

The project requires Go 1.27.5 or later and uses only the Go standard library. Automated tests and default benchmark runs are deterministic, use synthetic data, and require no network access, API keys, or external services.

**Status:** `pkg/telemetry/`, `pkg/routing/`, and `pkg/ctxengine/` are implemented, and the synthetic fixtures are in `testdata/`. `cmd/context-bench/` is implemented and reports the raw-versus-compacted context comparison below. `cmd/router-bench/` is also implemented and reports the tiered-routing comparison below. Measured seed `42` results for both benchmarks are in [Benchmark results](#benchmark-results).

## Architecture

| Path | Responsibility |
|---|---|
| `pkg/telemetry/` | Shared model tiers, token usage, routing records, concurrent JSONL ledger helpers, UTF-8 token estimation, and nearest-rank percentiles. |
| `pkg/routing/` | Routes requests across `fast`, `balanced`, and `frontier` model tiers by difficulty, risk, and remaining budget, with bounded retries and fallback. Includes a seeded mock provider and an optional OpenAI-compatible `net/http` adapter. |
| `pkg/ctxengine/` | Maintains a byte-stable pinned prefix, compacts older turns at configurable watermarks, and stores evicted content in a content-addressed artifact store for lossless retrieval. Owns its compaction records. |
| `cmd/router-bench/` | Compares tiered routing with an always-frontier baseline on cost per successful task, success rate, p50/p95 latency, and fallback rate. |
| `cmd/context-bench/` | Compares uncompacted and compacted context on constraint retention, prefix-cache reuse, prompt tokens, and artifact retrieval. It is the only command that imports both `pkg/ctxengine/` and `pkg/routing/`. |

`pkg/telemetry/` depends only on the Go standard library. `pkg/routing/` and `pkg/ctxengine/` each depend only on `pkg/telemetry/` and the standard library, and do not import each other. `Manager.Assemble()` returns a domain-native `AssembledPrompt`, which the boundary adapter in `cmd/context-bench/` maps to `routing.Request`.

### Architecture diagrams

Each diagram is an Archify diagram. The PNG is a static preview. Open the HTML file in a browser for the interactive version, or read the JSON file that defines it.

#### System overview

Shows the two benchmark commands, the decoupled `pkg/ctxengine/` and `pkg/routing/` packages, the `ArtifactStore`, the seeded `MockProvider` and optional `OpenAIProvider`, and the shared `pkg/telemetry/` ledger. The `toRoutingRequest` adapter in `cmd/context-bench/adapter.go` is the boundary between context assembly and routing.

![System overview: cmd/context-bench and cmd/router-bench, the independent pkg/ctxengine and pkg/routing packages, the toRoutingRequest adapter, and the shared pkg/telemetry ledger](docs/architecture/context-and-routing-engine.png)

[Interactive HTML](docs/architecture/context-and-routing-engine.html) · [Archify JSON](docs/architecture/context-and-routing-engine.architecture.json)

#### Context compaction

Appended turns grow the active window. When projected tokens exceed the high watermark, the session manager compacts older content toward the low watermark and stores evicted payloads in the artifact store. It then verifies that the pinned constraints are byte-identical. A violation aborts the commit and restores the window. Callers retrieve evicted content losslessly by reference.

![Context compaction workflow: pinned prefix and AppendTurn, watermark check, compaction tiers, constraint verification with abort on violation, the content-addressed ArtifactStore, the compaction ledger, and caller retrieval by reference](docs/architecture/context-compaction.png)

[Interactive HTML](docs/architecture/context-compaction.html) · [Archify JSON](docs/architecture/context-compaction.workflow.json)

#### Model routing

Each request gets an initial tier from its difficulty and risk. The router atomically reserves estimated cost and tokens, dispatches to a provider, reconciles actual usage, and validates the response. Retryable errors retry within the tier. Invalid output or spent retries escalate to the next tier, and a budget cap hit downgrades to a lower tier according to policy. Every final outcome is recorded in the ledger.

![Model routing workflow: request classification into an initial tier, atomic budget reservation, provider dispatch, reconcile and validate, retry and escalate loops, budget downgrade, and the routing ledger](docs/architecture/model-routing.png)

[Interactive HTML](docs/architecture/model-routing.html) · [Archify JSON](docs/architecture/model-routing.workflow.json)

## Budgets and determinism

- All costs, prices, and spend caps are stored and calculated as `int64` microdollars (`1 USD = 1,000,000` microdollars). Only CLI and report output formats amounts as human-readable USD.
- The router reserves before every dispatch, retry, and fallback, then reconciles actual usage against per-request and per-run budgets. The input part of a live reservation is an estimate. For `OpenAIProvider`, the default is `100 + 24*N + 2*PromptTokens(req)`, where `N` counts messages and adds one for a nonempty system prefix. `Config.PromptEstimators` wins over the provider's per-tier estimator in `OpenAIConfig.PromptEstimators`, which wins over the default. A wrapper or embedding struct that implements `PromptEstimatorProvider` keeps the provider estimate. A wrapper can also pass `provider.PromptEstimator(tier)` through `Config.PromptEstimators`. Providers without an estimator use `PromptTokens(req)`.
- The OpenAI-compatible provider accepts plain HTTP base URLs only for localhost or a loopback IP address. HTTPS is allowed for any host.
- When constructing an `OpenAIConfig` directly, set its `APIKey` field with `routing.NewAPIKey(key)`.
- Use `NewPromptEstimator(fixedOverhead, perMessageOverhead, contentNumerator, contentDenominator)` to set the overheads and scale `PromptTokens(req)` by an integer ratio rounded up. The default is equivalent to `NewPromptEstimator(100, 24, 2, 1)`. Dense content such as digits, hex, or JSON can exceed the default. Configure `StrictOpenAIPromptEstimator` per tier to count one token per UTF-8 byte of content plus the same overheads.
- A live budget holds only while provider usage stays within the reservation. Usage above the reservation returns `ErrBudgetExceeded`.
- Both benchmark commands accept `--seed` (default `42`) and produce Markdown and JSON reports. Offline runs use simulated latency, and percentiles use the nearest-rank method.
- Artifacts are identified by the first 16 lowercase hexadecimal characters of the SHA-256 hash of their exact UTF-8 content. The store detects collisions and corrupted content using the full hash.
- Both commands exit with `0` on success, `1` on a threshold, budget, or policy violation, and `2` on a usage, invalid input, or I/O error. If both errors occur, `2` takes precedence.

## Testing

```sh
go vet ./...
go test -race ./...
```

The race detector requires a C compiler and CGO enabled. Tests for the optional HTTP adapter use only local loopback servers.

## Context benchmark CLI

Run `cmd/context-bench` from the repository root:

```sh
go run ./cmd/context-bench --seed 42
go run ./cmd/context-bench --seed 42 --md context-bench-seed42.md --json context-bench-seed42.json
go run ./cmd/context-bench --seed 42 --edge-fixtures testdata/ctxengine/edge-cases.json
go run ./cmd/context-bench --help
```

| Flag | Default | Meaning |
|---|---|---|
| `--seed` | `42` | Deterministic `int64` seed. The CLI always passes it explicitly to `ctxengine.ManagerConfig.Seed` and to the seeded mock routing provider. |
| `--fixtures` | `testdata/ctxengine/benchmark.json` | Main context fixture document. |
| `--edge-fixtures` | none | Optional extra context fixture document, replayed after the main document. |
| `--invalid-fixtures` | none | Optional extra context fixture document, replayed last. |
| `--tiers` | `testdata/routing/tiers.json` | Routing tier configuration for the boundary adapter step. |
| `--md` | none | Write the Markdown report to this path. |
| `--json` | none | Write the JSON report to this path. |
| `--format` | `md` | Stdout format (`md` or `json`) when neither `--md` nor `--json` is set. |

For each session, in fixture input order, the CLI replays every turn twice. The raw baseline disables compaction, and the compacted run uses the real `ctxengine.SessionManager` with the session policy. After each compacted turn the CLI checks that the system prompt, every pinned constraint, active goal, and open invariant are still byte-identical. It retrieves every recorded artifact reference and checks the payload SHA-256 and `ref_id`. It then maps the final assembled prompt to a `routing.Request` (`SystemPrompt` to `SystemPrefix`, each message to a `routing.Message`, plus the session request ID, difficulty, risk, `MaxCostMicroUSD`, and `MaxOutputTokens`) and executes it through the real routing engine with a seeded mock provider.

Exit code `1` covers retention below 100%, a lost or altered pinned item, a compaction record whose `TokensAfter` stays above `LowWatermarkTokens`, and a routing budget or policy failure. The `TokensAfter` check is direct, because the manager returns no error when the pinned prefix alone exceeds the low watermark. Exit code `2` covers usage errors, unreadable or malformed fixtures, invalid policies, negative routing limits, unknown turn kinds, missing, corrupt, or altered artifacts, and unwritable report paths.

The CLI simulates the fixture `mutation` field (`constraint_id`, `action` of `drop` or `alter`, and `replacement_text`) itself, because the constraint drop and alter hooks in `pkg/ctxengine/` are unexported test hooks. After each compacted `Assemble()` that returns a non-nil compaction record, the mutation is applied to a copy of the observed pinned messages (the leading system messages: constraints in order, then active goals, then open invariants). `drop` removes the message for the named constraint and `alter` replaces its text. The mutated prompt then fails the retention check, counts as a failed check, and records an exit `1` violation that names the mutation. Once triggered, the mutation stays in effect for later turns of that session. The raw baseline is never mutated, and sessions without a mutation are unaffected. An unknown action, or a `constraint_id` that is not in the session constraints, is invalid input (exit `2`). Exit `2` still wins when a mutated session also has a missing or corrupt artifact.

## Benchmark results

### Context benchmark (seed `42`)

Reproduce with `go run ./cmd/context-bench --seed 42`, which uses `testdata/ctxengine/benchmark.json`. The values below match the report at commit `8d10cff24623ba22041e86346ec651e28582d0c7` on `main`. Two runs produce byte-identical Markdown and JSON reports, and the run exits `0`.

| Metric | Raw | Compacted |
|---|---|---|
| Sessions / turns | 4 / 53 | 4 / 53 |
| Peak prompt tokens | 4623 | 2212 |
| Cumulative prompt tokens | 107349 | 69173 |
| Average prefix-cache hit ratio | 0.831292 | 0.755723 |
| Compactions | n/a | 5 |
| Constraint retention | n/a | 100.00% (53/53 checks) |
| Artifacts retrieved losslessly | n/a | 4/4 |
| Compaction latency p50 / p95 (ms) | n/a | 6 / 6 |

Cumulative prompt tokens fell by 35.56%. The compacted average prefix-cache hit ratio is lower than the raw ratio, because compaction replaces older turns with compact references and so changes the shared prefix between consecutive turns.

| Session | Turns | Raw cumulative | Compacted cumulative | Reduction | Compactions | Retention | Routing tier | Routing cost (micro-USD) |
|---|---|---|---|---|---|---|---|---|
| `session-001` | 18 | 42694 | 25114 | 41.18% | 2 | 100.00% | balanced | 1697 |
| `session-002` | 18 | 41418 | 26182 | 36.79% | 2 | 100.00% | frontier | 11075 |
| `session-003` | 14 | 22935 | 17575 | 23.37% | 1 | 100.00% | balanced | 1995 |
| `session-004` | 3 | 302 | 302 | 0.00% | 0 | 100.00% | fast | 36 |

### Router benchmark (seed `42`)

Reproduce with `go run ./cmd/router-bench --seed 42`. The values below are copied from its seed `42` Markdown report, which `main` at commit `3783848630f8c11b4ac81fa880fe432cbc7f5d2f` produces. The run exits `0`.

| Metric | Router | Always-frontier |
|---|---:|---:|
| Requests | 9 | 9 |
| Successful requests | 9 | 9 |
| Total cost (microUSD) | 1495 | 2283 |
| Cost per successful task (microUSD) | 167 | 254 |
| Success rate | 100% | 100% |
| p50 latency (ms) | 78 | 150 |
| p95 latency (ms) | 150 | 150 |
| Fallback rate | 0% | 0% |

## Specifications

- [Model and token routing](docs/MODEL-TOKEN-ROUTING.md)
- [Context engineering and compaction](docs/CONTEXT-ENGINEERING-COMPACTION.md)

## License

[MIT](LICENSE)
