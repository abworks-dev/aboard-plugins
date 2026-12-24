# 插件开发指南

## 功能开发流程

按明确目录维护[需求](../specs/001-independent-retrieval/spec.md)、[计划](../specs/001-independent-retrieval/plan.md)和[任务](../specs/001-independent-retrieval/tasks.md)。阅读[仓库规则](../AGENTS.md)，核实当前授权和目标。仓内独立开发，不改宿主协议或工作台。用合成样本，按公开契约核对区间、设置及取消语义。只交付经本地测试的包和摘要，保留失败结果。

精确算术使用[独立计算规格](../specs/002-compute/spec.md)、[设计](../specs/002-compute/plan.md)和[交付记录](../specs/002-compute/tasks.md)。按[开发命令](compute.md)创建新工程，检索工程保留原有版本锁。

[工作流和智能体定义](../specs/003-definitions/spec.md)的 JSON 样例只提供受限声明。按[交付设计](../specs/003-definitions/plan.md)独立校验样例版本与来源，不携带可执行代码或工作区权限。

[售后答疑智能体包](../agents/support/support.go)使用 [v0.10.0 锁](../agent.lock.json)，另含原生适配程序。运行 `python -B scripts/build_agent.py --verify-clean --out .data/logs/support-fresh`，每次使用新的输出目录。核对两版 ZIP、同名校验文件及干净目录复建结果。1.0.0 提供 Pi 对话，1.1.0 提供 Eino 核对。适配器根据引擎、已选工具和追问标记选择回答方式。不要将账户、模型地址、工作区内容或授权写入包中。

## 通用工作流引擎

[Eino 工作流引擎](../workflows/eino/engine.go)按 [SDK v0.11.0](../engine.lock.json) 和 [Go 依赖锁](../workflows/eino/go.sum)编译 `flow/1` 控制图。程序只处理节点访问、分支、挂起和继续。订单结算、通用计算和角色适配程序各自使用其他协议，不能作为引擎启用。业务定义直接使用[订单](../definitions/2.0.0/order.flow.json)、[研读](../definitions/2.1.0/reading.flow.json)或[库存](../definitions/2.1.0/quantity.flow.json)模板。交付更多模板不需要重新编译引擎。

在 Windows amd64 使用 Go 1.27.3。运行 `python -B scripts/build_engine.py --test` 验证图和等待位置。用 `python -B scripts/build_engine.py --verify-clean --out .data/logs/engine-clean` 在两个独立临时目录构建并核对字节，输出目录须为新路径。默认从本机 Go 下载缓存读取已锁定的公共依赖。全新环境可加 `--fetch-public`，仅从公共代理补齐依赖。SDK 始终来自本仓，测试和编译期间关闭代理。不要重建已有依赖锁。产物只含清单和原生引擎，核准完整 ZIP 后才可在本机安装。详见[独立交付边界](../specs/004-workflow-engine/plan.md)。

## 有限图解释器

[完整引擎](../workflows/finite/engine.go)使用 [v0.11.0](../engine.lock.json) 和 [go.sum](../workflows/finite/go.sum)。受限样本使用 [v0.12.0](../engine-auto.lock.json) 和 [auto.sum](../workflows/finite/auto.sum)，在程序、清单和进程协议中拒绝含人工复核的图。两份构建都从同一源码复制到各自的临时模块，只允许对应的公开 SDK 和标准库。无需 Eino 或相邻仓库。仅传控制图、起点和本次动作，调用效果由 Host 执行。

在 Windows amd64 和 Go 1.27.3 环境运行 `python -B scripts/build_finite.py --test` 检查两个配置。运行 `python -B scripts/build_finite.py --verify-clean --out .data/logs/finite-clean`，使用全新输出目录。每个包在两个临时目录分别构建，核对清单、程序、来源与 ZIP 字节，保留同名校验文件。锁已存在时不要再次初始化。安装前仍须按完整 ZIP 摘要核准可信原生程序。

切换试验沿用同一发布版、任务和输入，保留原引擎版本与启用号。核对切换前后的输出、执行分支和原审批拒绝，再单独验证卸载和冷启动。详见[本轮验收](../specs/004-workflow-engine/tasks.md#engine-95)。

## 快速验证

按[工具维护范围](authorization.md#engineering-feedback-20261215)在本仓运行 `python -B scripts/verify.py contract` 校验十二份 SDK 的锁、摘要与文件集合。替换末项为 `outline`、`passages`、`knowledge`、`compute`、`workflow`、`agent`、`finite` 或 `definitions` 只验对应模块。`all` 顺序执行，首个失败返回非零，耗时与诊断留在本仓 `.data/logs/feedback/`。这些检查不出包，SDK 变更和正式交付仍走下述独立复建与接收流程。

多字段示例用 `python -B scripts/build_models.py --verify-clean --out .data/logs/models-fresh`，指定新的目录，保留原包。

闲鱼商品管理 1.1.0 用 `python -B scripts/build_business.py --verify-clean --out .data/logs/goods-fresh`。复建旧版 1.0.0 加 `--legacy`。请为每次复建指定新目录。

[精确算术](../examples/calc/v2/README.md)和[订单结算](../workflows/settlement/v2/README.md)使用 [SDK v2 公共锁](../pluginsdk-v2.lock.json)。运行 `python -B -X utf8 scripts/verify.py compute --go $goV2` 或将 `compute` 改为 `workflow`，其中 `$goV2` 指向 Go 1.27.2。`all` 同时包含仍用 Go 1.27.3 的其他检查，混合环境应保留 `go` 为 1.27.3 并通过 `--go` 指定 1.27.2。用 `python -B -X utf8 scripts/plugin.py verify-clean --source workflows/settlement/v2 --go $goV2 --out .data/logs/settlement-v2-fresh` 复建当前结算包和模板。历史结算归档可通过 Go 1.27.3 运行 `python -B scripts/build_workflow.py --version 1.1.0 --verify-clean --out .data/logs/settlement-history` 逐字节复核。

在仓库根运行 `python -B scripts/verify.py modules`，核验锁定的 Host 模块结构归档并以 Node.js 22 或以上运行离线样例。它只读取本仓归档、锁和用例。旧 Go SDK 锁由 `contract` 单独核验，模块结构的版本不替代可执行包的 SDK 版本。接收记录见 [005 T002](../specs/005-plugin-scopes/tasks.md#plugin-contract-t002)。

`python -B scripts/verify.py extensions` 按 [作者试验包锁](../deps/extension-kit.lock.json)在临时目录运行依赖与策略边界样例。需要本机 Go 1.27.3 并关闭公网代理。它独立于旧运行 SDK，真实策略和制品能力仍由 Host 核收。见 [005 T022](../specs/005-plugin-scopes/tasks.md#plugin-evolution)。

## SDK 升级

由 Host 提供带版本的导出物和独立核准的指纹，核对来源、版本和文件集合后再更新锁。不得引用相邻源码或用本机替换路径交付。运行用例见[仓库说明](../README.md)。
