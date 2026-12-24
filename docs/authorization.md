# 当前授权记录

## 仓库架构重构、协议 v2.4.0 升级与 `v2.0.0` 双平台正式发版 (`repo-restructure-and-release-v2-20261225`)

- **批准来源**：用户在 2026-12-25 审阅并批准《Aboard 插件协议与 `aboard-plugins` 仓库架构重构方案》并确认 4 项设计决策：
  1. **开源许可证**：全仓与 10 个官方核心能力插件统一采用 `Apache-2.0`，根目录补齐正式 `LICENSE` 与 `NOTICE`。
  2. **三层协议升级**：消费 `pluginsdk/v2@v2.4.0`（统一四大能力域契约为 `aboard.{workflow-runtime,workflow-studio,knowledge-runtime,agent-runtime}/1`、纯域插件省略空 `actions`、构建期 `-platform` 注入）；`market.json` 升级为 `version: 2` 由 `plugin.meta.json` + `manifest.json` 100% 自动汇聚生成；`release/plugins.json` 按 `(id, version, platform)` 记录各自不可变 `releaseTag` 与 SHA-256。
  3. **仓库重构与历史清理**：清理全部早期 v1 合成示例、旧锁与碎片脚本，统一收敛至 `plugins/{agent,workflow,knowledge}/<slug>/`、`sdk/`、`templates/plugin-starter/`、`skills/aboard-plugin-author/` 与 `tools/plugin_ctl.py`。
  4. **远端推送与 GitHub Release 发布**：构建并验证全部 10 个官方核心插件的 `windows-amd64` + `linux-amd64` 共 20 个正式安装包，推送 `abworks-dev/aboard-plugins` `main` 分支并发布首个正式 GitHub Release `v2.0.0`。

## 资源市场 P2：`market.json` v2 结构化版本历史与兼容性字段扩展 (`market-ux-p2-cross-repo-20261225`)

- **批准来源**：用户在 2026-12-25 明确授权推进资源市场 P2 跨仓改造并一并扩展 `aboard-plugins/market.json`。
- **实施范围**：扩展 `tools/plugin_ctl.py` 与 `tools/test_plugin_ctl.py`，从各插件的 `manifest.json`、`plugin.meta.json` 与 `CHANGELOG.md` 严格校验并自动汇聚 `changelog`、`updatedAt`、`compatibility`（`pluginFormat` + `platformSdk`）与结构化 `versions`（版本号、日期、变更要点）至根目录 `market.json`（保持 `version: 2` 且零漂移校验通过）。
- **边界保持**：不改动已发布插件源码、不可变 `release/plugins.json` 账本与冻结安装包。

## 插件套装（Phase A–C）：声明式套装清单、`market.json` 汇聚与离线套装导出 (`plugin-packs-phase-abc-20261225`)

- **批准来源**：用户在 2026-12-25 授权实施三仓插件套装 Phase A–C 方案，并在 `aboard-plugins` 落地 Phase A 声明式套装清单、Phase B 零网络离线套装导出工具，以及基于 `origin/main` 干净工作树的隔离提交与推送（仅包含 P2 元数据与 Phase A–B 套装改动，不触碰主工作树中其他并行会话未提交改动、不创建 Tag 或 Release）。
- **实施范围**：
  1. 在 `packs/` 新增纯清单声明式套装描述符 [`packs/knowledge-local.pack.json`](../packs/knowledge-local.pack.json)（`aboard.pack.knowledge-local`）与 [`packs/agent-workflow-suite.pack.json`](../packs/agent-workflow-suite.pack.json)（`aboard.pack.agent-workflow-suite`），采用能力槽位（`domain` + `contract`）与推荐/可选模型，绝不在 `market.json` 中内嵌二进制；
  2. 扩展 `tools/plugin_ctl.py`：严格校验 `packs/*.pack.json`（套装 ID 唯一性、分类与标签合法性、槽位 ID 唯一性、`role` 合法性、所引用插件存在且能力域与契约精确匹配、同槽位/同套装内无重复插件 ID），将校验通过的 `packs` 汇聚入根目录 `market.json`（保持 `version: 2`、`kind: "plugins"` 且零漂移校验覆盖 `packs`）；新增零网络命令 `export-offline-pack` 按 `release/plugins.json` 逐包核验精确文件名、字节大小与 SHA-256，原子导出已验 ZIP、`pack-manifest.json` 与 `SHA256SUMS`（缺失或摘要不匹配时拒绝且不留残缺目录）；
  3. 扩展 `tools/test_plugin_ctl.py` 与 `README.md`，覆盖正向/负向套装校验、`market.json` 零漂移校验及 `export-offline-pack`（含/不含 `--include-optional` 与缺失/摘要篡改/已撤回版本拒绝）。
- **边界保持**：不改动任何既有插件源码、不可变 `release/plugins.json` 账本及已签名制品，不改动相邻仓库，不创建 Tag 或 GitHub Release。
