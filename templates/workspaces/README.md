# Distributable Workspace Template Pack (`templates/workspaces/`)

Distributable, data-free workspace template definitions migrated from Host into `aboard-plugins`. Templates describe portable composition entries only; installing code, credentials, workspace data, and execution authority remain outside the template format.

## Files

- `index.json`: Catalog manifest recording frozen canonical SHA-256 digests (`contentDigest`), presentation `purpose`, and `entryLabels`.
- `guest.v1.json`: 读书会分桌 (`02f12b64-bb94-40e4-8011-8b905ab01b71`, version `1`).
- `research.v1.json`: 资料研读 (`e5b366f7-82ad-4790-bf16-4e97c2a613da`, version `1`).
- `xianyu.v1.json`: 闲鱼运营 (`767d67f3-0bc6-4123-9d71-9543eb43fd19`, version `1`).
- `xianyu.v2.json`: 闲鱼运营 (`767d67f3-0bc6-4123-9d71-9543eb43fd19`, version `2`).

## Frozen `contentDigest` Invariant

Each template's `contentDigest` is the lowercase hex SHA-256 of compact UTF-8 JSON serialized in exact struct field order (`key,id,version,title,entries` and `id,label,provider,contract,requires`, omitting empty optional fields). Presentation metadata (`purpose`) lives exclusively in `index.json` so template digests stay byte-identical to existing Host `ordinary_genesis` records.

## Verification

Run the standalone pure-Go validation suite from this directory:

```bash
go test -count=1 ./...
```
