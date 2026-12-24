# Workflow Studio worker

This Windows amd64 package contributes `workflow.studio` with contract `workflow.engine.v1`. The worker uses the existing Eino scheduler and the public typed Engine protocol `aboard.workflow-engine/1` for `flow/1` graphs. The handshake uses provider `workflow.studio` and the v2 package ID and version. The worker receives node identifiers and scoped signals and returns the scheduler state and cursor.

Build with Go 1.27.3 for Windows amd64, Python 3.9 or later, the two public SDK ZIPs pinned by the builder, and a local Go file proxy containing the Eino dependencies. Copy the Eino author tree and both SDK exports into a standalone directory to reproduce without adjacent repositories. Run the following with a new output path.

```powershell
python -B workflows/eino/studio/build.py `
    --typed-sdk-zip .\sdk\pluginsdk-v0.12.0.zip `
    --platform-sdk-zip .\sdk\pluginsdk-v2.3.0.zip `
    --module-proxy "$(go env GOMODCACHE)\cache\download" `
    --out .\.data\logs\studio-package
```

The builder stages each build in its own empty Go caches, verifies both SDK archives, runs the SDK packer and validator, and exercises the executable extracted from each resulting ZIP via the typed client. Both runs must agree byte for byte. The output includes the v2 package and both the v2 and typed Engine manifests with SHA-256 checksums. The typed manifest is worker provenance. The v2 archive contains the admitted manifest and `worker.exe`.
