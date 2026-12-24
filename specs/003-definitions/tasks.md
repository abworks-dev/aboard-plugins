# 定义交付记录

- [x] T001 [US1] 父会话交付两个版本化、无执行代码的样例，按 SC-001 校验字节及消费者拒绝分支。
- [x] T002 [US1] 父会话核实本区原有预览、应用、执行与复读。依赖 T001、Host 014 和 Workbench 011。

- [x] T003 [US2] 父会话按 SC-002 交付两版售后答疑插件、版本锁和可独立复建的适配程序。依赖 Host 014 T024 的公开契约。

- [x] T004 [US3] 父会话按 SC-003 交付订单与售后两份可移植定义，验证干净副本、拒绝反例和消费端交接。依赖 Host 014 T027 的公开契约。

<a id="support-role-v2-cutover"></a>
## T003 售后角色计划接入 v2

2026-12-22，沿用[售后角色授权](../../docs/authorization.md#agent-90)的业务范围，按[调用方迁移授权](../../../aboard-host/docs/authorization.md#plugin-consumer-cutover-20261222)交付[售后角色计划 2.x](../../agents/support/v2/README.md)。Pi 对话版和 Eino 核对版各自锁定运行时、布局和工具候选。两包的工作区动作均为 `agent.role.plan`。Worker 只根据已选工具与追问标记返回风格；角色元数据与工具候选以独立声明交付。Host 保有调用授权和模型会话。

- Pi 2.0.0 的 [ZIP](../../.data/logs/plugin-support-cutover-1222/pi/aboard.agent.support-2.0.0-windows-amd64.zip) SHA-256 为 `a36ccd3c0f0b8bfe90b81691018c59475b75e4335357e78f6a731deed0d5d141`，worker 为 `177f6f2adef7ba5a858fe040e65012d8f881d2951f1367c4c44b6958fd565ec4`。[角色声明](../../.data/logs/plugin-support-cutover-1222/pi/role-contribution.json)为 `1b3d1a7ea8787f361d51fa1771ea5e54dc49505b976c6994f21e21b244df74f8`。
- Eino 2.1.0 的 [ZIP](../../.data/logs/plugin-support-cutover-1222/eino/aboard.agent.support-2.1.0-windows-amd64.zip) SHA-256 为 `5215c6b85c892195e4442cb206fbbae4b14889c7eb8e3c6df45e92e292ba8954`，worker 为 `613ee2dca8e73d696dee2769583fdf432a945478708f65457b20d83b66b598ec`。[角色声明](../../.data/logs/plugin-support-cutover-1222/eino/role-contribution.json)为 `6631f49352499353ee5fbec8668da12b7023bfefe7d3791d0a1fcdfc4045663b`。

使用[冻结 SDK v2](../../pluginsdk-v2.lock.json)与 Windows amd64 Go 1.27.2，两轮离线复建的 ZIP、worker 和旁置声明摘要一致。真实处理函数与编译后进程分别通过 Pi 的 3 条与 Eino 的 9 条正向量，并拒绝错误运行时、带工具追问和 Pi 未列工具。输入模式和取消检查通过，公开 CLI 可打包、只读检查和核对合成向量。错误 SDK 摘要在出包前被拒。旧制品和多轮入口保留至 Host 受控联验。[复建日志](../../.data/logs/plugin-support-cutover-1222.log) · [仓内隔离复跑](../../.data/logs/plugin-support-cutover-1222-recheck.log) · [SDK 拒绝日志](../../.data/logs/plugin-support-cutover-1222-reject.log)

<a id="pi-runtime-ag001-20261223"></a>
## T003 Pi 多轮运行时制品复核

2026-12-23，按[分阶段迁移授权](../../../aboard-host/docs/authorization.md#staged-migration-implementation-20261223)执行 [Host 020 AG-001](../../../aboard-host/specs/020-agent-capability-plugin/tasks.md)。Plugins 制品代理使用 [Agent 作者工具](../../agents/runtime/README.md)的独立副本，离线复建 `agent.runtime` 域描述包及 `aboard-agent-runtime/1` 资产。Plugins 当时的 Git 基线为 `55c311b14dc1346f85d157e4181981dda4bb01ab`，作者目录未纳入该提交，按[本次输入摘要](../../.data/logs/agent-runtime-ag001-verify/inputs.sha256)标识实际代码字节。两平台的资产与域包、清单、pin 和构建记录逐字节匹配现有交付。公开 SDK v2.3.0 ZIP 的 SHA-256 为 `ca8bfcf1e35fcf83fe8c90bcb69c6e4a787ec53fc809cfefd83cd4e5692b84d9`。构建使用 Windows Python 3.11.9、Go 1.27.2 和公开 SDK 的 `pack`、`validate`。[复建命令](../../.data/logs/agent-runtime-ag001-rebuild.sh) · [Windows 复建记录](../../.data/logs/agent-runtime-ag001-verify/windows-rebuild.log) · [Linux 复建记录](../../.data/logs/agent-runtime-ag001-verify/linux-rebuild.log)

| 平台 | 域 ZIP SHA-256 | 资产 ZIP SHA-256 | pin SHA-256 |
| --- | --- | --- | --- |
| Windows amd64 | `5ca44a08fef40f48bbea04693315d012734b853ad8febcf6ede4ef46fe55dec4` | `6a6f15dfe614086c4670794b44ca426f2015b3a194f61d392006392011d9edc2` | `fb4ddf8b741fb207aa64b1a52d4fb0ecf9265bc3e440745aee5091f889b2421e` |
| Linux amd64 | `09027af9518a33085fa41c219ac5b0fb8eeb316fe4ded466e60a7f450408e939` | `11d463b9e94c772e3e421fd000173fe55dafe8a3c32d6a13cb7b50008a8b0129` | `cedc311073001224724c2705addd51a6bb40823204863510f2ef0f86cedba984` |

- Windows 源修订是 Host 保留的 [008 合成导出](../../../aboard-host/.data/logs/008-validation/agent-fixed-input-3410022680/qualification.json)，源 ZIP 摘要 `8d9d6484047b1aa445a3ddc53149b1c44a0f09b8a80944a4d108f48e554fc023`，许可标记 `LicenseRef-Synthetic008Fixture`。Linux 源修订是保留的 [012 Linux 本地验收导出](../../delivery/agent-runtime-1.0.0/linux-amd64/linux-source-evidence.json)，源 ZIP 摘要 `0c4f0a67909868eb462ae790d99941ae387d8b24994ecd714f90895aa35e20ee`。双方有相同的 JS 入口与 npm 锁，锁定 Pi 三个直接依赖为 `1.5.0`、Cordis 为 `3.18.1`。逐平台核对已物化的 10,903 个文件及锁内 90 个安装位置。保留源内已有 npm 许可文件，两份输入均缺少单独的 Node 许可文件。可用范围为本地合成验收，来源证明、Node 与第三方完整许可及正式投放由渠道所有者审核。[文件清单与拒绝记录](../../.data/logs/agent-runtime-ag001-verify/inventory-rejection.log) · [交付 SHA256SUMS](../../delivery/agent-runtime-1.0.0/SHA256SUMS)
- Windows 与 Linux 都使用各自的 Node v24.22.1 镜像。Windows 和 WSL Ubuntu 使用 Host 合成控制向量 `22aa1f0f93bcb3d6737cdcc6c778a2d61b97734aad01b1cd37b2a4c2a90b53bd`，`probe_assets.py` 收到对应 Pi `runtimeStaged` 且退出 0。各域描述程序在原生平台输出原 pin，均退出 0。Linux 首轮在 Windows 挂载盘展开时触及外层 100 秒上限，改用 WSL 原生临时目录复跑通过。加载相反平台、缺少生成绑定文件或提供错误资产摘要均被既有入口拒绝，退出 1。错误资产摘要的物化没有创建目标目录。[Windows 探针](../../.data/logs/agent-runtime-ag001-verify/windows-native.log) · [Linux 探针](../../.data/logs/agent-runtime-ag001-verify/linux-native-retry.log) · [作者测试](../../.data/logs/agent-runtime-ag001-verify/author-tests.log)
- Windows 资产内生成绑定 `bindings/host_runtime.mjs` 为 `64398353b4e5dbd21e995a21cc00e0e852f0467775f70712c6c1bc0717e2562d`，Linux 为 `c122f22d7e46474e7e59a52d8c8f590e84c501af779c97609c5063b48fb7601e`。复核时 Host 树中的公开生成绑定为 `33213c21acc00199bfbdd765dbdfd84954e67df4a8de5954dc466ae41343eab6`。两份冻结闭包通过同一控制向量，当前 Host 正式启动、会话、工具、取消、冷读和平台投放兼容性由 AG-002、AG-003 验收。此次为本仓作者侧证据，保留冻结交付、跨仓锁和现有代码。

<a id="eino-runtime-ag006-20261223"></a>
## T003 Eino ADK 原生运行时作者候选

2026-12-23，按[分阶段迁移授权](../../../aboard-host/docs/authorization.md#staged-migration-implementation-20261223)执行 [Host 020 AG-006](../../../aboard-host/specs/020-agent-capability-plugin/tasks.md)。独立候选 `aboard.agent.runtime.eino-adk@1.0.0` 使用 Eino ADK v0.9.22 的 `ChatModelAgent` 与 `Runner` 执行文本回合，通过冻结 Agent SDK v1.0.0 的类型及严格校验交换控制与 Run 帧。Host 端模型网关保有实际执行权。候选不通过旧 `runtimeExecutorRequest` 转发到 Host 内置 Eino。[作者代码、能力和复建方法](../../agents/runtime/eino/README.md)

Agent SDK ZIP SHA-256 `e081b6eb4b483f166eb6912b2152ef082bc4d654ce0340bb421e83916aac65f9`，生成 OpenAPI SHA-256 `fdf74eae2f10f803da65e73ede4c085406e40ba2e7a6dfcf4ee4b1721d8db356`。平台 SDK v2.3.0 ZIP SHA-256 `ca8bfcf1e35fcf83fe8c90bcb69c6e4a787ec53fc809cfefd83cd4e5692b84d9`。Eino Go 模块 `h1:qBSgj+H5geYTysjta/bgdE9OVXX+9MVXP74vA6QA4GQ=`，[完整模块锁](../../agents/runtime/eino/go.sum) SHA-256 `6157d43446b842a579b276cd8bfd68a81ef8d494287e4489df260bba678b0d5e`。Plugins Git 基线 `55c311b14dc1346f85d157e4181981dda4bb01ab`，新增作者源码以候选旁置 `build.json` 中的文件摘要标识。[复建命令](../../.data/logs/agent-runtime-ag006-build.sh)

| 平台 | 候选 v2 ZIP SHA-256 | Worker SHA-256 |
| --- | --- | --- |
| Windows amd64 | `0d7d86e2b91b3af9e2196ea35ea253528d9b9570459517a64f7e6ad6eff9506d` | `99435d98d07dbd0f6ea382f4271b26c4eb2ed1311a207cff6b93b5c14da35337` |
| Linux amd64 | `5d4c4bd8107fc41280beaec92c20648337b0fb31e5346ae43c45fa8e8b0127aa` | `c361b0181e4a7aa2a61749565079c6c62a85d3f60c0832fc6be0f70dd9415004` |

- Go 1.27.2 在独立目录和独立缓存复建两次，逐字节相同。公开平台 SDK 通过 `pack`、`validate` 检查归档，错摘要返回 1。ZIP 只含 v2 清单和当前平台 worker。早期 `go mod tidy` 所需的上游测试依赖不在本地缓存。按已锁编译依赖完成 `go mod download` 与 `go mod verify`，关闭代理后构建。Sonic 通过上游实现退回 Go 标准 JSON。[Windows 复建](../../.data/logs/agent-runtime-ag006/windows-build-lock.log) · [Linux 复建](../../.data/logs/agent-runtime-ag006/linux-build-lock.log)
- 从 ZIP 提取的两个 worker 均原生跑过合成探针。覆盖 stage、publish、check、同 Session 两轮受控模型调用和 Host 历史原样回放，游标到 `4`。测试模型拒绝、未知状态、坏游标、用户取消、截止、撤权后的迟到回复、错运行时和代次、重放及超长帧。终态应答核对 `hostAck` 与 `runtimeQuiesced` 关联，cutoff、discard 后观察进程退出。已核验 Windows 与 WSL Ubuntu 两个原生平台。[Windows 探针](../../.data/logs/agent-runtime-ag006/windows-probe-final.log) · [Linux 探针](../../.data/logs/agent-runtime-ag006/linux-probe-final.log)
- 候选以 `agent.runtime`/`aboard-agent-runtime/1` 声明域，`actions` 为空。支持每个进程一个工作区绑定、一次一个在途 Run、文本历史回放和 Host 模型网关。工作区角色请求业务工具时，候选直接结束该次执行并报告失败。归档内是直接运行的进程，启动零参数且无需 Node、配置文件或其他资产。现有 Host Node 闭包没有对这个 Go 进程的准入路径。独立包完成作者验证，Host 原生准入、同区并存、真实权限与冷读由后续原任务验证。[许可清单](../../.data/logs/agent-runtime-ag006/windows-amd64/third-party-licenses.json)
- Eino Apache-2.0 原许可随候选旁置。Windows/Linux 的 25 个模块条目中，24 个有独立许可或 NOTICE 文件，共 28 份。Agent SDK 公共导出本身没有附单独许可文件。作者验证仅用本地合成数据，发行仍须渠道审核。

<a id="delegated-support-ag009-20261223"></a>
## T003 AG-009 售后起草与只读复核作者样例

2026-12-23，按[分阶段迁移授权](../../../aboard-host/docs/authorization.md#staged-migration-implementation-20261223)交付 [Host 020 AG-009](../../../aboard-host/specs/020-agent-capability-plugin/tasks.md) 的 Plugins 子件。[样例目录](../../agents/support/delegated-review/README.md)只含两份现行 `agent-definition-v1` 角色定义、一个合成输入和作者结果向量，以及离线归档和探针工具。两份定义均 `tools:[]`、无 `adapter`，不含发送、改工作区、工具执行、审批或退款权限。`cases.json` 中草稿绑定 `pi@1.5.0`，只读复核绑定 `eino-adk@1.0.0`。运行时名称是作者用例的预期选择，由 Host 在实例目录、工作区绑定和每次派发中核准；模型结果不含运行时身份，也不创建正式实例。

现行 [Host 角色适配器入口](../../../aboard-host/internal/installation/agent_platform_role_windows.go) 的 `newAgentPlatformRoleInput` 只允许 `pi`、旧 `eino`，现有 [Plugins 角色计划适配](../../agents/support/v2/main.go)也只认旧标识。因此不改写这些入口或把 `eino-adk` 冒充 `eino`。原生定义走无插件适配器的 `AgentDefinition` 边界；Host 将运行时、原资料、scope、预算、派发及审批分别绑定。[合成向量](../../agents/support/delegated-review/cases.json)中的 `draft`、`verdict` 和 `findings` 是作者候选结果形状，不宣称已冻结的 Host 正式结果 Schema。结果不带来源编号、原任务原号、批准或发送动作，引用保留由 Host 实施。

| 作者交付 | 实际 SHA-256 |
| --- | --- |
| [独立样例 ZIP](../../.data/logs/agent-delegation-ag009/final-a/support-delegated-review-author.zip)（3,339 字节） | `d0a46210e0391db6e684e88b3c7dfe882a4fb5c966ab6a87f9ea38af6849f5a1` |
| [draft.agent.json](../../agents/support/delegated-review/draft.agent.json) | `029e15f909244d2d23a697a3e17ada2a10e689d22468098034d692878249499f` |
| [review.agent.json](../../agents/support/delegated-review/review.agent.json) | `e09e9bb4a65b95c5ee5db38f00adf1d6bc4b5426ebdef7a0bcd6fa68a4d400ea` |
| [cases.json](../../agents/support/delegated-review/cases.json) | `269e3dfbf31834ed5869f9d55f550f70810788e4d44a772116869f53152f047e` |

- 最终归档用同一构建器在两个新目录分别生成，字节一致，内附清单验证通过。[构建记录](../../.data/logs/agent-delegation-ag009/build-final.log) · [Windows 真进程记录](../../.data/logs/agent-delegation-ag009/windows-final.log) · [Linux 真进程记录](../../.data/logs/agent-delegation-ag009/linux-final.log)
- 探针按冻结摘要重新打开 AG-001 的 Pi 平台物化材料、AG-006 的原生 Eino ADK 候选，使用本地合成 Host 替身调用原生进程。Windows 与 WSL Ubuntu 都通过协议、公布能力、原句柄和退出检查。起草只接受限定长度的 `draft`；复核接受有依据的 `supported` 和指出资料不足的 `needs_revision`，意见每条长度受限、条数受限。额外输出字段、重复键、伪造引用、结论与意见不一致均被结果校验拒绝，合成模型拒绝及两个运行时的越权工具调用都报告失败。测试没有模型请求到工具端口，也没有批准或发送端口。[探针源码](../../agents/support/delegated-review/probe.py)
- 输入替身标签 `fixture-case` v3 与 `fixture-policy` v2 的实际文本字节摘要分别是 `b87ed8ca3879f78c2cd1a4f315f48c1b91afc7f86e097ed8c8162122daa5cd76`、`ff6e99a832ae5dba435fdcb79df95b920e452c630a30d7318981f16cb516cbea`。它们仅用于作者合成探针，不是 Host 资源号。初版探针误期待已发布的 Pi 句柄在 cutoff 后可 discard；按原实现修正为保留实名供调查，并对 Pi 拒绝与原 Eino 候选成功分别断言后，两平台均通过。真实授权、预算、审批、正式 018 Action 传输、工作流父子原号、冷读与用户验收由 Host 联验。

<a id="templates-93"></a>
## T004 独立业务模板

2026-12-17，父会话按 [SC-003](spec.md#templates-93) 和[交付设计](plan.md#独立模板)交付[订单金额核算](../../definitions/2.0.0/order.flow.json)和[售后复核员](../../definitions/2.0.0/support.role.json)。目录版本为 2.0.0，两份模板各为第 1 版，按[摘要清单](../../definitions/2.0.0/SHA256SUMS)独立核对。运行 `python -B scripts/check_definitions.py` 完成[干净副本和反例检查](../../.data/logs/templates93/independent.log)，拒绝多余适配器、伪造发布、缺失需求和文件漂移。两份原生程序包不参与导入。

[工作台 WB223](../../../aboard-workbench/specs/011-unified-workspace/tasks.md#templates-93) 在 dev.97 使用同一对字节，[热态回执](../../../aboard-workbench/.data/logs/templates93/9301/warm.json)保存原文件摘要。[Host T027](../../../aboard-host/specs/014-unified-workspace/tasks.md#templates-93)记录两版角色和流程发布的重开、异人拒绝及作者工具与受测版本的协议差异。此处只核对样例和交接。执行引擎替换、正式发行与用户接受未验。原始诊断保留在各仓本机忽略目录。

<a id="combination-91"></a>
## T003 组合消费复核

2026-12-16，父会话按[第 91 批授权](../../docs/authorization.md#combination-91)用[七包清单](../../delivery/combination-91/SHA256SUMS)核对两版原件。[9101 回执](../../../aboard-workbench/.data/logs/combo91/9101/warm.json)中，售后答疑包 1.0.0 的 Pi 会话未调用工具。换用 1.1.0 版后，Eino 在三个独立会话中各按序检索、复算一次，结果经人工确认。回退原版产生新的启用号，旧配置仍停用。[重启和异人拒绝记录](../../../aboard-host/.data/logs/combo91/9101.log)仅验证本机模型替身和这次安装组合，未改日用授权。

<a id="agent-bundle-90"></a>
## T003 售后答疑智能体包

2026-12-16，父会话按 [SC-002](spec.md#agent-bundle) 接收 [Host T024](../../../aboard-host/specs/014-unified-workspace/tasks.md#agent-bundle-90) 导出的 [SDK v0.10.0](../../deps/pluginsdk-v0.10.0.zip)，[锁定摘要](../../agent.lock.json)为 `d3d95ca0bc72a4f11800cbaefa161c102408e695c73fd32be136d16106a60093`。[适配程序](../../agents/support/support.go)随角色指令、候选工具和试用布局独立交付。Pi 对话版只列读取版本，Eino 核对版另列检索和计算。两版的工具默认都不授予。

- [1.0.0](../../delivery/support-1.0.0/aboard.agent.support-1.0.0-windows-amd64.zip) 的 [SHA-256](../../delivery/support-1.0.0/aboard.agent.support-1.0.0-windows-amd64.zip.sha256) 为 `ce02344e89ee3ff030a34a753da9e1b85411a6f7badbffd44f12b4bea7922a75`。
- [1.1.0](../../delivery/support-1.1.0/aboard.agent.support-1.1.0-windows-amd64.zip) 的 [SHA-256](../../delivery/support-1.1.0/aboard.agent.support-1.1.0-windows-amd64.zip.sha256) 为 `4b0ebf4169a093e15b8c4209e0837040be94b45fb9ea75f232894154c85658f8`。

[干净目录离线复建](../../.data/logs/agent90/build.log)与交付字节相同，[本仓八组检查](../../.data/logs/feedback/all-af0xdjxt/results.jsonl)通过。[适配用例](../../agents/support/support_test.go)拒绝错误引擎、未列工具与带工具追问，取消不出计划。非规范包由 [Host 准入检查](../../../aboard-host/.data/logs/agent90/first.log)验证。[工作台 WB220](../../../aboard-workbench/specs/011-unified-workspace/tasks.md#agent-bundle-90)和[三端联验](../../../aboard-host/.data/logs/agent90/9002.log)覆盖原区两版、停用、重启和异人拒绝。测试使用本机模型替身。诊断仅本机可取，未发布。

## 验证记录

独立配置与运行时可执行插件的交付各自验收。未授权发行。

- 2026-12-15 T001。父会话在 Windows 交付 1.0.0 [研读流程](../../definitions/1.0.0/reading.workflow.json)和[角色指令](../../definitions/1.0.0/reviewer.agent.json)。[原字节清单](../../definitions/1.0.0/SHA256SUMS)及[独立临时目录核验](../../.data/logs/definitions82.log)通过，追加单字节被拒。运行 `python -B scripts/check_definitions.py` 即可复核。[工作台定向验证](../../../aboard-workbench/.data/logs/desk-resume/suite82-final.log)包含错依赖、重复键、工具声明、夹带授权和未确认不写入。仅本机运行，未触发远端 CI。
- 2026-12-15 T002。父会话在 [Workbench 011](../../../aboard-workbench/specs/011-unified-workspace/tasks.md#同批输入与验证边界) 和 [Host 014](../../../aboard-host/specs/014-unified-workspace/tasks.md#验证) 使用同一对样例。角色指令填入空白草稿，正式保存后另存第二版并以第二版试用。流程首次取消预览无写入，确认第 4 版后验证两种实际出口，冷启动读回原结果。见[角色](../../../aboard-workbench/.data/logs/desk-resume/pair8201-agent.log)、[应用](../../../aboard-workbench/.data/logs/desk-resume/pair8201-route.log)及[联合运行](../../../aboard-host/.data/logs/desk-resume/pair8201.log)。日志仅本机可取。不涵盖将流程或角色交付为独立运行程序。
