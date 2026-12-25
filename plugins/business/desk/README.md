# Deterministic Business Desk (`aboard.business.desk@1.0.0`)

Pure Go `1.27.2` standard-library + locked `pluginsdk/v2@v2.4.0` (`aboard.tool/2`) plugin providing deterministic business desk page definitions, strict field validation, default settings handling, and result evaluation without touching Host SQLite storage, authorization, or workspace files.

## Supported Templates

1. `guest.v1` (`pageKey: "guest.v1"`): 读书会分桌 — round-robin regular assignment, least-loaded newcomer seating, utilization calculation, and printable seating sheet (`draft` / `seat`).
2. `xianyu.v1` / `xianyu.v2` (`pageKey: "market.listing.v1"`): 数码上架台 — exact integer-cent cost/shipping/fees/profit pricing, below-target/loss warnings, disclosure consistency checks, public buyer copy without leaking private cost or profit, and default settings (`draft` / `approve` / `settings`).

## Actions

1. `business.desk.page`: Looks up the `DeskPage` schema for `templateKey`. Returns `{ found, pageKey, pageJson }` (`found: false` with empty strings if no desk module matches).
2. `business.desk.evaluate`: Validates and evaluates `actionKey` against `valuesJson` (`[{"key":"...","value":"..."}]`) for `templateKey`. Domain validation issues are returned inside `{ valid: false, issuesJson, valuesJson, ... }`; malformed JSON, unknown template/action, duplicate keys, or unknown keys fail closed via protocol reject.
