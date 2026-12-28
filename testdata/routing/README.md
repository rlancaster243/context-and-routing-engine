# Routing fixtures

Synthetic, deterministic routing fixtures for `cmd/router-bench`. Every file
is generated with seed `42`; the JSON wrappers carry `"seed": 42` and
`"synthetic": true`, and identifiers are synthetic (`req-001`,
`req-b-001`, `req-i-001`).

> **Every expected value is INFERRED.** The `expected` objects are derived
> from the Wave 1 brief and the approved v2 data contract. None has been
> produced by running the implementation. Each expected object carries
> `"status": "INFERRED"`; later waves must run the fixtures and replace
> INFERRED with observed values.

All money is integer microdollars (`1 USD = 1_000_000` microdollars), all
token counts are integers, and no floating-point number is used for money or
tokens. Every value fits in signed `int64`. Files are UTF-8 with LF line
endings and a final newline; each JSONL line is one JSON object.

## Files

| File | Content |
| --- | --- |
| `tiers.json` | Prices and latency settings for `fast`, `balanced` and `frontier`. |
| `benchmark.json` | Main synthetic workload; covers all nine `Difficulty` x `Risk` combinations. |
| `retries.json` | Retry, escalation, validator-failure and over-reservation scenarios. |
| `budgets.json` | Spend-cap and token-cap scenarios, including concurrent runs. |
| `invalid.json` | Invalid input scenarios; every one expects exit code `2`. |
| `ledger.jsonl` | Flat `RoutingRecord` samples for success, fallback and failure. |
| `README.md` | This document. |
| `SHA256SUMS` | SHA-256 of every other file in this directory (not itself). |

## Naming and schema conventions

The v2 contract defines JSON tags for some structs but does not define a
complete fixture file format. This brief defines the fixture format for
Wave 1 and Wave 2, so three naming layers are mixed deliberately:

1. **Contract JSON tags** are used exactly where v2 defines them:
   `input_tokens`, `cached_tokens`, `output_tokens` (`TokenUsage`);
   `request_id`, `selected_tier`, `fallback_chain`, `cost_micro_usd`,
   `latency_ms`, `succeeded`, `failure_reason` (`RoutingRecord`);
   `ref_id`, `kind`, `summary`, `original_tokens`, `sha256`
   (`ArtifactRef`); `session_id`, `turn_index`, `evicted_ref_ids`,
   `tokens_before`, `tokens_after`, `prefix_cache_hit_ratio`,
   `constraints_retained`, `compaction_latency_ms` (`CompactionRecord`).
2. **Exported Go field names** are used for v2 structs without JSON tags:
   `ID`, `SystemPrefix`, `Messages`, `Difficulty`, `Risk`,
   `MaxCostMicroUSD`, `MaxOutputTokens` (`Request`); `Role`, `Content`
   (`Message`); `PerRequestMaxMicroUSD`, `PerRunMaxMicroUSD`,
   `PerRequestMaxTokens`, `PerRunMaxTokens`, `MaxRetries`,
   `DowngradeOnCap` (`BudgetPolicy`).
3. **Fixture wrapper fields** come from the brief: `seed`, `synthetic`,
   `scenarios`, `scenario_id`, `concurrent`, `requests`, `Request`,
   `validator`, `provider_script`, `expected`, `expected_exit_code`,
   `invalid_input`, and the Wave 1 `invariants` extension documented below.

The result is a Wave 1 fixture convention, not a v2 contract.

## Common schema

### `tiers.json`

```json
{
  "seed": 42,
  "synthetic": true,
  "tiers": [
    {
      "tier": "fast",
      "input_micro_usd_per_million": 200000,
      "cached_input_micro_usd_per_million": 50000,
      "output_micro_usd_per_million": 800000,
      "base_latency_ms": 20,
      "jitter_ms": 10
    }
  ]
}
```

Prices are microdollars per `1,000,000` tokens. `base_latency_ms` and
`jitter_ms` are non-negative integers. Tiers are ordered `fast`,
`balanced`, `frontier`.

| Tier | Input (microUSD / 1M) | Cached input | Output | Base latency (ms) | Jitter (ms) |
| --- | ---: | ---: | ---: | ---: | ---: |
| `fast` | 200000 | 50000 | 800000 | 20 | 10 |
| `balanced` | 1000000 | 250000 | 4000000 | 60 | 20 |
| `frontier` | 5000000 | 1250000 | 15000000 | 150 | 0 |

### `ledger.jsonl`

One `RoutingRecord` per line, using the v2 JSON tags. The samples are
success (a fast request with no cached tokens), fallback (a validator
failure that succeeded on balanced) and failure (`ErrBudgetExceeded` after
provider usage exceeded the reservation). `failure_reason` is `""` on
success and the error name otherwise.

### Scenario files

`benchmark.json`, `retries.json`, `budgets.json` and `invalid.json` share:

```json
{
  "seed": 42,
  "synthetic": true,
  "scenarios": [ /* Scenario */ ]
}
```

A **Scenario** has:

- `scenario_id`: string, unique within the file.
- `concurrent`: boolean.
- `BudgetPolicy`: object using the exported Go field names.
- `requests`: array of **RequestEntry** (empty when `invalid_input` targets
  `tiers` or `document`).
- `expected_exit_code`: integer. It is the maximum of the request exit
  codes when those are asserted, `1` for concurrent scenarios (at least one
  request must be rejected), and `2` for invalid input.
- `invalid_input` (optional, `invalid.json` only): see below.
- `invariants` (optional, concurrent scenarios only): a Wave 1 extension
  that records aggregate properties instead of schedule-dependent values.

A **RequestEntry** has:

- `Request`: the request object.
- `validator`: `{"required_content": "<string>"}`.
- `provider_script`: array of scripted provider outcomes, in dispatch order.
- `expected`: the expected routing result.

A **scripted outcome** has:

- `tier`: `fast`, `balanced` or `frontier`.
- `attempt`: 1-based try number across all tries of the request.
- `outcome`: `success`, `timeout`, `http_error` or `validator_failure`.
- `http_status`: integer, or `null` for a timeout.
- `usage`: a `TokenUsage` object, or `null` when the provider reported no
  usage.
- `content`: string. It differs from `validator.required_content` for a
  `validator_failure`.
- `latency_ms`: optional integer. When omitted the seeded formula is used.
  `0` is valid; `null` is not allowed in a valid fixture.

An **expected** object has:

- `status`: always `"INFERRED"`.
- `initial_tier`: tier chosen from difficulty and risk, or `null`.
- `selected_tier`: tier of the last dispatched try, or `null`.
- `fallback_chain`: tiers entered after the initial tier, or `null`.
- `succeeded`: boolean, or `null` when schedule-dependent or unknown.
- `error`: error name, or `null` for success / invalid input.
- `exit_code`: integer, or `null` when schedule-dependent.
- `cost_micro_usd`: integer, or `null`.
- `latency_ms`: integer, or `null`.

### `invalid_input`

`invalid.json` uses two forms:

```json
{"target": "tiers", "raw": "", "tiers": [ /* invalid tier objects */ ]}
```

```json
{"target": "document", "raw": "<malformed JSON document as a string>"}
```

With `target: "tiers"`, `tiers` holds the invalid tier data and `raw` is an
empty string. With `target: "document"`, `raw` holds a malformed JSON
document stored as a string inside an otherwise valid JSON file. Both make
the scenario exit `2`.

### `invariants` (concurrent scenarios)

```json
{
  "binding_cap": "PerRunMaxMicroUSD",
  "binding_cap_value": 3392,
  "reservation_per_request": {"cost_micro_usd": 106, "tokens": 142},
  "max_admitted_requests": 32,
  "admitted_reservations_never_exceed_cap": true,
  "excess_requests": "rejected",
  "final_settled_counters_equal_ledger_totals": true,
  "outstanding_reservations_at_end": 0,
  "report_order": "input"
}
```

## Formulas

### Tokens and money

- `EstimateTokens(text)` is `0` for empty text, otherwise
  `(int64(len(text)) + 3) / 4`, where `len` counts UTF-8 bytes.
- The prompt estimate is the sum of `EstimateTokens` over `SystemPrefix`
  and each message `Content` (14 for the standard fixture request).
- `cached_tokens` is a subset of `input_tokens`.
- Total tokens are `input_tokens + output_tokens`.
- Tier prices are microdollars per `1,000,000` tokens.

```text
numerator = (input_tokens - cached_tokens) * input_micro_usd_per_million
          + cached_tokens * cached_input_micro_usd_per_million
          + output_tokens * output_micro_usd_per_million
cost_micro_usd = ceil(numerator / 1_000_000)
```

The cost of each try is rounded up once, on the combined numerator. Negative
values and overflow are invalid input.

The worst-case reservation before a dispatch is:

```text
numerator = prompt_tokens * tier_input_micro_usd_per_million
          + MaxOutputTokens * tier_output_micro_usd_per_million
reservation_micro_usd = ceil(numerator / 1_000_000)
reservation_tokens    = prompt_tokens + MaxOutputTokens
```

It uses the selected tier's uncached input rate and output rate. For the
standard request (`MaxOutputTokens = 128`) the fast reservation is exactly
`106` microdollars and `142` tokens.

### Latency and percentiles

If a scripted outcome defines `latency_ms`, that fixed non-negative value is
used (a fixed `0` is valid). Otherwise:

```text
h = sha256(decimal seed + "\n" + request_id + "\n" + tier + "\n" + decimal attempt)
LatencyMs = base_latency_ms + int64(binary.BigEndian.Uint64(h[:8]) % uint64(jitter_ms + 1))
```

Each `\n` is one actual newline byte. A routing record's `latency_ms` is the
sum across its tries. `frontier` has zero jitter, so its seeded latency is
always `150`.

For `n` samples sorted ascending as `x[0..n-1]`, nearest rank returns
`x[ceil(p*n/100) - 1]` for `p = 50` and `p = 95`. An empty sample reports
`null` in JSON and `n/a` in Markdown. Benchmark reports sort entries by input
order.

### Always-frontier baseline

The always-frontier baseline replays the same provider script and the same
`BudgetPolicy` with independent budget counters while always selecting
`frontier`, the most expensive tier. It never shares reservations or settled
spend with the routed run, and it does not change the routed scenario's
expected values. Because `frontier` is the most expensive tier, the baseline
is expected to admit fewer requests under the same caps. Baseline numbers
are a report comparison and are not embedded in these fixtures.

## Conventions (Wave 1, INFERRED, OPEN for Wave 2)

### Routing

- **Initial tier** (OPEN): `frontier` if `Difficulty` or `Risk` is `high`;
  otherwise `balanced` if either is `medium`; otherwise `fast`.
- **Retries** (OPEN): `MaxRetries` is the number of retries on one tier
  before escalating. Escalation order is `fast`, `balanced`, `frontier`.
- **Attempts**: tries are numbered from `1` and increase across all tries of
  one request. The v2 contract does not define the first value; this is a
  Wave 1 fixture convention.
- **`fallback_chain`**: every tier entered after the initial tier, including
  escalation and downgrade targets. A tier that is only considered and then
  rejected by the budget is not recorded (OPEN).
- **Validator failure**: a validator failure escalates upward immediately
  instead of consuming the remaining retries on the current tier (OPEN).
- **`selected_tier`**: the tier of the last dispatched try (the tier that
  succeeded or produced the final error), or `null` when nothing was
  dispatched.
- **Failed try without usage**: the full reservation is charged (cost and
  tokens). Reservation tokens are recorded as input = prompt estimate,
  cached = 0, output = `MaxOutputTokens`.
- **Failed try with usage**: the actual usage cost is charged.
- **Usage above reservation**: actual usage is recorded and the request
  returns `ErrBudgetExceeded`.

### Budgets

- The effective per-request spend cap is the lower of
  `Request.MaxCostMicroUSD` and `BudgetPolicy.PerRequestMaxMicroUSD`.
- A reservation is checked against that cap, `PerRequestMaxTokens`,
  `PerRunMaxMicroUSD` and `PerRunMaxTokens` before every dispatch, retry and
  fallback. Per-request counters are cumulative across tries of one request;
  per-run counters are cumulative across the scenario. v2 defines the
  per-request cap as cumulative: the request's cumulative usage plus the new
  reservation stays within `PerRequestMaxMicroUSD`,
  `Request.MaxCostMicroUSD` and `PerRequestMaxTokens`.
- Each scenario starts with fresh budget counters.
- A rejected request returns `ErrBudgetExceeded` with exit `1`. Rejection is
  terminal (no retry).
- If nothing was dispatched, the full reservation is released and the
  request costs `0` with latency `0`. If an earlier try was dispatched, its
  charges are kept and the request still returns `ErrBudgetExceeded`.
- **Downgrade** (OPEN): when `DowngradeOnCap` is true, cheaper tiers are
  tried in descending order (`frontier` -> `balanced` -> `fast`). The first
  tier whose reservation fits is dispatched, recorded in `fallback_chain`,
  and becomes the working tier for the rest of the request with the retry
  count reset.
- If no cheaper tier fits, the request is rejected as above.

### Concurrency

Concurrent scenarios do not simulate a schedule. Individual request
outcomes depend on scheduling, so `selected_tier`, `succeeded`, `exit_code`,
`cost_micro_usd` and `latency_ms` are `null` in each expected object (and
`error` is `null` because no error is asserted). The aggregate invariants
are:

- admitted reservations never exceed the cap;
- excess requests are rejected or downgraded;
- final settled counters equal the ledger totals;
- there are no outstanding reservations at the end;
- reports preserve input order.

In both concurrent fixtures every admitted request settles exactly at its
reservation, so at most `32` requests can be admitted and the rest are
rejected. Which requests those are is schedule-dependent and therefore not
asserted per request.

## Nulls

- `expected.* = null`: schedule-dependent (concurrent scenarios) or not
  defined because the input is invalid and was rejected before dispatch.
- `expected.error = null`: success, invalid input, or an unasserted
  concurrent outcome.
- `provider_script[].http_status = null`: timeout.
- `provider_script[].usage = null`: the provider reported no usage; the full
  reservation is charged.
- `invalid_input.raw = ""`: the invalid data is in `tiers`, not a document.
- An empty percentile sample is `null` in JSON and `n/a` in Markdown.

## Exit codes

| Condition | Error | Exit code |
| --- | --- | --- |
| Pass | none | `0` |
| Timeout, HTTP `429`, or HTTP `5xx` after all retries and tiers | `ErrEscalatedUnresolved` | `1` |
| Spend or token cap hit | `ErrBudgetExceeded` | `1` |
| Constraint lost or altered during compaction | `ErrConstraintViolation` | `1` |
| Artifact reference collision | `ErrArtifactCollision` | `1` |
| Corrupt or missing artifact | `ErrArtifactCorrupt` | `2` |
| Usage error, invalid input, or I/O error | none named | `2` |

Exit `2` wins when both a `1` condition and a `2` condition occur. The
`invalid-budget-and-invalid-input` scenario relies on that rule.


## Scenario summary

Every row is INFERRED. Exit code is the maximum across the scenario's requests.

| File | Scenario | Concurrent | Requests | Expected exit | Expected result (INFERRED) |
| --- | --- | :---: | ---: | ---: | --- |
| `benchmark.json` | `difficulty-risk-matrix` | no | 9 | 0 | `req-001`: success on `fast`; `req-002`: success on `balanced`; `req-003`: success on `frontier`; `req-004`: success on `balanced`; `req-005`: success on `balanced`; `req-006`: success on `frontier`; `req-007`: success on `frontier`; `req-008`: success on `frontier`; `req-009`: success on `frontier` |
| `retries.json` | `timeout-retry-success` | no | 1 | 0 | `req-101`: success on `fast` |
| `retries.json` | `http-429-retry-success` | no | 1 | 0 | `req-102`: success on `fast` |
| `retries.json` | `escalate-fast-balanced-frontier` | no | 1 | 0 | `req-103`: success on `frontier` |
| `retries.json` | `validator-failure-escalates` | no | 1 | 0 | `req-104`: success on `balanced` |
| `retries.json` | `exhausted-retries-and-tiers` | no | 1 | 1 | `req-105`: `ErrEscalatedUnresolved` (frontier) |
| `retries.json` | `usage-above-reservation` | no | 1 | 1 | `req-106`: `ErrBudgetExceeded` (fast) |
| `budgets.json` | `per-request-spend-exact-cap` | no | 1 | 0 | `req-b-001`: success on `fast` |
| `budgets.json` | `per-request-spend-one-above-cap` | no | 1 | 1 | `req-b-002`: `ErrBudgetExceeded` (no dispatch) |
| `budgets.json` | `per-request-tokens-exact-cap` | no | 1 | 0 | `req-b-003`: success on `fast` |
| `budgets.json` | `per-request-tokens-one-above-cap` | no | 1 | 1 | `req-b-004`: `ErrBudgetExceeded` (no dispatch) |
| `budgets.json` | `per-run-spend-exact-cap` | no | 1 | 0 | `req-b-005`: success on `fast` |
| `budgets.json` | `per-run-spend-one-above-cap` | no | 1 | 1 | `req-b-006`: `ErrBudgetExceeded` (no dispatch) |
| `budgets.json` | `per-run-tokens-exact-cap` | no | 1 | 0 | `req-b-007`: success on `fast` |
| `budgets.json` | `per-run-tokens-one-above-cap` | no | 1 | 1 | `req-b-008`: `ErrBudgetExceeded` (no dispatch) |
| `budgets.json` | `request-max-cost-exact-cap` | no | 1 | 0 | `req-b-009`: success on `fast` |
| `budgets.json` | `request-max-cost-below-policy-cap` | no | 1 | 1 | `req-b-010`: `ErrBudgetExceeded` (no dispatch) |
| `budgets.json` | `downgrade-on-cap-to-fast` | no | 1 | 0 | `req-b-011`: success on `fast` |
| `budgets.json` | `downgrade-no-cheaper-tier-fits` | no | 1 | 1 | `req-b-012`: `ErrBudgetExceeded` (no dispatch) |
| `budgets.json` | `downgrade-frontier-skips-balanced` | no | 1 | 0 | `req-b-013`: success on `fast` |
| `budgets.json` | `cap-blocks-retry` | no | 1 | 1 | `req-b-014`: `ErrBudgetExceeded` (fast) |
| `budgets.json` | `cap-blocks-fallback` | no | 1 | 1 | `req-b-015`: `ErrBudgetExceeded` (fast) |
| `budgets.json` | `downgrade-after-blocked-retry` | no | 1 | 0 | `req-b-016`: success on `fast` |
| `budgets.json` | `concurrent-per-run-spend-cap` | yes | 40 | 1 | 40 requests: schedule-dependent (null); see `invariants` |
| `budgets.json` | `concurrent-per-run-token-cap` | yes | 36 | 1 | 36 requests: schedule-dependent (null); see `invariants` |
| `invalid.json` | `invalid-negative-tier-prices` | no | 0 | 2 | invalid `tiers` input; exit 2 |
| `invalid.json` | `invalid-negative-base-latency` | no | 0 | 2 | invalid `tiers` input; exit 2 |
| `invalid.json` | `invalid-negative-jitter` | no | 0 | 2 | invalid `tiers` input; exit 2 |
| `invalid.json` | `invalid-malformed-document` | no | 0 | 2 | invalid `document` input; exit 2 |
| `invalid.json` | `invalid-negative-request-max-cost` | no | 1 | 2 | `req-i-001`: invalid input (exit 2) |
| `invalid.json` | `invalid-negative-spend-caps` | no | 1 | 2 | `req-i-002`: invalid input (exit 2) |
| `invalid.json` | `invalid-negative-token-caps` | no | 1 | 2 | `req-i-003`: invalid input (exit 2) |
| `invalid.json` | `invalid-negative-usage-input` | no | 1 | 2 | `req-i-004`: invalid input (exit 2) |
| `invalid.json` | `invalid-negative-usage-output` | no | 1 | 2 | `req-i-005`: invalid input (exit 2) |
| `invalid.json` | `invalid-cached-exceeds-input` | no | 1 | 2 | `req-i-006`: invalid input (exit 2) |
| `invalid.json` | `invalid-negative-latency` | no | 1 | 2 | `req-i-007`: invalid input (exit 2) |
| `invalid.json` | `invalid-unknown-difficulty` | no | 1 | 2 | `req-i-008`: invalid input (exit 2) |
| `invalid.json` | `invalid-unknown-risk` | no | 1 | 2 | `req-i-009`: invalid input (exit 2) |
| `invalid.json` | `invalid-cost-overflow` | no | 1 | 2 | `req-i-010`: invalid input (exit 2) |
| `invalid.json` | `invalid-token-overflow` | no | 1 | 2 | `req-i-011`: invalid input (exit 2) |
| `invalid.json` | `invalid-budget-and-invalid-input` | no | 1 | 2 | `req-i-012`: invalid input (exit 2) |

## OPEN items for Wave 2 review

1. The exact difficulty/risk -> initial tier mapping.
2. Whether a budget-blocked fallback target belongs in `fallback_chain`.
3. Whether a downgrade persists for the rest of the request.
4. `selected_tier` when nothing is dispatched.
5. Concurrent scheduling semantics (admission order, cancellation, report
   aggregation).

## Regeneration

The fixture set is produced by generator scripts kept outside the
repository: `gen_routing_a.py` (tiers, benchmark, retries, ledger),
`gen_routing_b.py` (budgets, invalid, README, SHA256SUMS) and
`gen_routing.py`, which runs both. `gen_routing.py <output_root>`
regenerates the whole directory, writing `README.md` and `SHA256SUMS` last.
`gen_routing_b.py <output_root>` regenerates only the Task 2 files and must
run after `gen_routing_a.py`.
