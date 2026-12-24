# Workflow DSL Converter & 3-Way Template Merge (`aboard.workflow.converter.dsl@1.0.0`)

Pure Go `1.27.2` standard-library + locked `pluginsdk/v2@v2.4.0` (`aboard.tool/2`) reference plugin implementing W-014 offline workflow DSL conversion preview and P-017 deterministic portable template 3-way merge (zero direct network access, zero third-party Go dependencies).

## Actions

Note: Per `pluginsdk/v2@v2.4.0` `actionIDPattern` (`^[a-z][a-z0-9]*(?:[.-][a-z][a-z0-9]*)*$`), action IDs use hyphenated names:

1. `workflow.dsl.convert-preview`: Offline declarative workflow DSL converter for `dify`, `coze`, `n8n`, and `langflow`. Produces deterministic per-node mappings (`mapped`, `rewritten`, `unsupported`), strips embedded credentials and webhook secrets (`credentialsStripped: true`), validates graph edge integrity, and sets `publishBlocked: true` whenever any required node is `unsupported`.
2. `template.merge.preview`: Deterministic 3-way merge over `baseJson`, `localJson`, and `upstreamJson` template snapshots. Emits canonical `mergedJson` and explicit `conflictsJson`, while stripping and reporting forbidden carry-over fields (`credentials`, `secrets`, `authorizations`, `workspaceId`, `openEpoch`, `runtimeState`, and related auth/run-state keys) so templates never leak credentials, grants, workspace identity, or live run state.
