# 当前授权记录

<a id="plugin-workshop-phase5-20261231"></a>
## 2026-12-31 · 插件工坊 Phase 5（Priority C 原生知识槽插件与工作流生态套装）授权

用户正式批准执行「插件工坊」最终里程碑 Phase 5（Priority C）在 `aboard-plugins` 的交付：
- **接收 Host 导出锁定 SDK**：接收 Host Step 1 导出的 `pluginsdk/v2` 与 `pluginsdk/knowledge` 归档（新增 `knowledge.chunker`、`knowledge.rerank` 领域及 `chunk`/`rerank`/非切片 `wiki-v1`/`graph-v1`/`tree-v1` 派生投影帧），逐字节核验 SHA-256 后锁定至 `sdk/sdk-locks.json`，同步更新 `skills/aboard-plugin-author/SKILL.md`（`sync-skill`）与 `templates/market-template/`（`sync-market-template`）。
- **三款洁净室 Apache-2.0 Priority C 插件（纯 Go 标准库 + 锁定 SDK，零第三方强传染依赖）**：
  - `plugins/knowledge/chunker-semantic/`（`aboard.knowledge.chunker.semantic@1.0.0`，`knowledge.chunker` / `aboard.knowledge-runtime/1`：递归滑动窗口、Markdown 标题层级分块与父子块切分，严格保证 UTF-8 字节区间精确对齐原文）；
  - `plugins/knowledge/rerank-gateway/`（`aboard.knowledge.rerank.gateway@1.0.0`，`knowledge.rerank` / `aboard.knowledge-runtime/1`：离线确定性词项/BM25+短语重排 + 可选外接 HTTPS/回环重排网关，严格只返回 `(CandidateIndex, Score, Rationale)` 不篡改原文与坐标）；
  - `plugins/knowledge/index-wiki-tree/`（`aboard.knowledge.index.wiki-tree@1.0.0`，`knowledge.index` + `knowledge.retrieval` / `aboard.knowledge-runtime/1` + 离线 `ui/index.html` 交互式 Wiki/Tree 大纲阅读面板：构建非切片 `wiki-v1`/`tree-v1` 派生索引与结构化只读投影）。
- **工作流生态套装与本地知识包升级**：新增 `packs/workflow-ecosystem-starters.pack.json`（汇聚多平台工作流适配器、DSL 迁移转换与可选通知/知识能力槽位），更新 `packs/knowledge-local.pack.json` 将三款新能力注册为可选增强槽位，离线双缓存构建 Windows amd64 测试包至 `.data/logs/phase5-priority-c/` 交付 Host 端到端联验。
- **边界保持**：仅写 `aboard-plugins/`，不动用真实发布私钥或改写 `release/plugins.json(.sig)`，不执行 `git commit`/`push`/发布。

<a id="plugin-workshop-phase34-20261231"></a>
## 2026-12-31 · 插件工坊 Phase 3（AI 运维治理）与 Phase 4（托管本地运行时插件）授权

用户正式批准并行执行「插件工坊」Phase 3（AI 运维治理与 Upstream Watch）与 Phase 4（Priority B 通用 `managed_local` 标杆插件）在 `aboard-plugins` 的交付：
- **Phase 3（AI 运维治理与 Upstream Watch）**：新增确定性工具 `tools/upstream_watch.py`（`plugin_ctl.py check-upstream-watch`，扫描 `plugin.meta.json#upstreamWatch` 计算基线漂移与许可证变化并生成草案 PR 载荷，严禁自动合并或签名）与 `tools/ai_triage_guard.py`（外部 Issue 不可信内容脱敏净化、维护者 `ai-fix-approved` 门禁、最多 2 轮止损与受保护路径写锁）；在官方仓与 `templates/market-template/` 同步新增 `.github/workflows/ai-issue-triage.yml` 与 `.github/workflows/upstream-watch.yml`（均属非受信区：零签名私钥、零 `pull_request_target`、零自动合并）；升级官方 `.github/workflows/check.yml`（PR 权限与 Schema 差异报告、AI/自动分支受保护路径写锁、`check --verify-skill` 与 provider `testkit` 门禁）并加固 `.github/workflows/sign-and-release.yml`（增设 `environment: release-signing`）；更新 `tools/market_template_guard.py` 校验模板仓全部 5 个工作流，并新增红队对抗测试 `tools/test_governance_workflows.py`。
- **Phase 4（Priority B 通用 `managed_local` 标杆插件）**：在 `tools/plugin_ctl.py` 增补可选 `plugin.meta.json#managedRuntime` 校验（与 Host `contracts/managed-runtime-v1.json` 严格对齐）；新增两款 Apache-2.0 纯 Go 标准库 + 锁定 SDK 的 `managed_local` 标杆提供方：`plugins/knowledge/provider-sag-wiki/`（`aboard.knowledge.provider.sag-wiki@1.0.0`，回环受限 + 隔离 Wiki 段落阅读 `uiApp`）与 `plugins/knowledge/provider-qdrant-local/`（`aboard.knowledge.provider.qdrant-local@1.0.0`，通用开源本地向量检索引擎，验证 Host 零引擎特化代码）；保留既有已发布 `plugins/knowledge/sag-wiki-adapter` 仅在其 `README.md` 标注迁移弃用说明以保障 `verify-ledger` 全绿；离线双缓存构建两款 Windows amd64 测试包至 `.data/logs/phase4-managed-local/` 交付 Host 端到端联验。
- **边界保持**：仅写 `aboard-plugins/`，仅消费 `sdk/sdk-locks.json` 锁定公开归档（`GOPROXY=off`、`CGO_ENABLED=0`），不动用真实发布私钥或改写 `release/plugins.json(.sig)`，不执行 `git commit`/`push`/发布。

<a id="plugin-workshop-phase2-20261231"></a>
## 2026-12-31 · 插件工坊 Phase 2 模板市场仓授权

用户正式批准执行「插件工坊」Phase 2（双工坊核心闭环）在 `aboard-plugins` 的权威模板市场仓与自动化安全守卫交付：
- **权威个人/团队模板市场仓（`templates/market-template/`）**：提供可直接单向镜像至 `abworks-dev/aboard-plugin-market-template` 并被 Host 云端工厂（`bootstrap-market`、`dispatch-build`）消费的完整自包含模板仓库，严格分离非受信构建/PR 门禁区（`.github/workflows/workshop-build.yml`、`.github/workflows/pr-security-gate.yml`：零签名私钥、零 `pull_request_target`、零自动合并、强制受保护路径写锁与 `aboard.*` 防冒充守卫）与受保护签名发布区（`.github/workflows/release-custom-market.yml`：`environment: custom-market-release`、仅人工合并 `main` 或维护者触发、私钥 `trap`/`always()` 擦除、`ledgersign -domain custom-market` 签名与 SLSA L3 溯源证明）。
- **模板内容与零漂移同步**：内置洁净室 Apache-2.0 非官方命名空间示例插件 `plugins/example/hello-tool/`（`example.hello.tool@1.0.0`）、符合 Host `contracts/plugin-workshop-v1.json` 的 `specs/example-spec.ir.json`、同步的 `sdk/sdk-locks.json`、`tools/custom_market_ctl.py`、`tools/inspect_plugin_permissions.py`、`tools/ledgersign/`、`market.json`、`public-key.json` 占位符、`LICENSE` 与 `README.md`。
- **CLI 与自动化验证**：在 `tools/plugin_ctl.py` 新增 `sync-market-template`、`check-market-template` 与 `test-market-template`，并新增 `tools/test_market_template.py`（含工作流安全不变量校验、独立临时目录离线五平台构建+临时 Ed25519 密钥签验、`example-spec.ir.json` 脚手架离线构建以及 `Broken-by-hand` 反假通过测试）。
- **边界保持**：仅写 `aboard-plugins/`，不动用真实发布私钥、不改动不可变官方账本 `release/plugins.json(.sig)`，不执行 `git commit`/`push`/发布，保留所有既有未提交与未跟踪工作树文件。

<a id="plugin-workshop-phase01-20261231"></a>
## 2026-12-31 · 插件工坊 Phase 0 与 Phase 1 授权

用户正式批准按既定三仓路线图执行「插件工坊」Phase 0 与 Phase 1 在 `aboard-plugins` 的独立交付：
- **Phase 0（离线审计与工具链底座）**：扩展 `tools/inspect_plugin_permissions.py` 支持 `--diff`、`--format json|markdown` 与 `--schema-compat`（权限差异、Schema 破坏性变更与 `riskDelta` 分级）；扩展 `tools/ledgersign` 支持 `-domain custom-market`（与 Host `ABOARD-CUSTOM-MARKET/v1` 字节级兼容）；扩展 `tools/plugin_ctl.py` 增补 `scaffold --spec`（基于 `PluginSpecIR/1` 生成 `tool/2`、`workflow-provider/1`、`knowledge-provider/1` 洁净室骨架与离线 `testkit`）、`dev-build`、`sync-skill`、`check --verify-skill`、`verify-custom-market` 及 `plugin.meta.json` 可选 `upstreamWatch` 校验；同步 `skills/aboard-plugin-author/SKILL.md` 与 `templates/plugin-starter/` 至锁定 SDK `v2.11.0`。
- **Phase 1（Priority A 标准知识库提供方与离线复建）**：新增洁净室 Apache-2.0 纯标准库适配器 `plugins/knowledge/provider-maxkb`（仅调用 MaxKB 公开 HTTP API，零 GPL-3.0 源码复制或链接）；验证既有工作树 `provider-ragflow`、`provider-dify`（双域）与新增 `provider-maxkb` 并离线复建 Windows amd64 测试包至 `.data/logs/phase1-providers/` 交付 Host 端到端联验；更新 `packs/knowledge-providers.pack.json`、`market.json` 及工作流适配器 `upstreamWatch` 元数据；配合 Host 登记旧 `external-connector` 线上检索动作弃用说明。
- **边界保持**：仅消费 `sdk/sdk-locks.json` 锁定公开归档（`GOPROXY=off`、`CGO_ENABLED=0`），不引入他仓源码或内部包，不动用真实发布私钥，不改写不可变官方签名账本 `release/plugins.json` 与 `release/plugins.json.sig`，不自行提交、推送或发布。

<a id="rich-workspace-templates-20261230"></a>
## 2026-12-30 · 富工作空间模板结构包与双业务样板（P0-C）

用户在 P0→P1→P2 平台能力演进批次中批准向后兼容升级 `templates/workspaces/` 工作空间模板目录：在 `Definition` 尾部增加可选 `bundle`（`aboard.workspace-bundle/1`，纯声明式无数据无凭据），并新增 `crm-sales-pipeline.v1.json`（CRM 客户与商机跟进空间）与 `project-kanban-ops.v1.json`（项目任务看板与周报空间）两份完整业务结构样板（含 `aboard.declarative-app/1` 声明式应用、`workflow/2` 编排、预置智能体角色与仅提示不自动安装的推荐插件清单），同步登记至 `index.json` 并通过纯标准库校验与摘要比对。既有三份冻结 v1 模板（`ai-development-space.v1.json`、`research-briefing-hub.v1.json`、`support-triage-desk.v1.json`）字节与摘要保持完全不变，不改动 SDK 锁、不可变签名账本或发布渠道，不自行提交或推送。

<a id="sag-adapter-20261230"></a>
## 2026-12-30 · SAG Wiki 快速检索

用户已确认锁定原版服务、仅回环访问、独立数据目录和仅限选中资料。本仓新增 `aboard.knowledge.adapter.sag-wiki`，只为 Host 生成 SAG 1.0.5 快速检索计划。服务准备、进程和资料授权由 Host 独占。插件不携带原版服务，不接触路径、凭据或网络，仅做合成验证与隔离构建。见[开发指南](development.md#sag-wiki-query-plan)。

<a id="knowledge-adapters-20261230"></a>
## 2026-12-30 · Dify 与 RAGFlow 只读知识检索

用户确认由 Host 在当前空间和授权数据集内借用凭据，且仅通过 HTTPS 做只读检索。沿用现有 `aboard.knowledge.connector.external` 工具插件和 SDK，新增两种响应解析动作。Worker 不持有凭据、不发起网络连接、不访问数据库。本仓仅用合成响应测试并离线构建 Windows 包，不签名、不发布。见[开发指南](development.md#knowledge-service-adapters)。

<a id="knowledge-plugins-20261230"></a>
## 2026-12-30 · 知识插件缺陷修复

用户要求先逐项修复并验证已发现的知识库缺陷，再推进在线接入与托管。本阶段限离线语义检索的误命中和知识管道必选步骤的迁移阻断，使用合成资料和本仓锁定 SDK 验证。不变更正式账本、签名、市场或 SDK，不访问真实服务、凭据或数据。验收范围见[开发指南](development.md#knowledge-plugin-checks)。

<a id="external-workflows"></a>
## 2026-12-29 · 工作流迁移与在线适配

用户要求依次修复并验证已发现的缺陷、完善 n8n 在线体验、接入 Dify 并统一交互。维护工作流转换、n8n 和 Dify 插件，按既有 SDK 与清单约束做隔离构建和合成验证。 本轮不更改可信桥权限，不放开私网，不操作真实凭据、生产数据或签名发行。

<a id="plugin-evolution-20261229"></a>
## 2026-12-29 · 安装前离线披露

用户授权开发插件权限与副作用检查，并经 Orca 向 Antigravity 派发独立开发与复核。当前仅处理作者提供的独立 ZIP、预期摘要及隔离样例，保持 SDK、正式账本和签名材料原样。

## 2026-12-29 · AIOS 首发空间

用户批准按 AIOS 长期定位推进 P0。本仓在现行标准模板目录增加 AI Development Space，提供不含用户数据的复盘资料与应用样例，核对五份 SDK 和 23 个插件的声明，离线构建两份 Windows 工作区构建器与双实现样例供独立验收。既有 Worker 协议和签名账本保持原状。Host 的模板接收、准入与真实空间应用由 Host 负责。本轮不更新 SDK 锁、不签名发布、不操作真实实例。执行入口与验证范围见[开发手册](development.md)。

## 2026-12-28 · 开源冲刺

用户要求继续原生平台验收，当前没有可用的私有运行器。允许准备离线验收包、补齐合成探针和手动触发的只读验证，不推送、不上传、不启动远程工作流。继续保留当前冻结的 Worker 字节，正式签名和发布前另行确认。

用户要求解决 Intel Mac 的制品兼容问题并补验其余平台。允许隔离构建时对 Intel Mac 生成 Go 工具链原生的无身份 ad hoc 开发签名，与现有 Apple Silicon 制品遵循同一结构约束，并做双缓存复建和代码页完整性复核。不得动用开发者证书、私钥、可信发布账本或执行公证、远程发布。身份签署和正式发布均需另行确认。三仓交付为本地无历史候选。

RC 阶段允许按现有版本执行本地双独立缓存复建、交付物与跨平台合成验证，并在签名前增加只读实物预检。工作进程、归档摘要与运行探针分层记录。没有使用发布密钥、改变正式账本、签署或上传的授权。

首发功能已冻结。用户授权复核公开材料并在本仓构建、核对未签名的发行候选。严格模式必须以实际归档和已有签名账本为准。没有更改信任根、写入正式发行账本、使用私钥或发布的授权。

用户授权按 Host 新版带许可导出物同步四份 Worker SDK、锁、引用、模板及离线验证。只对现有版本之前的工作树取基线，保留旧文件作复核。新构建不覆盖已登记的历史制品，不签名、不发布、不提交。

## 2026-12-28 · SDK v3 双实现试验

按用户第二批重构要求，允许使用本仓锁定 SDK 制作非市场示例和可独立复建的验证材料。接收 Host 公开契约和正反样例，保留原制品、锁与账本。用户限定验证结束且确认无占用后，本仓仅允许清理 .data/build-cache。

## 2026-12-28 · SDK v3 消费迁移准备

用户决定按 SDK v3 规划三仓并允许本地重构。当前仅对空间模板身份与摘要增加独立回归和 CI，校准作者指引。继续锁定已接收 SDK。后续接收须核定 Host 导出的版本、摘要与行为样例。本轮不修改签名账本、发布渠道、历史制品或真实用户数据。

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
