# Changelog

## [2.1.0] - 2026-12-25

- 迁出遗留 `pluginsdk@v0.12.0` 与旧 `--manifest` 入口，全面切换至跨平台独立标准库领域 SDK `pluginsdk/studio@v1.0.0`。
- 移除进程内 `windows-amd64` 平台硬编码，实现 `windows-amd64` 与 `linux-amd64` 双平台原生对等握手与图编排执行。

## [2.0.0] - 2026-12-25

- 迁移至标准对称插件路径 `plugins/workflow/studio`，开源许可证统一为 `Apache-2.0`。
- 升级至 `pluginsdk v2.4.0` 与统一领域契约 `aboard.workflow-studio/1`，提供 `windows-amd64` 与 `linux-amd64` 双平台离线可复现安装包。
