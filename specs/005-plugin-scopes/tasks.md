# 可选模块与控制台制品交付任务

<a id="plugin-platform-author-t026"></a>
## 2026-12-22 · 插件平台独立作者样例

- [x] T026 [US2][US4] 按[本轮授权](../../docs/authorization.md#plugin-platform-author-1222)验证 Host 017 P-012 和 P-018 的公共导出物。[独立作者样例](../../examples/platform-author/README.md)用一个合成包提供控制台 `demo.summary` 和工作区 `demo.count`。对应 T005 的分范围声明与 T011 的离线工具子场景。Host 准入及 Workbench 联合验证由各自负责人核验。
  - 当前使用 Host 017 最终导出 `plugin-platform-1222/sdk-r2/pluginsdk-v2.0.0.zip`，模块 `github.com/abworks-dev/aboard-host/pluginsdk/v2@v2.0.0`，归档 SHA-256 为 `e3d8ec2cd5a1167cc47919fd1507a3d28f6462a1bf8cb6e12de7d048720d55c9`。仅消费导出物，校验值固定在[样例依赖锁](../../examples/platform-author/go.sum)及复建器中。
  - 用 Windows amd64 Go 1.27.2 在两个独立目录复建。[r2 离线验证](../../.data/logs/platform-author-r2-final.log)中，`pack` 的摘要与独立计算一致，`inspect`、`validate` 和三条正向量通过。类型错误向量退出码为 `1`。三条正向量也通过真实处理函数的 SDK 进程内测试及编译后 worker 的标准输入输出测试。
  - [r2 样例 ZIP](../../.data/logs/platform-author-r2-final/acme.demo-1.0.0-windows-amd64.zip)的两次复建 SHA-256 均为 `d2d3246460f02f4f7ecdbbdd4ab9a6c6ae1fd4a6e945ad15cf76f857a18517c6`。包内 worker SHA-256 为 `0833a7d3d24b8075aa274f2f4d96c87918c3eac7b78d28fc74331e126b924bf7`。[MIT 许可](../../examples/platform-author/LICENSE)随样例源交付。
  - r1 历史来源为 Host `fb79b4dab903b0c43a98c1824a4c7423ef2e5c6a` 加当时未提交的 017 工作树。其 SDK 归档 SHA-256 为 `7492f3fab84e08cfa9a86ececff32956d98ad19002fc6cdf9721652dad93b4d6`，Go 模块校验值为 `h1:3iaLKL/X/EVibGeWs3FywtW2+nvanbuymoAuOvgl934=`。两次离线复建及同组测试通过，保留 [r1 验证](../../.data/logs/platform-author-r1-final.log)及 [r1 样例 ZIP](../../.data/logs/platform-author-r1-final/acme.demo-1.0.0-windows-amd64.zip)。r1 包 SHA-256 为 `a85de5b12eb09c6758b5be4b74196b4ee1ae8888d342017d81de6d1e8ab88a74`，worker SHA-256 为 `4aa6681942a431e434f7364e1299bec0cc811e74aa88c13bf97ba0e860ed1efd`。
  - 独立作者验收补强使用同一冻结 SDK r2。[换版复建入口](../../examples/platform-author/verify_alternatives.py)核对原 `acme.demo@1.0.0` 字节，并保留相同的 `demo.count` 输入、输出及 `demo.summary` 控制台声明。三个候选的 `demo.count` 声明为 `both`，因此可在工作区和控制台分别绑定。回退到 `acme.demo@1.0.0` 后，`demo.count` 的范围为工作区。原入口再次复建出的基线 ZIP 与原件逐字节一致。[基线复建记录](../../.data/logs/platform-author-baseline-recheck.log)
  - 每个候选在两个独立 Go 缓存中复建并得到相同字节。CLI 打包、检查、验证和四条正例通过，类型错误负例退出码为 `1`。正例包含组合重音，并逐条验证经 SDK 调用的处理函数和实编 worker。三份候选及基线的 worker 字节各异。Host 与 Workbench 继续验证准入、目标绑定、换版和回退。[候选验证记录](../../.data/logs/platform-author-alternatives-confirm.log)
  - `acme.demo@1.1.0` 用 Go `range` 遍历码点，包 SHA-256 为 `345f665553e973cc3c696c9959760981089513791d35870e27fa56b76dcfdfd0`。[Acme ZIP](../../.data/logs/platform-author-alternatives-r2/acme.demo-1.1.0-windows-amd64.zip)
  - `contoso.demo@1.0.0` 取 `[]rune` 的长度，包 SHA-256 为 `5e2f0e738848c38ca34a4b398f7a86a9cb9e991bcce17d2aa2de3fa459e3b9e0`。[Contoso ZIP](../../.data/logs/platform-author-alternatives-r2/contoso.demo-1.0.0-windows-amd64.zip)
  - `fabrikam.demo@1.0.0` 逐个解码 UTF-8 码点并按宽度前进，包 SHA-256 为 `5b8dac069ce891ed3d83fe6f40b6eca6c642a98dcc4c40245eaf8b00baf2c77a`。[Fabrikam ZIP](../../.data/logs/platform-author-alternatives-r2/fabrikam.demo-1.0.0-windows-amd64.zip)

<a id="plugin-evolution"></a>
## 2026-12-19 · 接收分类、前置和限制策略的校验

依据[本轮授权](../../docs/authorization.md#plugin-evolution-1219)与[实施计划](plan.md#plugin-evolution)。首个未闭项 T023 等 Host 014 T082 的版本化声明。其余旧任务、原始制品及锁保留。工具可运行仅证明离线样例，真实制品、线上策略、跨区消费、联验和发布等待对应交付。

- [x] T022 [US7] 按摘要核收 Host T081，独立验证四份真实业务定义的必要、可选与替代目标，复演同输入的遮蔽规则。依赖 T002、Host 014 T081。核对 FR-010、FR-011、SC-012。
- [ ] T023 [US7] 消费公开新声明，交付八个旧包、两完整及一受限引擎、无页面前置、双目标及附属扩展样例，覆盖五种关系和版本冲突。依赖 T022、Host 014 T082。核对 FR-010、FR-011、SC-012。 | Host T082 V2 候选已接收并更新锁定输入: ZIP `dab4fbccca8f02ae4281675b020909a58c28de3009584cd1be2f122deba75229`，OpenAPI `2d884db2ddb07a39e54bfc015f17a6f734d7d9e391e0b255850a3ba72f5a5e5f`，兼容矩阵 `0c1700407790efff492bf4d167d91c69559085fb59f7961dde5fd97e64c21d3e`。全量离线验证通过，V2 包管理操作契约已随新锁定包接收，插件样例交付与联合验收未完成。旧 extension-kit v1 锁和 starter 校验仍服务 T081 历史策略样例，未作为 V2 模块消费路径使用。
  - 2026-12-21 交接复核：Plugins 已接收 Host 当前工作树重新导出的 `deps/plugin-modules-v2-rc.1-82a4a9507815.zip`，包 SHA-256 `82a4a9507815905ccb7caf743360e7de7286f6f272a23b48535432ae59c88f56`，OpenAPI SHA-256 `c681eb5741b401414b3be62bedd9ac9804193582132c1b4ffa5f33a7dfcdd49d`，兼容矩阵 SHA-256 `56ff65a06a604f3eb72b392481d30702090298f7c4fc2ac627f66db5c4b90635`。`python -B scripts/verify.py modules` 通过。T023 仍未勾选，八个旧包、两引擎、受限样例的完整新声明交付和三端联合验收仍待完成。
- [x] T024 [US8] 交付两套只收窄的策略制品及统一测试输入，核对缺件、超时、越权、撤销与断线，禁止自动启动真实身份服务。依赖 T022、Host 014 T083。核对 FR-012、SC-013。 | 交付 `strategies/policy-local-denylist-v1.json` 与 `strategies/policy-team-allowlist-v1.json`，统一输入 `strategies/t024-policy-input.json`，离线校验器 `scripts/check_policy_artifacts.py`。2 套策略均只能收窄字段，不授予权限、不签发审批、不读取数据库、不启动身份服务且禁用网络。10 个合成用例覆盖正常收窄、缺件、超时、越权、撤销、断线、过期、未知字段和 review。`python -B scripts/verify.py all` 全部 12 个 scope 通过。制品摘要为 local `ff1ac9e6…`、team `c475f296…`、统一输入 `1a9fc36c…`。真实 Host 接收、Workbench WB257 和三端联合验收仍未完成。
- [ ] T025 [US8] 提供分包、升级、弃用、回滚、原权限撤销保留和成熟度区分的对照样本，版本及指纹可独立取回，不发布。依赖 T023、T024。核对 FR-011、FR-012、SC-013。

T022 使用 [作者试验包锁](../../deps/extension-kit.lock.json)及[独立校验器](../../scripts/check_extension_kit.py)。[校验记录](../../.data/logs/feedback/extensions-vq1rnr4i/extensions.log)在无相邻源码、关闭 Go 下载的临时模块通过。知识检索缺失时阻断订单金额核算、资料研读及售后复核员而不影响库存数量复核。两种字段策略样例不能给其他区放行。旧制品 [11 项盘点](../../.data/logs/evolution-1219/inventory.jsonl)及[原离线回归](../../.data/logs/evolution-1219/author-first.log)通过，旧 SDK 锁与市场 JSON 未改。

<a id="plugin-maintenance"></a>
## 2026-12-18 · 独立作者与多方案交付

[验收要求](spec.md#plugin-maintenance)与[实施顺序](plan.md#plugin-maintenance)已拆分。均待实施，负责人为父会话，限本仓。T001 已交付[盘点结果](research.md#t001-inventory)，T002 已[按摘要接收基础契约](#plugin-contract-t002)。T005 的双范围样例须含字段口径与撤权负例。下面的 Host 编号只依赖公开导出或冻结通知，不等待其最终联验。每项交付可取回包、版本、锁及摘要、许可、合成输入、独立预期和失败记录。未实收、未复建或仅模拟不得签为实接。

### P0 · 契约一致性和独立作者

- [ ] T008 [US4] 用公开 TestKit 验证新旧声明、双用途与可选降级，交付导出、配置迁移、回退及缺程序仍可阅读的合成样本。依赖 T002、Host 014 T064。核对 FR-005、SC-006。
- [ ] T009 [US4] 在收到平台冻结指纹后独立开发第三种检索实现，复建两个版本，交付不同算法的可辨别结果和无邻仓依赖证明。依赖 T008、Host 014 T066。核对 FR-005、SC-006。

### P1 · 分发样例与作者工具

- [ ] T010 [US4] 交付测试目录、物料和许可清单、轮换和撤销样本，验证同版换包、旧快照回放与转让拒绝。依赖 T008。核对 FR-006、SC-007。
- [ ] T011 [US4] 用最小工程及异常包验证作者工具的离线自测、复建和脱敏诊断，回交可复现错误与退出状态。依赖 T008、Host 014 T069。核对 FR-006、SC-007。

### 知识库与资产转换

- [ ] T012 [US5] 交付已有 RAGFlow 只读适配器与三类出处对照，验证授权范围、无命中、漂移和服务失败。依赖 T002、Host 014 T044。核对 FR-007、SC-008。
- [ ] T013 [US5] 复用 T012 原制品，交付固定服务的部署、健康、隔离、配额、升级和恢复说明及不匹配反例。依赖 T012、Host 014 T049。核对 FR-007、SC-008。
- [ ] T014 [US5] 交付限定版本的 Dify 知识流水线离线转换器和正反样本，验证草稿、逐项差异、专用步骤拒绝及零外发。依赖 T002、Host 014 T053。核对 FR-007、SC-009。

### 五类独立对照

- [ ] T015 [US5] 交付本地文档解析和 Docling Serve 适配，核对页码、表格、原文定位及扫描件缺项。依赖 T008、Host 014 T071。核对 FR-008、SC-010。
- [ ] T016 [US5] 交付网关和本地推理对照，逐项校验工具、生成、嵌入、用量与接收方。依赖 T008、Host 014 T072。核对 FR-008、SC-010。
- [ ] T017 [US5] 交付只读服务和本地拉取样例，验证分页、增量、游标不兼容、重建及禁止写回。依赖 T008、Host 014 T073。核对 FR-008、SC-010。
- [ ] T018 [US5] 交付两种智能体运行实现与相同角色样本，验证特性协商、工具审批、取消及会话拒接。依赖 T008、Host 014 T074。核对 FR-008、SC-010。
- [ ] T019 [US5] 交付原生环境与沙盒的同输入对照、隔离需求及退出观测，明确无法证明时的拒绝结果。依赖 T008、Host 014 T075。核对 FR-008、SC-010。

### P2 · 重导与生态评估

- [ ] T020 [US5] 交付源变化与转换器变化的独立样本，包含本地编辑、上游删除、缺基线和必要项冲突。依赖 T014。核对 FR-007、SC-009。
- [ ] T021 [US6] 在私有测试目录评估组合方案分享、投稿、下架、兼容认证、多语言及辅助生成候选，提交人工审核和拒绝样例，不发布。依赖 T010、T011。核对 FR-009、SC-011。

<a id="plugin-scopes"></a>
## 2026-12-18 · 基础制品

按[规格](spec.md#plugin-scopes)与[计划](plan.md#plugin-scopes)拆分。负责人为父会话，写入限本仓。T001 盘点与 T002 契约接收已完成。T003 制品复建、消费联验、用户验收与发布按各自范围推进。下列任务的完成标准限本仓独立交付，跨仓联验回执在原任务下另记，不能作为创建交付物的前置条件。

### P0 · 目录和知识库

<a id="t001-inventory"></a>

按[本轮授权](../../docs/authorization.md#plugin-inventory-t001)完成[逐项盘点](research.md#t001-inventory)。8 个本机市场 ZIP 与同版公开校验清单相符，另核两种完整引擎和一份内部受限样本，均未运行或重新签发。12 份 SDK 锁验证通过。[检查器反例](../../scripts/test_check_inventory.py)验证未知清单、重复身份、缺包、同版异摘要与不支持的旧贡献均拒绝，[5 项通过](../../.data/logs/t001-negative-final.log)。T002 按 T031 的导出版本和摘要独立接收，再核兼容与拒绝样例。

- [x] T001 [US1] 对照当前索引、实际制品和引擎清单，逐项列出范围、许可、平台、缺项及依赖。依赖既有 001–004 制品说明。核对 FR-001、SC-001。
<a id="plugin-contract-t002"></a>

**T002 · 父会话。** 按[接收授权](../../docs/authorization.md#plugin-contract-t002)独立核收 [Host 014 T031](../../../aboard-host/specs/014-unified-workspace/tasks.md#plugin-contract-t031) 的 `plugin-modules v1-rc.1`。整包 SHA-256 `f7b3f0242815ea21713f3c65c3cd75f1dda3d41c372c2b97913a0a581732d67e`，核对 [锁定项](../../module-contract.lock.json) 中的 OpenAPI 及兼容清单摘要。运行 `python -B scripts/verify.py modules`，在独立临时目录运行归档自测及插件仓样例，[17 项通过](../../.data/logs/feedback/modules-a2yte0qy/modules.log)。既有 12 份 SDK 锁[复验通过](../../.data/logs/feedback/contract-lpph_nc8/contract.log)。旧索引条目只映射发现元数据，未取得核验时不能声明安装、控制台或执行权。依赖约束与实际固定包分开验证。后续 T003 可据此复建，实装与联合验收另记。

- [x] T002 [US1] 接收 Host 014 T031 公开导出物及摘要，锁定依赖，验证目录和声明的兼容、拒绝样例。依赖 T001、Host 014 T031。核对 FR-001、SC-001。
- [ ] T003 [US1] 独立复建商品、SAG Wiki 和替代检索样例，交付依赖对照、命中预期和包指纹供双区联验。依赖 T002、001 T007 和 T011。核对 FR-002、SC-002。

### P1 · 多入口和控制台

- [ ] T004 [US2] 交付计算双入口、角色与引擎的组合及降级样例，逐项验证独立执行预期。依赖 T002、Host 014 T037。核对 FR-003、SC-003。
- [ ] T005 [US2] 锁定控制台 SDK，交付只读跨区任务中心及双范围样例，核验字段、失效、越权和非法贡献。依赖 T002、Host 014 T039。核对 FR-003、SC-004。

### P2 · 最小安装与模板

- [ ] T006 [US3] 交付可选实现的独立包、大小、摘要和依赖清单，对照同版复用与缺包。依赖 T003、T004、T005。核对 FR-004、SC-005。
- [ ] T007 [US3] 接收组合模板格式，交付空白、运营、研究模板和裁剪后的独立预期，验证无凭据、无代码和错误依赖拒绝。依赖 T006、Host 014 T042。核对 FR-004、SC-005。
