# External Knowledge Connector & Offline DSL Converter (`aboard.knowledge.connector.external@1.0.0`)

Pure Go `1.27.2` standard-library + locked `pluginsdk/v2@v2.4.0` (`aboard.tool/2`) reference plugin implementing K-011 external knowledge governance and K-015 offline Knowledge DSL conversion (zero direct network access, zero third-party Go dependencies).

## Actions

Note: Per `pluginsdk/v2@v2.4.0` `actionIDPattern` (`^[a-z][a-z0-9]*(?:[.-][a-z][a-z0-9]*)*$`), action IDs use hyphenated names:

1. `external.knowledge.prepare-query`: Fail-closed outbound query builder. Validates pinned `instanceId`, `resourceId`, `workspaceId`, explicit `allowedFieldsJson`, rejects undeclared, credential/secret, and cross-workspace filter fields, and emits a deterministic canonical outbound request JSON + SHA-256 `requestDigest`.
2. `external.knowledge.verify-result`: Validates upstream hits against pinned `instanceId`, `resourceId`, `expectedVersion`, and `allowedSourceIdsJson`. Classifies pinned-version hits as `verifiable_citation` and unversioned hits as `unverified_clue` (never upgrading clues to citations), excluding revoked sources and rejecting version drift.
3. `external.knowledge.convert-dsl`: Offline declarative Knowledge pipeline converter for `dify` and `ragflow` JSON inputs. Emits deterministic per-step diff entries (`mappable`, `rewrite_required`, `vendor_specific`, `unsupported`), strips embedded credentials (`credentialsStripped: true`), and sets `publishBlocked: true` whenever any required step is `unsupported`.
