# n8n External Workflow Adapter (`aboard.workflow.adapter.n8n@1.0.0`)

Pure Go `1.27.2` standard-library + locked `pluginsdk/v2@v2.4.0` (`aboard.tool/2`) plugin adapting a Host-approved n8n production workflow publication. Host remains sole owner of DPAPI secret storage, workspace binding records, authorization re-checks, and single-consumption guards.

## Actions

1. `workflow.n8n.check-publication`: Verifies the pinned `workflowId`, `versionId`, active status, POST `webhookPath` auth mode, and `resultNode` against `/api/v1/workflows/{workflowId}`. Returns `{ outcome: "ok" | "version_drift" | "unavailable", active, versionMatched }`.
2. `workflow.n8n.dispatch-order`: Re-verifies the publication and dispatches `{ operationId, quantity, unitPriceCents, discountCents }` once to `/webhook/{webhookPath}`. Returns `{ outcome: "dispatched" | "version_drift" | "unknown" | "unavailable", executionId }`.
3. `workflow.n8n.lookup-order`: Read-only verification of `/api/v1/executions/{executionId}?includeData=true` checking execution/workflow/version identity, status mapping, strict 4096-byte allowlisted result JSON (`operationId`, `amountCents`), and exact arithmetic match. Returns `{ outcome: "ready" | "pending" | "failed" | "unknown", operationId, amountCents, formattedAmount }`.

## Security Guarantees

- Accepts only `https://` prefixes (with mandatory non-empty `webhookKey`) or literal loopback IP prefixes (`127.0.0.1` / `::1`); rejects userinfo, query, fragment, opaque URLs, encoded/traversal path segments, whitespace/CRLF, and `apiKey == webhookKey`.
- Disables HTTP redirects (`http.ErrUseLastResponse`) and keep-alives; enforces bounded responses (64 KiB webhook, 1 MiB API) with strict duplicate-key, BOM, NUL, and unpaired-surrogate JSON rejection.
- Sends `X-N8N-API-KEY` exclusively to `/api/v1/*` GET endpoints and `X-Aboard-Webhook-Key` exclusively to `/webhook/*` POST endpoints when configured.
