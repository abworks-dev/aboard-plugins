# 定义交付记录

- [x] T001 [US1] 父会话交付两个版本化、无执行代码的样例，按 SC-001 校验字节及消费者拒绝分支。
- [x] T002 [US1] 父会话核实本区原有预览、应用、执行与复读。依赖 T001、Host 014 和 Workbench 011。

- [x] T003 [US2] 父会话按 SC-002 交付两版售后答疑插件、版本锁和可独立复建的适配程序。依赖 Host 014 T024 的公开契约。

- [x] T004 [US3] 父会话按 SC-003 交付订单与售后两份可移植定义，验证干净副本、拒绝反例和消费端交接。依赖 Host 014 T027 的公开契约。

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
