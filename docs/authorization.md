# 当前授权记录

## 仓库架构重构、协议 v2.4.0 升级与 `v2.0.0` 双平台正式发版 (`repo-restructure-and-release-v2-20261225`)

- **批准来源**：用户在 2026-12-25 审阅并批准《Aboard 插件协议与 `aboard-plugins` 仓库架构重构方案》并确认 4 项设计决策：
  1. **开源许可证**：全仓与 10 个官方核心能力插件统一采用 `Apache-2.0`，根目录补齐正式 `LICENSE` 与 `NOTICE`。
  2. **三层协议升级**：消费 `pluginsdk/v2@v2.4.0`（统一四大能力域契约为 `aboard.{workflow-runtime,workflow-studio,knowledge-runtime,agent-runtime}/1`、纯域插件省略空 `actions`、构建期 `-platform` 注入）；`market.json` 升级为 `version: 2` 由 `plugin.meta.json` + `manifest.json` 100% 自动汇聚生成；`release/plugins.json` 按 `(id, version, platform)` 记录各自不可变 `releaseTag` 与 SHA-256。
  3. **仓库重构与历史清理**：清理全部早期 v1 合成示例、旧锁与碎片脚本，统一收敛至 `plugins/{agent,workflow,knowledge}/<slug>/`、`sdk/`、`templates/plugin-starter/`、`skills/aboard-plugin-author/` 与 `tools/plugin_ctl.py`。
  4. **远端推送与 GitHub Release 发布**：构建并验证全部 10 个官方核心插件的 `windows-amd64` + `linux-amd64` 共 20 个正式安装包，推送 `abworks-dev/aboard-plugins` `main` 分支并发布首个正式 GitHub Release `v2.0.0`。
