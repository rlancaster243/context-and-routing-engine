# Context engine fixtures (Wave 1)

Deterministic synthetic fixtures for `cmd/context-bench`, generated with seed `42`. Every identifier, payload, goal, invariant and constraint is synthetic. There are no personal names, employer references, emails, IP addresses, seat identifiers or local paths.

> **Every expected value in this directory is INFERRED from the specifications** until a later wave runs the fixtures. Each expected object carries `"status": "INFERRED"`, and every expected column in the tables below is marked INFERRED.

## Files

| File | Content |
|---|---|
| `benchmark.json` | Three main multi-turn sessions plus one short session. |
| `edge-cases.json` | Watermark, retention, encoding and routing-limit edge cases. |
| `artifacts.json` | Artifact storage and retrieval cases, including injected collision states. |
| `invalid.json` | Invalid context inputs; every case expects exit code 2. |
| `compaction-records.jsonl` | Flat `CompactionRecord` samples, one JSON object per line. |
| `README.md` | This document. |
| `SHA256SUMS` | SHA-256 of every other file in this directory, excluding itself. |

## Naming convention: v2 JSON tags vs the Wave 1 fixture format

The v2 contract defines JSON tags for some structs, but it does not define a complete fixture file format. This brief defines the Wave 1 fixture format. The rules are:

- Use the exact v2 JSON tags where the contract defines them. This applies to `ArtifactRef` (`ref_id`, `kind`, `summary`, `original_tokens`, `sha256`) and `CompactionRecord` (`session_id`, `turn_index`, `evicted_ref_ids`, `tokens_before`, `tokens_after`, `prefix_cache_hit_ratio`, `constraints_retained`, `compaction_latency_ms`).
- Use the exact exported Go field names for v2 struct fields that have no JSON tags: `SystemPrefix`, `Messages`, `Difficulty`, `Risk`, `MaxCostMicroUSD` and `MaxOutputTokens` in `routing.Request`; `SystemPrompt`, `ID`, `Text`, `Role`, `Content`, `HighWatermarkTokens`, `LowWatermarkTokens` and `MinRecentTurns` in `pkg/ctxengine` and `pkg/routing`.
- Use the wrapper field names from the brief for fixture files: `seed`, `synthetic`, `sessions`, `cases` and `conventions`.
- Fixture-only fields that the v2 contract does not define are documented in the extra-fields table below: `turn_index`, `kind`, `mutation`, `expected`, `projection`, `notes`, `repeated_artifact`, `missing_ref_id`, `invalid_input` and `injected_test_state`.

## Shared formulas

### Token estimate

`EstimateTokens(text)` returns `0` for empty text. Otherwise it returns `(utf8_byte_length + 3) / 4` using integer division. `len(text)` counts UTF-8 bytes, not characters.

```text
EstimateTokens(text) = 0                                  if text is empty
EstimateTokens(text) = (len(text.encode('utf-8')) + 3) / 4  otherwise
```

A prompt estimate is the sum of `EstimateTokens` over the system prompt and each message content.

### Cost (integer microdollars)

```text
numerator = (input_tokens - cached_tokens) * input_micro_usd_per_million
          + cached_tokens * cached_input_micro_usd_per_million
          + output_tokens * output_micro_usd_per_million
cost_micro_usd = ceil(numerator / 1_000_000)
```

`1 USD = 1_000_000` microdollars. `cached_tokens` is a subset of `input_tokens`. The combined cost of each try is rounded up once. Negative values and overflow are invalid input.

### Mock provider latency

If the fixture defines a fixed non-negative `latency_ms`, that value is used. Otherwise:

```text
h = sha256(decimal seed + '\n' + request_id + '\n' + tier + '\n' + decimal attempt)
LatencyMs = base_latency_ms + int64(binary.BigEndian.Uint64(h[:8]) % uint64(jitter_ms + 1))
```

Each `\n` is one actual newline byte. A routing record's `latency_ms` is the sum across its tries. Wave 1 fixture convention: tries are numbered from `1` and increase across all tries of one request, because the v2 contract does not define the first `attempt` value.

### Compaction latency

```text
h = sha256(decimal seed + '\n' + session_id + '\n' + decimal turn_index)
CompactionLatencyMs = 1 + (TokensBefore + 999) / 1000 + int64(h[0] % 3)
```

`compaction_latency_ms` in `compaction-records.jsonl` uses this formula with seed `42`, the record's `session_id` and its `turn_index`.

### Nearest rank

For `n` samples sorted ascending as `x[0..n-1]`, `NearestRank(p)` returns `x[ceil(p*n/100) - 1]` for `p = 50` and `p = 95`. An empty sample reports `null` in JSON and `n/a` in Markdown. Benchmark report entries sort by input order.

## Pinned-prefix projection

The context engine has three regions: a pinned prefix, an active working window, and an artifact store. The pinned prefix is byte-identical across turns. This Wave 1 fixture convention projects it as:

```text
pinned_tokens = EstimateTokens(SystemPrompt)
              + sum(EstimateTokens(c.Text) for c in constraints)
              + sum(EstimateTokens(goal) for goal in active_goals)
              + sum(EstimateTokens(inv) for inv in open_invariants)

projected_tokens(turn i) = pinned_tokens
                         + sum(EstimateTokens(t.Content) for t in active window through i)
```

No separator bytes are counted. The v2 contract does not define exactly how constraints, goals and invariants are assembled into the pinned prefix, so this is a documented, simple convention.

## Watermark equality convention

Compaction starts only when `projected_tokens` is **strictly greater than** `HighWatermarkTokens`. Equality does **not** cross the high watermark. This is a Wave 1 fixture convention. Compaction reduces the active window to or below `LowWatermarkTokens`, and every compaction emits one audit record.

## Boundary adapter mapping to `routing.Request`

| Context fixture | `routing.Request` |
|---|---|
| `session.SystemPrompt` | `SystemPrefix` |
| each assembled message `Role`/`Content` | `Message.Role`/`Message.Content` |
| `session.routing.ID` | `ID` |
| `session.routing.Difficulty` | `Difficulty` |
| `session.routing.Risk` | `Risk` |
| `session.routing.MaxCostMicroUSD` | `MaxCostMicroUSD` |
| `session.routing.MaxOutputTokens` | `MaxOutputTokens` |

`Manager.Assemble()` returns `SystemPrompt`, `Messages`, `ArtifactRefs`, `EstimatedTokens` and `CompactionRecord`. `CompactionRecord` is `nil` when that assembly did not compact.

## Fixture schemas

### `benchmark.json`, `edge-cases.json` and `invalid.json`

```json
{
  "seed": 42,
  "synthetic": true,
  "sessions": [ <session>, ... ],
  "conventions": { ... }        // benchmark.json and edge-cases.json only
}
```

### Session object

```json
{
  "session_id": "session-001",
  "SystemPrompt": "Follow the synthetic instructions.",
  "constraints": [{"ID": "INV-01", "Text": "Keep all synthetic records in order."}],
  "active_goals": ["Complete the synthetic sequence."],
  "open_invariants": ["Preserve the synthetic prefix."],
  "CompactionPolicy": {"HighWatermarkTokens": 2400, "LowWatermarkTokens": 1600, "MinRecentTurns": 2},
  "routing": {"ID": "req-session-001", "Difficulty": "medium", "Risk": "low", "MaxCostMicroUSD": 100000, "MaxOutputTokens": 256},
  "turns": [{"turn_index": 0, "Role": "user", "Content": "...", "kind": "turn"}],
  "mutation": null,
  "expected": {"status": "INFERRED", "min_compactions": 2, "ConstraintsRetained": true, "error": null, "exit_code": 0}
}
```

`turn_index` starts at `0` and increases by `1` for each turn. Only `kind` values `tool_output` and `turn` are used in valid sessions, and only roles `user`, `assistant` and `tool` appear.

### `artifacts.json`

```json
{
  "seed": 42,
  "synthetic": true,
  "cases": [{
    "case_id": "artifact-get-tool-output-roundtrip",
    "operation": "Get",
    "kind": "tool_output",
    "content": "Synthetic original content.",
    "stored_content": "Synthetic original content.",
    "reference": {"ref_id": "<16 hex>", "kind": "tool_output", "summary": "Synthetic content.", "original_tokens": 7, "sha256": "<64 hex>"},
    "expected_error": null,
    "expected_exit_code": 0
  }]
}
```

`operation` is `Put` or `Get`. `stored_content` is the content placed in the store before the operation; it is `null` for a missing artifact. `content` is the incoming or requested payload. `reference` is computed from `content` unless a case documents an injected state.

### `compaction-records.jsonl`

One flat `CompactionRecord` per line with exactly these keys:

```text
session_id, turn_index, evicted_ref_ids, tokens_before, tokens_after,
prefix_cache_hit_ratio, constraints_retained, compaction_latency_ms
```

`evicted_ref_ids` contains `ref_id` values computed from content that is actually present in the referenced session, deduplicated in first-seen order. `prefix_cache_hit_ratio` is `round(pinned_tokens / tokens_before, 6)`.

## Extra fields

| Field | Where | Meaning |
|---|---|---|
| `conventions` | benchmark.json, edge-cases.json | Human-readable Wave 1 conventions (projection, watermark equality, try numbering, money, status). |
| `turn_index` | session turn | Zero-based position; increases by one per turn. |
| `kind` | session turn | `tool_output` or `turn`; selects the artifact kind. |
| `mutation` | session | `null`, or `{constraint_id, action[, replacement_text]}` with `action` `drop` or `alter`. |
| `expected` | session | `{status, min_compactions, ConstraintsRetained, error, exit_code}`; all values INFERRED. |
| `projection` | edge session | `{convention, pinned_tokens, high_watermark, low_watermark, cumulative_tokens, note}` used by watermark boundary cases. |
| `notes` | edge/invalid session | String or object explaining the case. |
| `repeated_artifact` | session-001 | `{turn_indices, sha256, ref_id, note}` for identical tool output that must return the same reference. |
| `missing_ref_id` | invalid combined case | An artifact reference that does not exist, to combine a corrupt artifact with a lost constraint. |
| `invalid_input` | invalid session | `{target, raw}` naming the invalid field and its raw value; `target` is `document` for a malformed JSON document. |
| `injected_test_state` | artifact case | `true` marks a preloaded store entry that is deliberately inconsistent. It does not claim a SHA-256 collision. |
| `preloaded_reference` | artifact collision case | ArtifactRef of the injected preloaded store entry. Its `ref_id` equals the incoming `reference.ref_id`; `sha256` is the stored entry's hash (the incoming hash in the same-hash case); `original_tokens` is estimated from `stored_content`. |

## Nulls

| Null field | Meaning |
|---|---|
| `mutation: null` | No mutation for this session. |
| `expected.min_compactions: null` | The count depends on unspecified implementation details. |
| `expected.error: null` | No error is expected. |
| `expected.exit_code: null` | The v2 contract does not define an exit code for this case. |
| `expected.ConstraintsRetained: null` | Retention cannot be asserted from the specification. |
| `stored_content: null` | The artifact is missing from the store. |
| `expected_error: null` | The operation is expected to succeed. |
| Nearest-rank empty sample | `null` in JSON and `n/a` in Markdown. |

## Artifact cases

| Case | Operation | Kind | Stored content | Expected error (INFERRED) | Exit (INFERRED) | Injected state |
|---|---|---|---|---|---|---|
| `artifact-get-tool-output-roundtrip` | Get | tool_output | present | null | 0 | false |
| `artifact-get-turn-roundtrip` | Get | turn | present | null | 0 | false |
| `artifact-put-identical-content` | Put | tool_output | present | null | 0 | false |
| `artifact-get-corrupt` | Get | tool_output | present | ErrArtifactCorrupt | 2 | false |
| `artifact-get-missing` | Get | turn | null | ErrArtifactCorrupt | 2 | false |
| `artifact-put-collision-ref-id-different-hash` | Put | tool_output | present | ErrArtifactCollision | 1 | true |
| `artifact-put-collision-ref-id-same-hash` | Put | turn | present | ErrArtifactCollision | 1 | true |

The two collision cases are preloaded synthetic store entries. In the first, the store is keyed at the incoming `ref_id` while the entry records a different full hash. In the second, the entry claims the incoming full hash while holding different bytes. Both are marked `injected_test_state: true`. Each carries a `preloaded_reference` ArtifactRef describing that preloaded entry: its `ref_id` equals the incoming `reference.ref_id`, its `sha256` is the hash of `stored_content` (or the incoming hash in the same-hash case), and its `original_tokens` is estimated from `stored_content`. No SHA-256 prefix collision between two payloads is claimed or implied.

## Invalid input cases

| Case | Invalid condition | Expected error (INFERRED) | Exit (INFERRED) |
|---|---|---|---|
| `invalid-negative-high-watermark` | HighWatermarkTokens is negative | null | 2 |
| `invalid-negative-low-watermark` | LowWatermarkTokens is negative | null | 2 |
| `invalid-low-above-high` | LowWatermarkTokens is above HighWatermarkTokens | null | 2 |
| `invalid-negative-min-recent` | MinRecentTurns is negative | null | 2 |
| `invalid-negative-max-cost` | MaxCostMicroUSD is negative | null | 2 |
| `invalid-negative-max-output` | MaxOutputTokens is negative | null | 2 |
| `invalid-unknown-artifact-kind` | turn kind is `binary_blob` (`invalid_input.target` = `turn.kind`) | null | 2 |
| `invalid-malformed-json` | a malformed JSON document is stored as a string (`invalid_input.target` = `document`) | null | 2 |
| `invalid-combined-lost-constraint-corrupt-artifact` | a pinned constraint is dropped and `missing_ref_id` does not exist | ErrArtifactCorrupt | 2 |

Every invalid case expects exit code `2`. Exit `2` wins when both a `1` condition and a `2` condition occur, which is why the combined case reports `ErrArtifactCorrupt` with exit `2` even though it also loses a pinned constraint.

## Compaction records

| Session | Turn | Tokens before | Tokens after | Prefix cache hit ratio | Constraints retained | Latency ms |
|---|---|---|---|---|---|---|
| `session-001` | 9 | 2703 | 773 | 0.056604 | true | 6 |
| `session-001` | 16 | 2673 | 783 | 0.057239 | true | 6 |
| `session-002` | 9 | 2629 | 699 | 0.030049 | true | 4 |
| `session-003` | 9 | 2443 | 656 | 0.040524 | true | 6 |
| `edge-retention-drop` | 11 | 1201 | 311 | 0.079933 | false | 4 |
| `edge-retention-alter` | 11 | 1201 | 311 | 0.079933 | false | 4 |

The first four records are successful compactions. The last two are retention failures where a pinned constraint is dropped or altered. `compaction_latency_ms` follows the formula above; the values are INFERRED samples, not observed measurements.

## Benchmark sessions

| Session | Turns | High | Low | Min recent | Pinned tokens | Min compactions (INFERRED) | Constraints retained (INFERRED) | Error (INFERRED) | Exit (INFERRED) | Status |
|---|---|---|---|---|---|---|---|---|---|---|
| `session-001` | 18 | 2400 | 1600 | 2 | 153 | 2 | true | null | 0 | INFERRED |
| `session-002` | 18 | 2400 | 1600 | 2 | 79 | 2 | true | null | 0 | INFERRED |
| `session-003` | 14 | 2400 | 1600 | 2 | 99 | 1 | true | null | 0 | INFERRED |
| `session-004` | 3 | 2400 | 1600 | 2 | 34 | 0 | true | null | 0 | INFERRED |

`session-001` includes all ten constraints and repeated identical tool output. `session-002` and `session-003` are further main sessions with at least 12 turns each. `session-004` is short and never crosses the high watermark.

## Edge cases

| Session | Turns | High | Low | Min recent | Pinned tokens | Min compactions (INFERRED) | Constraints retained (INFERRED) | Error (INFERRED) | Exit (INFERRED) | Status |
|---|---|---|---|---|---|---|---|---|---|---|
| `edge-watermark-boundary` | 3 | 100 | 80 | 1 | 34 | 1 | true | null | 0 | INFERRED |
| `edge-watermark-equal` | 2 | 100 | 80 | 1 | 34 | 0 | true | null | 0 | INFERRED |
| `edge-watermark-below` | 2 | 100 | 80 | 1 | 34 | 0 | true | null | 0 | INFERRED |
| `edge-pinned-over-low` | 2 | 200 | 150 | 1 | 170 | null | true | null | null | INFERRED |
| `edge-retention-drop` | 14 | 1200 | 700 | 2 | 96 | 1 | false | ErrConstraintViolation | 1 | INFERRED |
| `edge-retention-alter` | 14 | 1200 | 700 | 2 | 96 | 1 | false | ErrConstraintViolation | 1 | INFERRED |
| `edge-encoding` | 6 | 2400 | 1600 | 2 | 44 | 0 | true | null | 0 | INFERRED |
| `edge-routing-limit` | 14 | 2400 | 1600 | 2 | 56 | null | true | ErrBudgetExceeded | 1 | INFERRED |

Coverage notes:

- `edge-watermark-boundary`, `edge-watermark-equal` and `edge-watermark-below` project to one below, equal to, and one above the high watermark. Equality does not start compaction.
- `edge-pinned-over-low`: the pinned prefix alone exceeds the low watermark. The engine must not alter or remove pinned content, so `ConstraintsRetained` is expected `true` and both `error` and `exit_code` are `null`. The v2 contract does not define the error or exit code for this case.
- `edge-retention-drop` and `edge-retention-alter` mutate a pinned constraint during compaction and expect `ErrConstraintViolation` with exit `1`.
- `edge-encoding` covers empty content, leading/trailing whitespace, multibyte UTF-8, and two Unicode forms of the same visible text with different UTF-8 byte lengths (NFC vs NFD).
- `edge-routing-limit` sets `MaxCostMicroUSD` to `1`, far below the assembled prompt cost, and expects `ErrBudgetExceeded` with exit `1`.

## Determinism and regeneration

All content is generated deterministically with seed `42`. To regenerate the whole directory into any output root:

```text
python3 gen_ctx.py <output_root>
```

`gen_ctx.py` writes every data file, then `README.md`, then `SHA256SUMS` last. `SHA256SUMS` uses relative file names in `sha256sum` format and covers every other file in the directory, excluding itself.
