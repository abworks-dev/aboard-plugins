# 插件开发指南

## 功能开发流程

按明确目录维护[需求](../specs/001-independent-retrieval/spec.md)、[计划](../specs/001-independent-retrieval/plan.md)和[任务](../specs/001-independent-retrieval/tasks.md)。阅读[仓库规则](../AGENTS.md)，核实当前授权和目标。仓内独立开发，不改宿主协议或工作台。用合成样本，按公开契约核对区间、设置及取消语义。只交付经本地测试的包和摘要，保留失败结果。

精确算术使用[独立计算规格](../specs/002-compute/spec.md)、[设计](../specs/002-compute/plan.md)和[交付记录](../specs/002-compute/tasks.md)。按[开发命令](compute.md)创建新工程，检索工程保留原有版本锁。

[工作流和智能体定义](../specs/003-definitions/spec.md)的 JSON 样例只提供受限声明。按[交付设计](../specs/003-definitions/plan.md)独立校验样例版本与来源，不携带可执行代码或工作区权限。

[售后答疑智能体包](../agents/support/support.go)使用 [v0.10.0 锁](../agent.lock.json)，另含原生适配程序。运行 `python -B scripts/build_agent.py --verify-clean --out .data/logs/support-fresh`，每次使用新的输出目录。核对两版 ZIP、同名校验文件及干净目录复建结果。1.0.0 提供 Pi 对话，1.1.0 提供 Eino 核对。适配器根据引擎、已选工具和追问标记选择回答方式。不要将账户、模型地址、工作区内容或授权写入包中。

## 快速验证

按[工具维护范围](authorization.md#engineering-feedback-20261215)在本仓运行 `python -B scripts/verify.py contract` 校验十份 SDK 的锁、摘要与文件集合。替换末项为 `outline`、`passages`、`knowledge`、`compute`、`workflow`、`agent` 或 `definitions` 只验对应模块。`all` 顺序执行，首个失败返回非零，耗时与诊断留在本仓 `.data/logs/feedback/`。这些检查不出包，SDK 变更和正式交付仍走下述独立复建与接收流程。

多字段示例用 `python -B scripts/build_models.py --verify-clean --out .data/logs/models-fresh`，指定新的目录，保留原包。

闲鱼商品管理 1.1.0 用 `python -B scripts/build_business.py --verify-clean --out .data/logs/goods-fresh`。复建旧版 1.0.0 加 `--legacy`。请为每次复建指定新目录。

[订单结算](../workflows/settlement/settlement.go)使用 [v0.9.0 锁](../workflow.lock.json)。运行 `python -B scripts/build_workflow.py --verify-clean --out .data/logs/settlement-fresh`，每次换新目录。检查两版目录、参数、入口权限、程序指纹及干净目录逐字节复建。

## SDK 升级

由 Host 提供带版本的导出物和独立核准的指纹，核对来源、版本和文件集合后再更新锁。不得引用相邻源码或用本机替换路径交付。运行用例见[仓库说明](../README.md)。
