# 当前授权记录

## macOS 四平台插件构建、SDK `v2.5.0` 同步与 `macos-15` 真机 CI（`macos-four-platforms-wave4e-20261226`）

- **批准来源**：用户在 2026-12-26 授权推进 Wave 4D + Wave 4E，扩展官方插件仓支持四平台（`windows-amd64`、`linux-amd64`、`darwin-arm64`、`darwin-amd64`）与 Apple Silicon `macos-15` 真机 CI。
- **实施范围**：
  1. 经 `tools/sync-sdk.py` 接收并锁定 Host 导出的 `github.com/abworks-dev/aboard-host/pluginsdk/v2@v2.5.0`（`sdk/pluginsdk-v2.5.0.zip`，SHA-256 `65655377aa4b38df37f195085ce039465761ff5dbc7806429d93bfe36ab8cf76`），离线刷新受影响插件 `go.mod`/`go.sum` 与 `templates/plugin-starter/`；
  2. 扩展 `tools/plugin_ctl.py` 与 `tools/test_plugin_ctl.py` 支持四平台白名单与 `v2.4.0`/`v2.5.0` SDK 版本校验，升级全部 20 个官方插件 `plugin.meta.json` 声明四平台与 `platformSdk: "v2.5.0"` 并重新汇聚 `market.json`（零漂移校验通过）；
  3. 扩展 `.github/workflows/check.yml` 在 `reproducible-matrix` 新增 `macos-15` 真机矩阵（覆盖 macOS 原生 Mach-O Worker 探针与 7 插件知识库矩阵探针），同步更新 `release.yml` 与 `sign-and-release.yml`。
- **边界保持**：绝不改写不可变的历史签名账本 `release/plugins.json` 与 `release/plugins.json.sig`（签名账本校验持续通过），保留既有未提交工作，不自行提交、推送或发布。

## 设备连接中心 Phase 1：桌面控台薄桥接包（`device-connectivity-phase1-20261225`）

- **批准来源**：用户在 2026-12-25 拍板按蓝图全链路实施 Phase 1（手机 PWA 伴侣 + Ulanzi Studio / Elgato Stream Deck / OpenDeck 托管槽位薄桥接）。
- **实施范围**：
  1. 在 `bridges/deck-bridge/` 新增零第三方依赖、纯 Apache-2.0 的共享桌面控台薄桥接实现，消费 Host 公开协议 `aboard.deck-bridge/1`（`contracts/device-bridge-v1.json`），支持 `127.0.0.1` 自动发现、显式配对、托管槽位 `SurfaceSlotRender` 高清 SVG 动态键帽渲染、防抖与 `operationId` + `openEpoch` + `slotRevision` 触发上报；
  2. 提供多目标打包脚本 `pack.mjs`，从同一套共享核心打包生成 `.ulanziPlugin`（Ulanzi Studio）、`.streamDeckPlugin`（Elgato Stream Deck）与 OpenDeck 标准插件包及配套 Property Inspector；
  3. 配套离线 Node 自动化集成测试，模拟 Ulanzi/Stream Deck 宿主与 Aboard 本地 Bridge 双向交互并验证正向与负例。
- **边界保持**：不引入 Host 内部源码或私有模块，不改动既有已发布插件与不可变 `release/plugins.json` 账本，不自行提交、推送或发布。

## 统一工作流内核 `workflow/2`（方案 A）与旧工作流引擎插件退役 (`workflow-v2-unification-20261225`)

- **批准来源**：用户在 2026-12-25 拍板采用方案 A（Host 内置跨平台 `workflow/2` 确定性编排内核，能力执行与外部工作流适配器插件化），授权干净清理旧工作流引擎插件。
- **实施范围**：
  1. 从活动插件目录移除已退役的 `plugins/workflow/eino-engine`（6 节点 `workflow.engine`）与 `plugins/workflow/studio`（`workflow.studio`），保留外部工作流工具插件 `plugins/workflow/n8n-adapter` 与 `plugins/workflow/dsl-converter` 以及全部 Agent / Knowledge / Business / Notification 能力插件；
  2. 更新 `packs/agent-workflow-suite.pack.json`（移除已退役槽位并聚焦 `agent.runtime` 与生态能力）、`sdk/sdk-locks.json`（清理退役 SDK 锁）、`tools/plugin_ctl.py` 与测试，重新汇聚 `market.json` 并通过全量 `plugin_ctl.py check`。
- **边界保持**：绝不改写不可变的历史签名账本 `release/plugins.json` 与 `release/plugins.json.sig`，不自行提交、推送或发布。

## 仓库架构重构、协议 v2.4.0 升级与 `v2.0.0` 双平台正式发版 (`repo-restructure-and-release-v2-20261225`)

- **批准来源**：用户在 2026-12-25 审阅并批准《Aboard 插件协议与 `aboard-plugins` 仓库架构重构方案》并确认 4 项设计决策：
  1. **开源许可证**：全仓与 10 个官方核心能力插件统一采用 `Apache-2.0`，根目录补齐正式 `LICENSE` 与 `NOTICE`。
  2. **三层协议升级**：消费 `pluginsdk/v2@v2.4.0`（统一四大能力域契约为 `aboard.{workflow-runtime,workflow-studio,knowledge-runtime,agent-runtime}/1`、纯域插件省略空 `actions`、构建期 `-platform` 注入）；`market.json` 升级为 `version: 2` 由 `plugin.meta.json` + `manifest.json` 100% 自动汇聚生成；`release/plugins.json` 按 `(id, version, platform)` 记录各自不可变 `releaseTag` 与 SHA-256。
  3. **仓库重构与历史清理**：清理全部早期 v1 合成示例、旧锁与碎片脚本，统一收敛至 `plugins/{agent,workflow,knowledge}/<slug>/`、`sdk/`、`templates/plugin-starter/`、`skills/aboard-plugin-author/` 与 `tools/plugin_ctl.py`。
  4. **远端推送与 GitHub Release 发布**：构建并验证全部 10 个官方核心插件的 `windows-amd64` + `linux-amd64` 共 20 个正式安装包，推送 `abworks-dev/aboard-plugins` `main` 分支并发布首个正式 GitHub Release `v2.0.0`。

## 资源市场 P2：`market.json` v2 结构化版本历史与兼容性字段扩展 (`market-ux-p2-cross-repo-20261225`)

- **批准来源**：用户在 2026-12-25 明确授权推进资源市场 P2 跨仓改造并一并扩展 `aboard-plugins/market.json`。
- **实施范围**：扩展 `tools/plugin_ctl.py` 与 `tools/test_plugin_ctl.py`，从各插件的 `manifest.json`、`plugin.meta.json` 与 `CHANGELOG.md` 严格校验并自动汇聚 `changelog`、`updatedAt`、`compatibility`（`pluginFormat` + `platformSdk`）与结构化 `versions`（版本号、日期、变更要点）至根目录 `market.json`（保持 `version: 2` 且零漂移校验通过）。
- **边界保持**：不改动已发布插件源码、不可变 `release/plugins.json` 账本与冻结安装包，不自行提交、推送或发布。

## 开源合规第一步收尾：完整第三方声明、商标政策与 Release 附带分发 (`licensing-compliance-step1-20261225`)

- **批准来源**：用户在 2026-12-25 拍板三仓开源策略为方案 B1（Host `Apache-2.0`、Workbench 应用主体 `AGPL-3.0 + 商业双许可` 且基础子包保持宽松、Plugins 官方核心仓 `Apache-2.0`），并授权先完成第一步低风险收尾。
- **实施范围**：
  1. 补全根目录 `NOTICE`（修正 `eino-contrib/jsonschema` 为 MIT 并保留 `gopkg.in/yaml.v3` 必需的 Canonical Apache-2.0 `NOTICE`）并新增完整 23 模块清单 `THIRD_PARTY_NOTICES.txt`；
  2. 新增 `TRADEMARKS.md` 明确 `Aboard` 商标与 `aboard.*` 官方命名空间保护，并在 `templates/plugin-starter/README.md` 与 `README.md` 写明第三方独立插件可自由采用任意开源或闭源商业许可；
  3. 扩展 `tools/plugin_ctl.py`、`tools/test_plugin_ctl.py` 与 `.github/workflows/release.yml`：校验 `THIRD_PARTY_NOTICES.txt` 与 `TRADEMARKS.md`，在构建产物目录自动复制并在 GitHub Release 随 `.zip` 与 `SHA256SUMS` 一并上传 `LICENSE`、`NOTICE`、`THIRD_PARTY_NOTICES.txt`。
- **边界保持**：本步收尾阶段先保持既有已发布 ZIP 不变；随后的 `workflow/studio` 迁出旧 SDK 独立升版至 `2.1.0`（保留不可变 `release/plugins.json` 中既有的 `2.0.0` 条目）。

## P0 跨平台收口：`workflow.studio` 迁出旧 `pluginsdk@v0.12.0` (`workflow-studio-sdk-v1-20261225`)

- **批准来源**：用户在 2026-12-25 授权执行 P0（打通 Linux 市场安装与迁出 `workflow.studio` 的旧 `pluginsdk@v0.12.0`）。
- **实施范围**：
  1. 消费 Host 导出的跨平台独立标准库领域 SDK `github.com/abworks-dev/aboard-host/pluginsdk/studio@v1.0.0`（`sdk/pluginsdk-studio-v1.0.0.zip`，SHA-256 `9cbf5451619a4cb0dc23c40bef82fd7cecf21c4f8d3ed8cc2c41d79f0411816b`），移除 `sdk/pluginsdk-v0.12.0.zip` 与 `sdk/sdk-locks.json` 中遗留的 `studio-wire` 条目；
  2. 将 `plugins/workflow/studio` 升级至 `2.1.0`，改用 `studio.Serve` / `studio.Exchange`，彻底删除 `Platform: "windows-amd64"` 硬编码及旧 `--manifest` 入口，并同步更新 `tools/plugin_ctl.py` 探针、`skills/aboard-plugin-author/SKILL.md`、`README.md` 与 `market.json`。
- **边界保持**：不改动不可变 `release/plugins.json` 中的历史 `2.0.0` 条目与既有 `release/plugins.json.sig`，不自行提交、推送或发布。

## 插件套装（Phase A–C）：声明式套装清单、`market.json` 汇聚与离线套装导出 (`plugin-packs-phase-abc-20261225`)

- **批准来源**：用户在 2026-12-25 授权实施三仓插件套装 Phase A–C 方案，并在 `aboard-plugins` 落地 Phase A 声明式套装清单与 Phase B 零网络离线套装导出工具。
- **实施范围**：
  1. 在 `packs/` 新增纯清单声明式套装描述符 [`packs/knowledge-local.pack.json`](../packs/knowledge-local.pack.json)（`aboard.pack.knowledge-local`）与 [`packs/agent-workflow-suite.pack.json`](../packs/agent-workflow-suite.pack.json)（`aboard.pack.agent-workflow-suite`），采用能力槽位（`domain` + `contract`）与推荐/可选模型，绝不在 `market.json` 中内嵌二进制；
  2. 扩展 `tools/plugin_ctl.py`：严格校验 `packs/*.pack.json`（套装 ID 唯一性、分类与标签合法性、槽位 ID 唯一性、`role` 合法性、所引用插件存在且能力域与契约精确匹配、同槽位/同套装内无重复插件 ID），将校验通过的 `packs` 汇聚入根目录 `market.json`（保持 `version: 2`、`kind: "plugins"` 且零漂移校验覆盖 `packs`）；新增零网络命令 `export-offline-pack` 按 `release/plugins.json` 逐包核验精确文件名、字节大小与 SHA-256，原子导出已验 ZIP、`pack-manifest.json` 与 `SHA256SUMS`（缺失或摘要不匹配时拒绝且不留残缺目录）；
  3. 扩展 `tools/test_plugin_ctl.py` 与 `README.md`，覆盖正向/负向套装校验、`market.json` 零漂移校验及 `export-offline-pack`（含/不含 `--include-optional` 与缺失/摘要篡改/已撤回版本拒绝）。
- **边界保持**：不改动任何既有插件源码、不可变 `release/plugins.json` 账本及已签名制品，不改动相邻仓库，不自行提交、推送或发布。

## 供应链安全加固与增量自动化流水线 (`supply-chain-p0-p1-20261225`)

- **批准来源**：用户在 2026-12-25 明确授权优先落地 **P0-1**（Ed25519 签名账本解耦 Host 发版）、**P0-2**（`govulncheck` / 许可传染拦截 / SLSA 溯源）与 **P1-2**（PR 增量 CI 与自动化发版）。
- **实施范围**：
  1. **P0-1**：新增零外部依赖 Go 标准库工具 `tools/ledgersign`、生成官方根密钥对 `aboard-plugins-root-2026-v1`（公钥提交至 `release/root-keys.json` 并同步内置至 `aboard-host`，私钥保存在仓库外与 GitHub Actions Secret `ABOARD_RELEASE_SIGNING_KEY`）、签发 `release/plugins.json.sig`（`sequence: 1`）、编写 `release/KEYS.md`，并在 `tools/plugin_ctl.py` 集成 `verify-ledger`、`sign-ledger`、`yanked` 校验与 `check --require-ledger` 自动验签。
  2. **P0-2**：在 `tools/plugin_ctl.py` 落地 README 安全卫生守卫（`validate_readme_hygiene`）、依赖许可防传染与 `THIRD_PARTY_NOTICES.txt` / 上游 `NOTICE` 完整审计及 SPDX 2.3 SBOM 生成器（`audit-licenses`）、`govulncheck` 漏洞扫描封装（`audit-vuln`），并在 `.github/workflows/release.yml` 接入 `actions/attest-build-provenance@v2`（SLSA Build Level 3）。
  3. **P1-2**：在 `tools/plugin_ctl.py` 新增 `changed-plugins`、`resolve-release-tag`、`build --plugins-json` 与 `--verify-ledger-tag`，升级 `.github/workflows/check.yml`（PR 增量双平台矩阵 + 每周定时安全扫描）与 `.github/workflows/release.yml`（支持 `v*` 与 `aboard.*-v*` Tag 驱动自动验证、溯源与发布）。
