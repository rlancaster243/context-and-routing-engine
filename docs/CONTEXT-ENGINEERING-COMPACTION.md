# Context engineering and compaction

Specification for the context engine in `pkg/ctxengine/` and the `cmd/context-bench` benchmark in `context-and-routing-engine`.

## Why

Long-running agent sessions degrade when raw tool outputs pile up in the context window: token spend climbs linearly, prompt-cache prefixes break, and early constraints quietly get truncated or ignored. Treating the context window like managed memory—preserving a cache-stable prefix, evicting bulky retrievable outputs, and keeping constraints intact during compaction—is a core production AI engineering discipline.

## Outcome

Anyone who clones `context-and-routing-engine` can run `go test -race ./...` and one benchmark command offline to see a Go context engine manage multi-turn transcripts under strict token budgets, preserve cache-stable prefixes and pinned constraints verbatim across compactions, retrieve evicted tool outputs losslessly by reference, and report measurable token and prefix-cache improvements against an uncompacted baseline.

## What it must do

1. Model a session context in three explicit regions: (a) an immutable, cache-stable **pinned prefix** (system instructions and active constraints), (b) a bounded **active working window** (recent turns and compact references), and (c) an addressable **artifact store** holding evicted tool outputs and older turns.
2. Trigger deterministic runtime compaction whenever projected prompt tokens cross a configurable high-watermark, reducing the active window to or below a target low-watermark while keeping the pinned prefix byte-identical across turns.
3. Preserve every pinned constraint, active goal, and open invariant verbatim during compaction—verified by an automated constraint-retention checker that fails if any pinned constraint is dropped or altered.
4. Replace evicted tool outputs and old turns with structured compact references (`ref_id`, `kind`, `summary`, `original_tokens`, `sha256`) and provide lossless retrieval (`Get(ref_id)`) so an agent or test can recover the exact original content on demand. The canonical artifact payload is the exact original UTF-8 bytes, with no normalization. `sha256` is the full lowercase hex SHA-256 of that payload, and `RefID` (`ref_id`) is its first 16 hex characters. Storing identical content returns the existing reference; if the same `RefID` already exists with a different full hash or different content, `Put` returns `ErrArtifactCollision`. `Get` checks the full hash and returns `ErrArtifactCorrupt` on mismatch.
5. Measure and report per-turn and per-session telemetry: **prefix-cache hit ratio** (unchanged prefix token share across consecutive turns), **constraint retention rate**, **peak and cumulative prompt tokens**, **compaction count**, and **compaction latency** (`compaction_latency_ms`, `int64`, reusing `pkg/telemetry/` where shared).
6. Provide a CLI benchmark (`cmd/context-bench`) that replays synthetic multi-turn agent transcripts with large tool outputs and injected constraints, comparing raw uncompacted context against compacted context in both Markdown and JSON.
7. Expose a domain-native Go interface: `Manager.Assemble() (AssembledPrompt, error)` in `pkg/ctxengine` returns `AssembledPrompt` with `SystemPrompt`, `Messages`, `ArtifactRefs`, `EstimatedTokens`, and `CompactionRecord`. `Messages` uses `ctxengine.Message` (`Role`, `Content`), and `CompactionRecord` is a pointer that is `nil` when that assembly did not compact.
8. Callers/adapters at the application/CLI boundary map `AssembledPrompt` to `routing.Request`: `SystemPrompt` to `SystemPrefix`, each message to a `routing.Message`, and caller-supplied limits to `MaxCostMicroUSD` and `MaxOutputTokens`, along with the request ID, difficulty, and risk. `ArtifactRefs`, `EstimatedTokens`, and `CompactionRecord` remain available to the caller. `pkg/ctxengine` has zero import dependency on `pkg/routing`.

## Deterministic offline behavior

- `cmd/context-bench` accepts the same `--seed` flag as `cmd/router-bench` (`int64`, default `42`). The same seed and fixtures must produce byte-identical Markdown and JSON reports.
- Use the shared `telemetry.EstimateTokens` from `pkg/telemetry/`: `ceil(len(utf8_bytes)/4)`, implemented as `(int64(len(text)) + 3) / 4` (empty text is `0`). `AssembledPrompt.EstimatedTokens` is the sum of `EstimateTokens` over `SystemPrompt` and each message content. Use the same estimator for watermarks and artifact token counts.
- Offline compaction uses simulated time. `CompactionLatencyMs int64` equals `1 + (TokensBefore + 999) / 1000 + int64(h[0] % 3)`, where `h = sha256(decimal seed + "\n" + session_id + "\n" + decimal turn_index)`. Only optional live runs use wall-clock time.
- If a benchmark uses `MockProvider`, it uses the same seeded simulated `LatencyMs int64` defined in the [model and token routing specification](MODEL-TOKEN-ROUTING.md) and implemented in `pkg/routing/`.
- Report p50/p95 latency with the shared `telemetry.NearestRank`: for `n` samples sorted ascending as `x[0..n-1]`, the percentile is `x[ceil(p*n/100) - 1]` for `p = 50` and `p = 95`. An empty sample reports `null` in JSON and `n/a` in Markdown. Sort benchmark report entries by input order, not goroutine completion order.

## Money and concurrency

- Any cost or spend cap handled by `pkg/ctxengine/` or `cmd/context-bench` is an integer microdollar `int64` value, where `1 USD = 1_000_000` microdollars. Never use `float64` for money; ratios such as `PrefixCacheHitRatio` may remain `float64`. Format human-readable USD only in CLI/report output.
- Boundary adapters pass `MaxCostMicroUSD` and `MaxOutputTokens` to `routing.Request`. `Router.Execute` atomically reserves and reconciles both `PerRunMaxMicroUSD` and `PerRunMaxTokens`, and also enforces `PerRequestMaxMicroUSD` and `PerRequestMaxTokens`, as defined in the [model and token routing specification](MODEL-TOKEN-ROUTING.md) and implemented in `pkg/routing/`.
- `ArtifactStore` and `Manager` must be safe for concurrent use through their own mutexes. `Manager` serializes each public operation so compaction and assembly observe a consistent state.
- Run `go test -race ./...` with parallel goroutine tests for `ArtifactStore` and `Manager`, starting at least 32 goroutines and releasing them together through a closed start channel. `ArtifactStore` tests mix concurrent `Put` and `Get` calls on identical and distinct payloads and assert lossless retrieval and stable references. `Manager` tests mix concurrent `AppendTurn`, `CompactIfNeeded`, `Assemble`, and `Retrieve` calls and assert that no turns are lost, the pinned prefix stays byte-identical, and every compaction emits one audit record. The full suite also reruns the parallel tests for `Router.Execute` and `Ledger`.

## Limits

- Go 1.27.5 or later using the Go standard library first; zero external database or network dependencies for tests and default benchmarks.
- All automated tests and default benchmark runs must be 100% offline, deterministic, and $0 cost.
- Context code lives under `pkg/ctxengine/` (package `ctxengine`), the CLI under `cmd/context-bench/`, and synthetic transcripts under `testdata/ctxengine/`. `pkg/ctxengine/` uses only the exported API of `pkg/telemetry/`. Only `cmd/context-bench/` also uses the exported API of `pkg/routing/`, and by default it reads the tier definitions in `testdata/routing/tiers.json`. Context code never depends on `cmd/router-bench/`. The package name `ctxengine` avoids a collision with the Go standard library `context` package.
- History is never silently discarded: every compaction emits an audit record listing evicted item IDs, token counts before/after, compaction latency, and verification status of pinned constraints. `pkg/ctxengine/` defines `CompactionRecord` and `RecordCompaction(w telemetry.JSONLWriter, rec CompactionRecord) error`; `RecordCompaction` writes the record through `pkg/telemetry`'s generic `AppendJSONL` helper. `pkg/telemetry/` contains no compaction-specific types or methods.
- `pkg/ctxengine` imports `pkg/telemetry` and the Go standard library only. Any adapter that imports both `pkg/ctxengine` and `pkg/routing` lives in an external application or in `cmd/context-bench/`.
- `cmd/context-bench` enforces the exact same exit-code contract as `cmd/router-bench`: `0` pass, `1` threshold/budget/policy violation (including lost constraints or unmet retention thresholds), `2` usage/invalid input/I/O error (including corrupt or missing artifacts and unreadable or unwritable files). If both a `1` and a `2` condition occur, exit with `2`.

## Not wanted

- A vector database, embedding server, or external SaaS memory service.
- Lossy LLM-only summarization as the sole compaction path (a deterministic offline compactor must work without live model calls, with a pluggable summarizer hook for optional model-assisted compression).
- Any private, workplace, or non-synthetic transcript fixtures.

## Done

`go vet ./...` and `go test -race ./...` pass on `main`, `cmd/context-bench` reproduces the raw-vs-compacted before-and-after report offline in both Markdown and JSON with 100% pinned-constraint retention, and a software engineer can inspect and run the engine from the README and CLI help text alone.
