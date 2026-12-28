# Context and Routing Engine

An offline-first Go engine for routing model requests under hard cost and token budgets and for compacting multi-turn context without losing pinned constraints.

The project requires Go 1.22 or later and uses only the Go standard library. Automated tests and default benchmark runs are deterministic, use synthetic data, and require no network access, API keys, or external services.

**Status:** This initial commit contains the module setup and design specifications. The packages and commands below are planned and will be added in subsequent changes.

## Architecture

| Path | Responsibility |
|---|---|
| `pkg/telemetry/` | Shared model tiers, token usage, routing records, concurrent JSONL ledger helpers, UTF-8 token estimation, and nearest-rank percentiles. |
| `pkg/routing/` | Routes requests across `fast`, `balanced`, and `frontier` model tiers by difficulty, risk, and remaining budget, with bounded retries and fallback. Includes a seeded mock provider and an optional OpenAI-compatible `net/http` adapter. |
| `pkg/ctxengine/` | Maintains a byte-stable pinned prefix, compacts older turns at configurable watermarks, and stores evicted content in a content-addressed artifact store for lossless retrieval. Owns its compaction records. |
| `cmd/router-bench/` | Compares tiered routing with an always-frontier baseline on cost per successful task, success rate, p50/p95 latency, and fallback rate. |
| `cmd/context-bench/` | Compares uncompacted and compacted context on constraint retention, prefix-cache reuse, prompt tokens, and artifact retrieval. |

`pkg/telemetry/` depends only on the Go standard library. `pkg/routing/` and `pkg/ctxengine/` each depend only on `pkg/telemetry/` and the standard library, and do not import each other. `Manager.Assemble()` returns a domain-native `AssembledPrompt`, which an application or CLI boundary adapter maps to `routing.Request`.

## Budgets and determinism

- All costs, prices, and spend caps are stored and calculated as `int64` microdollars (`1 USD = 1,000,000` microdollars). Only CLI and report output formats amounts as human-readable USD.
- The router atomically reserves worst-case cost and tokens before every dispatch, retry, and fallback, then reconciles actual usage. Budgets apply per request and per run.
- Both benchmark commands accept `--seed` (default `42`) and produce Markdown and JSON reports. Offline runs use simulated latency, and percentiles use the nearest-rank method.
- Artifacts are identified by the first 16 lowercase hexadecimal characters of the SHA-256 hash of their exact UTF-8 content. The store detects collisions and corrupted content using the full hash.
- Both commands exit with `0` on success, `1` on a threshold, budget, or policy violation, and `2` on a usage, invalid input, or I/O error. If both errors occur, `2` takes precedence.

## Testing

Run the following checks after the first packages are added:

```sh
go vet ./...
go test -race ./...
```

The race detector requires a C compiler and CGO enabled. Tests for the optional HTTP adapter use only local loopback servers.

## Planned benchmarks

```sh
go run ./cmd/router-bench --format md --seed 42
go run ./cmd/context-bench --format md --seed 42
```

## Benchmark results

No benchmark results are available yet.

## Specifications

- [Model and token routing](docs/MODEL-TOKEN-ROUTING.md)
- [Context engineering and compaction](docs/CONTEXT-ENGINEERING-COMPACTION.md)

## License

[MIT](LICENSE)
