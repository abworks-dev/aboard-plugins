# Eino ADK Agent Runtime v1.1.0 (Host-Mediated Tool Calling)

`aboard.agent.runtime.eino-adk@1.1.0` is an additive v2 `agent.runtime` package on `aboard-agent-runtime/1` (preserving `aboard.agent.runtime.eino-adk@1.0.0` untouched in the parent directory). It uses the exact same locked dependencies (`pluginsdk/agent@v1.0.0`, `pluginsdk/v2@v2.3.0`, `github.com/cloudwego/eino@v0.9.22`, `github.com/eino-contrib/jsonschema@v1.0.3`, zero new third-party modules) and adds Host-mediated business tool calling (`workspaceBusinessTools: true`).

## Capabilities & Security Boundaries

- Advertises `multiTurn`, `hostModelGateway`, `workspaceBusinessTools`, `controlledCancellation`, and `hostHistoryRecovery` (`streamingDelivery: false`, `physicalEndObservation: false`).
- Supports all 5 typed Host business tools over `runtimeToolRequest` / `hostToolResult`:
  - `read_resource_version`
  - `search_knowledge`
  - `calculate`
  - `query_business_state`
  - `propose_resource_change`
- Registers **only** the authorized subset declared in `hostRunStart.start.definition.tools` (rejects duplicate or unknown tool permissions).
- Runs Eino ADK `ChatModelAgent` with `ExecuteSequentially: true`, strict input/history projection verification on every model step, first-error latching across sequential tool batches, exact `protocol.ValidateJSON` + JSON equality checks on tool arguments, and strict enforcement of `AgentModelStepLimit` (20), `AgentToolCallLimit` (64), and `AgentContextMaxBytes` (131072).
- Never executes tools locally, holds no provider credentials/network clients/filesystem ports, never feeds `rejected`/`unknown` tool results into dependent model steps, and honors `hostCancel` during both model and tool waits.

## Offline Build & Native Process Probes

```powershell
python -B build.py `
  --go PATH_TO_GO_1_27_2 `
  --agent-sdk pluginsdk-agent-v1.0.0.zip `
  --platform-sdk pluginsdk-v2.3.0.zip `
  --module-proxy PATH_TO_FILE_PROXY `
  --platform windows-amd64 `
  --out WINDOWS_OUTPUT

python -B build.py `
  --go PATH_TO_GO_1_27_2 `
  --agent-sdk pluginsdk-agent-v1.0.0.zip `
  --platform-sdk pluginsdk-v2.3.0.zip `
  --module-proxy PATH_TO_FILE_PROXY `
  --platform linux-amd64 `
  --out LINUX_OUTPUT
```

Run compiled native probes against the extracted packaged worker:
- Windows: `$env:ABOARD_EINO_WORKER = (Resolve-Path .\worker.exe).Path; .\probe.test.exe -test.v -test.count=1`
- Linux (or WSL): `ABOARD_EINO_WORKER="$PWD/worker" ./probe.test -test.v -test.count=1`
