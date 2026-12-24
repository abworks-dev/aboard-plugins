# 引擎实施与验收

- [x] T001 [US1] 父会话核验 SDK、独立构建通用 Eino 引擎并验证编译、分支和恢复。依赖 Host 引擎 SDK。验证 SC-001。
- [x] T002 [US1] 父会话交付独立样例并核对同包多流程的实际运行及冷查。依赖 T001 与 Host、工作台联调。验证 SC-002。

- [x] T003 [US2] 父会话实施独立有限图解释器与受限样本，验证无相邻源码的离线复建与能力拒绝。依赖公开 SDK。验证 SC-004。
- [x] T004 [US2] 父会话核对固定平台与原三模板的真实双引擎替换、卸载和历史。依赖 T003 及消费方联合验证。验证 SC-003。

<a id="engine-v2-domain-cutover"></a>
## T001/T002 Eino 域制品切换

2026-12-22，按调用方迁移授权，插件仓以 Host 固定产品 worker 作为不可变迁移输入，使用公开 SDK v2.1.0 只打包域清单。SDK ZIP SHA-256 为 `ef294175c379a2f82c71caedd518f3f40d96d1400533581482094462b9627e14`。产品 worker `aboard-workflow-eino.exe` SHA-256 为 `bc6dfac506ad3c5ca2131cc264a2db53a12dafa6a52b903ae9e8ea44ce0a835f`，由 Host runner 交付；本仓不导入 Host 私有源码。

v2 清单的 `actions` 为空，`domains` 唯一项为 `workflow.engine` / `Eino` / `aboard-workflow-runtime/1`。归档 [ZIP](../../.data/logs/plugin-engine-product-final-1222/aboard.engine.eino-2.0.0-windows-amd64.zip) SHA-256 为 `1c864ee58b159e7c41d687c1bb1fc702e51d25568724a0b002be0febaea0190b`。公开 SDK CLI `pack`、`inspect`、`validate` 通过，两轮独立打包字节一致。实际产品 worker 的 `--probe` 精确输出固定 Eino RuntimeFrame profile。

[RuntimeFrame 证据](../../.data/logs/plugin-engine-product-final-1222.log)覆盖 `start → node-call/reply → route-call/reply → end`、`needs-material` 分支、取消和迟到旧回复拒绝，进程退出和应答后 EOF 均核对。日志验证合成工作流和 Host 交付的固定 worker。旧 Eino 1.0.0 源和锁保留；旧专用 builder 已固定历史文件清单，历史包复建仍匹配原摘要。2.0.0 的证据限冻结二进制复打包。

<a id="eino-workflow-sdk-source-delivery"></a>
## T001/T002 Eino 2.1.0 独立源码复建

2026-12-23，按用户继续迁移授权接收 Host 的公开 Workflow SDK `v1.0.0`，归档 SHA-256 为 `fe2a67d189e73324c0007df0e1724a5216768cb73fde5326a07e9ded2cccfd27`，生成 DTO 的 OpenAPI 指纹为 `28d5379c8d885338d75e769f7dd9d6943e1897a11cbe5f394d07798a8e24bea2`。Plugins [作者源码](../../workflows/eino/v2/source/)只依赖该公开模块和 Eino v0.9.22。Workflow SDK 保有类型化帧与定义校验；本仓只实现图调度。构建没有替换模块，使用上游 Sonic v1.15.0 的 Go 1.27 标准 JSON 回退。[复建方法](../../workflows/eino/v2/README.md)

Windows amd64 Go 1.27.2 在两个独立空缓存目录中复建。两轮模块从文件代理取得，编译和测试时关闭代理。公开插件 SDK v2.1.0 验证 ZIP 与域声明 `workflow.engine` / `aboard-workflow-runtime/1`，动作列表为空。每轮真实 worker 通过 ready、needs-material、祖先数据绑定、取消与迟到回复用例，均核对退出与标准输出 EOF。将作者目录和两份公开 SDK 归档单独复制后复跑，归档仍逐字节相同，错误 SDK 摘要在出包前被拒。[源码复建](../../.data/logs/plugin-engine-source-1223.log) · [隔离复跑](../../.data/logs/plugin-engine-source-detached-1223/build.log) · [SDK 摘要拒绝](../../.data/logs/plugin-engine-source-detached-1223/reject.log)

[Eino 2.1.0 ZIP](../../.data/logs/plugin-engine-source-1223/aboard.engine.eino-2.1.0-windows-amd64.zip) SHA-256 为 `f06b8fc6be09c2faac267b538d87af75d0892d66834657aaceb9857f51d5ee8b`，worker 为 `4377d45e030ad16ff66ff98fd6785612d09e05c13f6b45cf8f3bb10a0f8a8962`。

同日，Host 的 `TestWorkflowPlatformFormalProduct` 使用同一 ZIP 摘要，在合成工作区通过核准安装、绑定和启动。运行的一个调用已物理结束并释放。停用和移除制品后关闭、重开工作区，原回执和结果仍可读取。该日志也记录用途与范围校验、未知结果处理和原调用收尾回归通过。[Host 联验](../../../aboard-host/.data/logs/workflow-sdk-1223/source-built-host-interop.log)

<a id="eino-linux-source-delivery"></a>
## T001/T002 Eino 2.1.0 Linux amd64 作者交付

2026-12-23，使用同一 Workflow SDK `v1.0.0` 和 Linux 可用的插件平台 SDK `v2.2.0`，后者的 ZIP SHA-256 为 `eb0b06a6f528758743f02fd45fba08e7bccd7a3f21bb702e0cde6e2e4ba39814`。Go 1.27.2 在两个独立目录和空缓存中离线交叉构建 Linux amd64。两轮均通过公开 SDK 的 `pack`、`inspect` 和 `validate`。已安装的 WSL Ubuntu 直接执行该 ELF，两轮均验证 ready、needs-material、祖先数据绑定、取消、迟到回复、退出码和应答后的 EOF。Linux stdin 在进程入口配置为可中断的读流，使 SDK 能关闭并收尾。[Linux 复建日志](../../.data/logs/eino-linux-source-1223.log)

[Linux ZIP](../../.data/logs/eino-linux-source-1223/aboard.engine.eino-2.1.0-linux-amd64.zip) SHA-256 为 `902bd1f3bfcdf128193247708e712152d4f2071243cb1ce6031e3c6f61cbe3d5`，包含 `manifest.json` 和 `worker`。包内 ELF SHA-256 为 `e9c1293e97a850f19c8cfb80e379b95065793311b22bd568d0e951e484dd4d26`。分别核对[整包校验文件](../../.data/logs/eino-linux-source-1223/aboard.engine.eino-2.1.0-linux-amd64.zip.sha256)和[worker 校验文件](../../.data/logs/eino-linux-source-1223/worker.sha256)。清单平台为 `linux-amd64`，唯一域为 `workflow.engine` / `aboard-workflow-runtime/1`，动作列表为空。包的执行权限由可信暂存步骤设置。

Windows 默认入口以 SDK v2.1.0 复建，完整 ZIP 与原 2.1.0 ZIP 逐字节一致。[Windows 复验日志](../../.data/logs/eino-windows-final-recheck-1223.log)

[许可输入清单](../../.data/logs/eino-linux-source-1223/third-party-licenses.json)在 ZIP 之外保存实际链接模块的版本、Go 摘要、原许可与 NOTICE 的路径及指纹，并记录 Go `LICENSE`、`PATENTS` 和 Aboard 对外发行授权仍未取得。Linux 作者验收已完成，Host 自托管安装、权限与部署验收另由 Host 记录。本轮未发布。

## 验证记录

<a id="engine-95"></a>
### 有限图解释器与原模板替换

父会话依据[第 95 批授权](../../docs/authorization.md#engine-95)，以 [v0.11.0](../../engine.lock.json) 实现[有限图解释器](../../workflows/finite/engine.go)，以 [v0.12.0](../../engine-auto.lock.json) 构建[无人工复核样本](../../workflows/finite/auto.mod)。[离线测试与复建](../../.data/logs/engine95/build.log)覆盖精确比较、前向边、16 节点上限、两种等待与恢复、取消和异常停止。两包各建两次，逐字节一致。[完整包](../../delivery/finite-1.0.0/aboard.engine.finite-1.0.0-windows-amd64.zip)为 3,542,969 字节，SHA-256 `ce326cf3ae1422399c536fb2b4f931fad3e1ad24b5b65fead043a11634dfa105`。[受限样本](../../delivery/finite-1.0.0/aboard.engine.finite.auto-1.0.0-windows-amd64.zip)为 3,544,533 字节，SHA-256 `853abdb1e610e49d88d57cd46dce380cc3afd76b2386b0e1bc0c4c08d66cf91e`。[九组独立检查](../../.data/logs/feedback/all-1r9b7_qx/results.jsonl)通过。Host [实包验证](../../../aboard-host/.data/logs/engine95/profiles.log)覆盖自动分支和未选分支含人工节点时的拒绝。交付目录与原日志在本机，未发布。

[第 9503 轮原回执](../../../aboard-workbench/.data/logs/engine95/9503/warm.json)与 [Host 验收](../../../aboard-host/.data/logs/engine95/9503.log)均对应冻结 `0.2.16-dev.111`。Eino 和有限图解释器复用同一任务和原发布版，每套各跑一笔订单、两次研读和三次库存复核。第三笔订单另验卸载 Eino 后升级检索及计算包。受限样本缺人工等待、旧审批归属失效均在提交前拒绝。[冷查](../../../aboard-workbench/.data/logs/engine95/9503/cold-audit.json)无新增业务写入，历史和四个会话按原身份核实，异人读取拒绝。首次采集容量失败和第二次账号 503 见 [Host T029](../../../aboard-host/specs/014-unified-workspace/tasks.md#engine-95)。本批结论限本地 Windows amd64 与受控模型，外部分发及市场上架未验。

<a id="engine-94"></a>
2026-12-17，父会话按[本批授权](../../docs/authorization.md#engine-94)核对 [SDK v0.11.0](../../engine.lock.json) 与 Eino v0.9.22。[测试与两次离线构建](../../.data/logs/engine94/graph2.log)均通过，覆盖精确比较、未命中、计算失败、等待和续跑、人工决定、16 节点上限、取消及回边拒绝。[独立包](../../delivery/eino-1.0.0/aboard.engine.eino-1.0.0-windows-amd64.zip)为 11,141,567 字节，SHA-256 `16027a643f7c0bfd20cd6dd981f3c4cea8eee6d215c09f567372d4f56114a9da`，仅含清单和引擎程序。早期[依赖验证失败](../../.data/logs/engine94/build.log)与[未注册分支终点](../../.data/logs/engine94/rebuild.log)已分别按先查依赖、先注册节点修正。Go 1.27.3 下 Sonic 提示回退至标准 JSON 实现。[八组离线检查](../../.data/logs/feedback/all-5i3es1rd/results.jsonl)含 11 份 SDK、[两份新增模板与反例](../../.data/logs/feedback/all-5i3es1rd/definitions.log)。[构建方法](../../docs/development.md#通用工作流引擎)不依赖相邻仓源码。

[第 9401 轮消费回执](../../../aboard-workbench/.data/logs/engine94/9401/warm.json)与 [Host 端核对](../../../aboard-host/.data/logs/engine94/9401.log)对应冻结开发版 `0.2.16-dev.104`。同一启用号调度[订单](../../definitions/2.0.0/order.flow.json)三次、[资料研读](../../definitions/2.1.0/reading.flow.json)两次、[库存复核](../../definitions/2.1.0/quantity.flow.json)三次。停用再启用不能接管旧等待。[冷查](../../../aboard-workbench/.data/logs/engine94/9401/cold-audit.json)无业务写入。第三笔订单在委派后按原号恢复查询，未重派。外仓与忽略目录证据限本机取回。本批未上架、发布或核准外部分发。
