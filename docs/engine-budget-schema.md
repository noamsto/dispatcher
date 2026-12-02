# Engine Budget Cache Schema

Frozen reference for `engine-budget.json`, the engine usage cache written by `adapters/core/refresh-budget.sh`. The machine-checkable form is [`engine-budget.schema.json`](engine-budget.schema.json) (JSON Schema draft 2020-12); `tests/refresh-budget.bats` validates a real stubbed run and three golden fixtures against it.

## Location and Freshness

- Path: `${XDG_DATA_HOME:-$HOME/.local/share}/crew/engine-budget.json`, written atomically (temp file plus `mv`).
- `fetched_epoch` is the freshness stamp. `budget-gate.sh` treats a cache older than 2h, or more than 300s in the future, as unknown, never as clear.
- The `local:` slot lines `refresh-budget` prints to stdout after the write are **not** in the file.
- `refresh-budget --report --json` is a different document (a rendering of this cache) and is not covered here.

## Versioning

| Item                  | Policy                                                                                                            |
| --------------------- | ----------------------------------------------------------------------------------------------------------------- |
| `schema_version`      | Integer, currently `1`. Required in every cache written by this producer.                                         |
| Additive change       | A new optional field keeps the version.                                                                           |
| Breaking change       | Removing or retyping a field, or changing its meaning, bumps `schema_version`.                                    |
| Producer is strict    | The schema sets `additionalProperties: false`, so an undocumented new field fails the producer test.              |
| External consumers    | Such as tmux-og: refuse an unknown major `schema_version`; accept an absent one as a pre-v1 cache.                |
| In-repo shell readers | `budget-gate.sh` and `dispatch.sh` only ignore unknown keys and refuse nothing; they never read `schema_version`. |

Consumers must ignore unknown keys.

### Consumers

- `crew/internal/fleet/load.go`
- `crew/internal/rosterrender/budget.go`
- `crew/internal/stall/budget.go`
- `adapters/core/budget-gate.sh`
- `adapters/core/dispatch.sh`: pi monthly-target, Anthropic credit and Gemini admission checks (`_pi_month_target`, `_anthropic_credits`, Gemini), and the claude-blind warning; reads `engines.pi.anthropic` `balance_usd`/`starts_at`/`resets_at` and `engines.pi.gemini.target_usd`
- `adapters/core/dispatcher-hook.sh`: mtime only, to decide when to refresh
- `refresh-budget` `report` (reads the cache with no probing)

## Top Level

| Field            | Type      | Description                                                                         |
| ---------------- | --------- | ----------------------------------------------------------------------------------- |
| `schema_version` | `1`       | Schema major version.                                                               |
| `fetched_at`     | `string`  | UTC ISO-8601 time of the write.                                                     |
| `fetched_epoch`  | `integer` | Unix epoch seconds of the write.                                                    |
| `engines`        | `object`  | Keys `claude`, `codex`, `cursor`, `pi`, and optional `agy`; each an object or null. |

Units: times are epoch seconds, percentages are 0-100 (may exceed 100), money is USD. An engine that is `null` is **unknown** (its probe failed or never ran), never free.

## Windows

`windows` maps a name to `{used_pct, resets_at, starts_at?, reset_source?}`.

| Field          | Type              | Description                                                                                                                                                                      |
| -------------- | ----------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `used_pct`     | `number`          | Percent used.                                                                                                                                                                    |
| `resets_at`    | `integer \| null` | Epoch of the next reset; null when unknown.                                                                                                                                      |
| `starts_at`    | `integer \| null` | Window start; only cursor and pi `month` windows.                                                                                                                                |
| `reset_source` | `"month"`         | Present when a weekly `resets_at` was capped at the engine's monthly reset (`windows.month.resets_at`, or codex's `limit_reached.individual_resets_at`); in practice only codex. |

Window names: `5h`, `1d`, `7d`, `7d_opus`, `7d_sonnet`, `other`, `unknown`, `month`. Codex names windows from their duration (`unknown` when the duration is missing); `7d_opus` and `7d_sonnet` are claude only; `month` is cursor and pi only.

## Engines

### `claude`

| Field           | Type                                             | Description                             |
| --------------- | ------------------------------------------------ | --------------------------------------- |
| `source`        | `oauth_usage \| statusline_cache \| pane_scrape` | Which probe tier answered.              |
| `plan_type`     | `null`                                           | Always null; the tier is unknowable.    |
| `credits_cover` | `boolean \| null`                                | Null for the statusline and pane tiers. |
| `windows`       | `windows`                                        | `5h`, `7d`, `7d_opus`, `7d_sonnet`.     |

### `codex`

| Field           | Type             | Description                          |
| --------------- | ---------------- | ------------------------------------ |
| `source`        | `"app-server"`   | Probe.                               |
| `credits_cover` | `boolean`        | `credits.hasCredits`, default false. |
| `plan_type`     | `string \| null` | Plan name.                           |
| `windows`       | `windows`        | Named by duration.                   |
| `limit_reached` | `object`         | All seven keys always present.       |

`limit_reached` keys, each nullable: `ordinary_usage_allowed` (boolean), `rate_limit_reached_type` (string), `spend_control_reached` (boolean), `credits_unlimited` (boolean), `credits_balance` (string or number), `individual_remaining_percent` (number), `individual_resets_at` (integer).

### `cursor`

| Field           | Type                          | Description                                               |
| --------------- | ----------------------------- | --------------------------------------------------------- |
| `source`        | `"usage_summary"`             | Probe.                                                    |
| `plan_type`     | `string \| null`              | Plan name.                                                |
| `credits_cover` | `boolean`                     | On-demand room remains.                                   |
| `unlimited`     | `boolean`                     | Unlimited plan; `windows` is then `{}`.                   |
| `windows`       | `windows`                     | `month` only.                                             |
| `limit_reached` | `{reason, resets_at} \| null` | Set at 100% plan usage or an exhausted on-demand block.   |
| `spend`         | `{used_usd, limit_usd}`       | Optional; only when both plan dollar figures are numbers. |

### `pi`

OpenRouter fields appear only when the key probe succeeded. Otherwise `pi` is an object holding just `anthropic` and/or `gemini` (so `source` is optional), or null.

| Field                     | Type                          | Description                                   |
| ------------------------- | ----------------------------- | --------------------------------------------- |
| `source`                  | `"openrouter_key"`            | Present with the fields below.                |
| `spend_usd`               | `number`                      | Month-to-date spend.                          |
| `target_usd`              | `number \| null`              | Monthly target.                               |
| `target_source`           | `config \| key_limit \| null` | Where the target came from.                   |
| `elapsed_pct`             | `number`                      | Percent of the UTC month elapsed.             |
| `projected_month_end_usd` | `number \| null`              | Null in the first day of the month.           |
| `key_limit_usd`           | `number \| null`              | The key's own credit limit.                   |
| `key_limit_remaining_usd` | `number \| null`              | Remaining under that limit.                   |
| `limit_reset`             | `string \| null`              | The key's limit reset cadence.                |
| `limit_reached`           | `{reason} \| null`            | Set when the key's credit limit is exhausted. |
| `starts_at`, `resets_at`  | `integer`                     | UTC month bounds.                             |
| `windows`                 | `windows`                     | `month` only, and only when a target exists.  |
| `anthropic`               | `object`                      | Optional credit grant estimate, below.        |
| `gemini`                  | `object`                      | Optional Gemini month estimate, below.        |

`pi.anthropic`: `balance_usd`, `spent_usd`, `remaining_usd` (numbers), `spend_source` (`cost_report` or `sessions`), `used_pct`, `starts_at`, `resets_at`, `expired` (boolean).

`pi.gemini`: `target_usd`, `spent_usd`, `remaining_usd`, `used_pct` (numbers), `starts_at`, `resets_at` (integers).
