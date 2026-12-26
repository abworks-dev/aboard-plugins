# Distributable Workspace Template Pack (`templates/workspaces/`)

Distributable, data-free workspace template definitions migrated from Host into `aboard-plugins`. Templates describe portable composition entries only; installing code, credentials, workspace data, and execution authority remain outside the template format.

## Files

- `index.json`: Catalog manifest (`aboard.workspace-templates.v1`) recording frozen canonical SHA-256 digests (`contentDigest`), presentation `purpose`, and `entryLabels`. Legacy v1 built-in sample templates (`guest.v1`, `research.v1`, `xianyu.v1`, `xianyu.v2`) have been retired, so `"templates"` is currently `[]`.
- `catalog.go` / `catalog_test.go`: Pure-Go strict schema, DAG dependency, and canonical `contentDigest` validator retained for future distributable workspace templates.

## Frozen `contentDigest` Invariant

Each template's `contentDigest` is the lowercase hex SHA-256 of compact UTF-8 JSON serialized in exact struct field order (`key,id,version,title,entries` and `id,label,provider,contract,requires`, omitting empty optional fields). Presentation metadata (`purpose`) lives exclusively in `index.json` so template digests stay byte-identical to existing Host `ordinary_genesis` records.

## Verification

Run the standalone pure-Go validation suite from this directory:

```bash
go test -count=1 ./...
```
