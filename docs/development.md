# 插件开发与发布指南

## AIOS 首发范围与验收

以[空间目录](../templates/workspaces/index.json)发布组合定义。产品界面使用「空间」，已有协议的 `workspace` 名称和各插件作用域保持不变。首发 [AI Development Space](../templates/workspaces/ai-development-space.v1.json) 在标准 v1 模板中声明项目知识库和开发复盘工作流。复盘要求知识库，审批依赖复盘，其余组件可分别裁剪。所有能力由 Host 核验和授权。模板不执行命令、不连接模型、不发起安装。

1. 用 `go -C templates/workspaces test -mod=readonly -count=1 ./...` 验证稳定 ID、版本、摘要、依赖图和 32 种裁剪组合，并确认第七项 `application` 可单独启用。它提供声明式应用入口，添加应用和写入记录分别由用户确认。新增模板时同时维护独立冻结值、定义和目录，旧模板保持原 ID 与摘要。
2. 构建器可用 `python -B tools/plugin_ctl.py build --platform windows-amd64 --plugin builder/dsl-migrator --plugin builder/mcp-reverse --out .data/logs/builders-first` 双缓存复建。核对输出的 `build-manifest.json` 和每个归档，再把精确指纹交给独立验收者。试验制品不能替代正式签名和准入。

## SDK v3 接收与过渡

按[本轮授权](authorization.md)先保护现有输入。SDK v3 仍是 Host 的候选路线，本仓继续以 [SDK 锁](../sdk/sdk-locks.json) 取得已接收归档。不要从相邻仓库或未冻结的工作树直接构建插件。

- 当前在 [CI](../.github/workflows/check.yml) 独立运行 `go -C templates/workspaces test -mod=readonly -count=1 ./...`。三份模板按身份、修订、标题及内容摘要核实，允许追加新模板和新修订。新增基线时独立审阅差异，不以同一次重算的索引作为唯一真值。另跑 `python -B tools/plugin_ctl.py test-template` 验证插件脚手架。
- 接收方先核实 SDK 版本、摘要、来源、许可和正反样例。待应用、能力与模板格式冻结后，先迁双项目复盘样例。按应用实例和用途检测冲突，按制品摘要去重安装。保留确定性复建和不可变历史账本。模板、应用和插件分别记录来源，不携带运行凭据、用户资料或授权。
- 同一原生 Worker 分别验证处理函数、受控进程、Host 接收及切换回退。CLI 合成对话不执行 Worker。旧转换器仅提供建议；接收、准入、资源写入和跨仓结论归相应 owner。

## 目录与契约约定

1. 官方插件统一位于 `plugins/<domain>/<slug>/`。当前市场列出 27 个官方插件，目标平台为 `windows-amd64`、`linux-amd64`、`linux-arm64`、`darwin-arm64` 与 `darwin-amd64`。具体交付按版本、平台和摘要核实。
2. **双清单分离**：
   - `manifest.json`：运行态协议声明（`aboard.plugin.v2`），声明 `id`、`version`、`publisher`、`source`、`license`、可选的 `maxFrameBytes`（最高 `32 MiB`）、`permissions`（`storage: ["kv"|"files"]`、`network`）、`uiApp`（隔离式 `ui/index.html` 面板），以及 `domains`（标准领域契约：`aboard.knowledge-runtime/1`、`aboard.agent-runtime/1`、`aboard.notification-channel/1`，`aboard.workspace-builder/1` 固定为 `scope: "console"`，通知渠道契约必须声明 `scope: "console" | "workspace" | "both"`）或通用动作 `actions`（`aboard.tool/2`，支持闭合嵌套 Schema，用于工作流连接与迁移、应用工作台与外部知识库连接等工具插件）。不手写空 `actions: []`，不硬编码 `platform`、`workerSha256` 或 `uiAppSha256`。
   - `plugin.meta.json`：市场展示与构建配置（`title`、`summary`、`category`、`tags`、`platforms`、`build`、`compatibility`）。
3. **市场目录零手写**：根目录 `market.json`（`version: 2`）完全由 `python -B tools/plugin_ctl.py sync-market` 自动汇聚生成。

<a id="sag-wiki-query-plan"></a>
## SAG Wiki 快速检索计划

按[本轮授权](authorization.md#sag-adapter-20261230)，[适配器](../plugins/knowledge/sag-wiki-adapter/README.md) 仅生成 `fast` 计划，返回固定服务版本 1.0.5。Host 负责核对真实资料、限定独立目录并管理原版服务。插件的五平台声明只适用于适配器。

使用锁定 SDK 的本地代理在适配器目录运行 `go test -mod=readonly -count=1 .`。检查查询归一化、512 码点边界、结果和资料数量上下界，拒绝调用方指定深检模式、端点、路径或凭据。回到仓库根目录，用新输出目录执行 `python -B tools/plugin_ctl.py build --platform windows-amd64 --plugin knowledge/sag-wiki-adapter --out .data/logs/sag-wiki-verify`。将归档与摘要交给 Host 核验原版执行路径。

<a id="knowledge-service-adapters"></a>
## Dify 与 RAGFlow 只读知识检索

按[本轮授权](authorization.md#knowledge-adapters-20261230)，使用[外部知识库插件](../plugins/knowledge/external-connector/README.md)的两个解析动作。输入由 Host 提供，不向 Worker 传递连接参数、授权头或模型密钥。受控访问、空间数据集绑定和出网均由 Host 单独验证。

1. 通过锁定的本地 SDK 代理，在 `plugins/knowledge/external-connector` 运行 `go test -mod=readonly -count=1 .`。[合成用例](../plugins/knowledge/external-connector/online_test.go)覆盖两家响应、空结果、分数和排序、Unicode 边界、跨数据集冲突、重复片段、响应错误及额外连接字段拒绝。
2. 从本仓根目录运行 `python -B tools/plugin_ctl.py check`。对新输出目录运行 `python -B tools/plugin_ctl.py build --platform windows-amd64 --plugin knowledge/external-connector --out .data/logs/knowledge-services-verify`，核对两轮字节一致性及归档清单。
3. 移交精确 ZIP 摘要给 Host，用隔离服务响应验证真实 Worker。合成用例与构建仅证明转换和制品可用，真实服务兼容性、空间授权与用户验收另记。

<a id="knowledge-plugin-checks"></a>
## 离线知识检索与迁移检查

在 [本阶段授权](authorization.md#knowledge-plugins-20261230) 范围内，使用本仓锁定 SDK 和本机目标平台执行定向构建。以下为 Windows 示例，输出目录每轮另选。

```powershell
python -B tools/plugin_ctl.py build --platform windows-amd64 --plugin knowledge/external-connector --out .data/logs/knowledge-offline
```

- [离线转换回归](../plugins/knowledge/external-connector/connector_test.go) 分别检查默认必选、显式必选与显式可选步骤。需要改写、厂商专属和不支持的必选步骤都必须在外层响应和差异文档中阻断发布。预览只检查简化步骤清单，不证明真实服务已接通。

## 快速验证

[发行候选工具](../tools/release_candidate.py) 的 `prepare --dir .data/logs/first-candidate` 在新目录单轮离线构建市场所列归档，输出 `build-manifest.json`。对同一目录运行 `verify`，它会重新核对外层 ZIP、内层清单、Worker、界面文件与签名账本。退出码 1 表示缺少签名覆盖，2 表示输入或校验错误。通过仍需另做双缓存复建、原生探针与 Host 准入验收。工具不会签署发行账本或发布。

按影响面从快到全执行以下统一命令（诊断与临时产物统一输出到 `.data/logs/`）：

1. **静态合规、README 卫生、Ed25519 签名与零漂移检查（秒级）**：
   ```bash
   python -B tools/plugin_ctl.py check
   python -B tools/plugin_ctl.py verify-ledger
   python -B -m unittest tools.test_plugin_ctl tools.test_sdk_delivery tools.test_release_candidate -v
   ```
   以上检查源码、市场、README、许可、SDK 锁及已有账本签名。单测从锁定 ZIP 重新计算模块及 go.mod 的两类 h1 值，核对每个官方插件和两个起步样例的 go.sum。

   发行前必须另行运行 `python -B tools/plugin_ctl.py check --require-ledger`。新版本尚未登记或签名时，此项预期失败。CI 的源码摘要分别报告活跃组合、已签身份和缺项，不能替代正式发布时 `--verify-ledger-tag` 对实际制品逐一比对。旧条目不得覆盖。

2. **供应链依赖许可与漏洞审计**：
   ```bash
   python -B tools/plugin_ctl.py audit-licenses --sbom-out .data/logs/sbom.spdx.json
   python -B tools/plugin_ctl.py audit-vuln --all
   ```
   扫描每个插件实际编译与 `go.mod` 引入的全部第三方模块，阻断 GPL/AGPL/LGPL/SSPL/BSL 等限制性许可传染，核对 `THIRD_PARTY_NOTICES.txt` 与上游 Apache-2.0 `NOTICE` 完整归属，并运行 `govulncheck` 阻断可达漏洞。

3. **PR 增量构建范围检测**：
   ```bash
   python -B tools/plugin_ctl.py changed-plugins --base origin/main --head HEAD
   ```
   仅改单个 Eino 插件时只构建该插件；仅改任一 Knowledge 插件时自动扩展至 7 包知识矩阵以保证跨插件联验；改动 `sdk/`、`tools/`、`.github/workflows/` 或许可声明时自动触发全量构建；纯文档改动跳过二进制重编。

4. **单插件双缓存离线复建与真进程握手**：
   ```bash
   python -B tools/plugin_ctl.py build --plugin knowledge/source-pdf --out .data/logs/verify-pdf
   ```

5. **第三方起步模板脱离仓库自检**：
   ```bash
   python -B tools/plugin_ctl.py test-template
   ```

6. 全量五平台复建与 7 包知识矩阵联验由 CI 执行。按当前市场范围共 135 个插件与平台组合。
   ```bash
   python -B tools/plugin_ctl.py build --all --out .data/logs/release-5plat
   python -B tools/release_candidate.py verify --dir .data/logs/release-5plat
   ```

<a id="macos-adhoc"></a>
## macOS 开发签名与代码页复核

五平台构建固定使用官方 **Go 1.27.5** 和 Python 3.11 以上版本。离线安装须包含 Go 源码。Intel Mac 目标的原生链接器默认不生成所需的 `LC_CODE_SIGNATURE`。[构建工具](../tools/darwin_adhoc.py)核对工具链版本与 `lib.go`、`macho.go`、`codesign.go` 三个源文件的精确摘要。每轮独立编译一份临时 `cmd/link`，用 `-overlay` 在 `NeedCodeSign` 中仅增加 Darwin amd64。只有该目标的 `go build` 使用 `-toolexec` 选择临时链接器。Apple Silicon 继续由原版链接器处理。构建不改动 GOROOT，也不对既有归档补写签名。

两种 macOS 产物都由 Go 内置签署实现生成无身份 ad hoc 签名。构建时和发行候选检查时分别解析 Mach-O 架构、加载命令、段边界、SuperBlob 与 CodeDirectory，逐页比对 SHA-256。输出中 `macOSChecks` 记录各包的架构、签名区间和已核页数，`hostCompatibilityBlockers` 单列阻断项。若同时缺少签名账本覆盖，`verify` 仍以退出码 1 返回。签名前的 `pre-sign` 单独核对本批预登记范围和实际字节，任何阻断或缺项均以退出码 2 失败。

运行 `python -B -m unittest tools.test_darwin_adhoc -v` 可以用隔离的 Go 小程序验证 Intel 链接与损坏页拒绝。工具链或源文件哈希变化时需重新审核版本、覆盖条件与输出，不能跳过校验。全量验收还要独立确认两轮归档逐字节一致。上述过程不使用身份凭据，不验证 Apple 信任链，也不替代原生运行、公证或 Ed25519 发行账本签名。

## SDK 升级与单插件独立发版

开源候选有 23 个插件。对已登记的版本，改变制品字节前必须升版。将 [SDK 交付检查](../tools/test_sdk_delivery.py) 与 `tools.test_plugin_ctl` 一起运行。独立 SDK 需核对模块名、版本、归档摘要、LICENSE、NOTICE、go.mod 与 go.sum。源码检查可以早于正式接收，`verify-ledger` 仅验证现有账本，`check --require-ledger` 还要求当前市场每个平台版本均已登记。签名前不能宣称新版已通过。新 Agent 和知识包另需按 Host 对精确版本、摘要和运行时的准入范围重新验收。

- **SDK 升级**：由 `aboard-host` 运行 `tools/release/export_plugin_sdk.py`（或根目录 `python -B tools/sync-sdk.py --sdk <key>`）导出带版本的公开 SDK ZIP 与 SHA-256，拷入本仓 `sdk/` 并更新 `sdk/sdk-locks.json`，绝不直接引用 `../aboard-host`。
- **发版流程（Tag 驱动 + Ed25519 签名 + SLSA Build Level 3）**：
  1. 递增变更插件的 `manifest.json` `version`，在对应 `CHANGELOG.md` 补充 `[<version>]` 条目。
  2. 运行 `python -B tools/plugin_ctl.py sync-market`。
  3. 运行 `python -B tools/plugin_ctl.py build --plugin <domain/slug> --out delivery/<tag> --record-release-tag <plugin-id>-v<version>`。
  4. 使用仓库外根私钥或 CI Secret 递增 `sequence` 签名账本：`python -B tools/plugin_ctl.py sign-ledger --key-file <outside-repo.ed25519.key>`。
  5. 运行 `python -B tools/plugin_ctl.py check --require-ledger` 与 `audit-licenses` 确认全部守卫通过后提交推送并打 Tag `<plugin-id>-v<version>`；GitHub Actions [`release-plugins`](../.github/workflows/release.yml) 将自动复建核对签名账本、执行 `govulncheck`、签发 **SLSA Build Level 3** 溯源证明并发布 GitHub Release（附带 `*.zip`、`SHA256SUMS`、`sbom.spdx.json`、`plugins.json`、`plugins.json.sig`、`root-keys.json` 及完整许可声明）。若需在 CI 中使用 Secret `ABOARD_RELEASE_SIGNING_KEY` 一键批量构建并补齐全部 23 个插件 × 五平台缺失账本与 Release 制品，可手动派发 [`sign-and-release-plugins`](../.github/workflows/sign-and-release.yml)（选择 `mode: sync-all-5-platforms` 或 `plugins: all`）。
