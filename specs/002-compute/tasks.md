# 纯计算交付记录

- [x] T001 [US1] 父会话实现算术和向量回归，依赖锁定 SDK。
- [x] T002 [US2] 父会话验证作者命令和干净目录离线复建，依赖 T001。
- [x] T003 [SC-001] 父会话回交实包与指纹，对照 Host 双入口和撤权证据。

- [x] T004 [US3] 父会话扩展单位和日历、输出脱敏工程报告并以 SC-002 核对离线复建。依赖 T002。

- [x] T005 [US4] 父会话按 SC-003 独立交付两版工作流插件、离线复建和消费回执。依赖公开工作流 SDK。

<a id="combination-91"></a>
## T004、T005 组合消费复核

2026-12-16，父会话按[第 91 批授权](../../docs/authorization.md#combination-91)核对[七包清单](../../delivery/combination-91/SHA256SUMS)。[9101 回执](../../../aboard-workbench/.data/logs/combo91/9101/warm.json)中，已发布流程的计算节点前两次使用订单结算 1.0.0，第三次换 1.1.0，公式不变。智能体用独立授权的精确算术 1.2.0 复算，均为 101/2 元。撤销工具后[工作流试算](../../../aboard-workbench/.data/logs/combo91/9101/tool-revoked.png)仍通过。保留原版制品，未授予结算包智能体调用权，未执行交易。

<a id="workflow-bundle-89"></a>
## T005 订单结算工作流包

2026-12-16，父会话按 [US4、SC-003](spec.md) 用[工作流锁](../../workflow.lock.json)接收 Host `tools/export_plugin_sdk.py --workflow` 导出的 [SDK v0.9.0](../../deps/pluginsdk-v0.9.0.zip)，SHA-256 为 `e1a7acde6806224fe8a884afe18a2ba396b16d1f5b25705df29e4c9ec7c70b05`。Windows amd64 的[独立程序与节点资源](../../workflows/settlement/settlement.go)只供工作流使用。[七组独立检查](../../.data/logs/feedback/all-jmhe8h22/results.jsonl)和[干净目录离线复建](../../.data/logs/flow89/build.log)通过，覆盖精确分数、舍入、非法输入和节点声明。两版各自与原包逐字节一致。

- [1.0.0 两列三步](../../delivery/settlement-1.0.0/aboard.workflow.settlement-1.0.0-windows-amd64.zip) 的 SHA-256 为 `185a3cda1c75f28ca79c38eb587e9f52a1f2e25ae5286f5e0616730b48f41ebd`。
- [1.1.0 纵向四步](../../delivery/settlement-1.1.0/aboard.workflow.settlement-1.1.0-windows-amd64.zip) 的 SHA-256 为 `38b82236e256e7c1b6bbd68fe785d19549453caabe9cd9701dc3f390972b54fa`。在分摊前增加可编辑的服务费率。

[Host T023](../../../aboard-host/specs/014-unified-workspace/tasks.md#workflow-bundle-89) 与 [Workbench WB219](../../../aboard-workbench/specs/011-unified-workspace/tasks.md#workflow-bundle-89) 记录第 8901 轮实际接收。原版、升级及回退均命中以上摘要。甲区试算、取消切换、乙区隔离和重启查历史通过，异人不能读取。包和原始证据仅在本机留存。未发布，不含真实扣款、自动交易或用户验收。

## 验证记录

2026-12-16，父会话核对 T004 的 1.2.0 原包与 SC-001 两入口消费结果。第 85、86 批沿用下列摘要，未改包或 SDK。三种检索方案下通过工作流与智能体调用精确计算。甲区撤销智能体工具后，工作流试算仍得 `101/2`，乙区两个入口均无权，冷开后授权状态不变。原证由 Host 014、Workbench 011 各自任务页 `workspace-replacement-86` 保管。此项未重验单位和日历向量。

T004 · 2026-12-15。`verify.py compute` 与新增 29 个向量通过。[1.2.0](../../delivery/calc-1.2.0/aboard.examples.calc-1.2.0-windows-amd64.zip) SHA-256 `1232dcfb8f07a19267badd2424204d9aa464fe90458e0fb88d7dbe521d626fc2`，[干净目录复建与拒绝测试](../../.data/logs/compute/p14-clean.log)通过。[检查报告](../../delivery/calc-1.2.0/report.json)与[起步包](../../delivery/compute-starter-1.2.0.zip)仅本地可取。日期只覆盖显式 UTC 整日，接收与页面实测由各消费仓记录。

T002 工具增量。父会话按[工程优化要求](../../docs/authorization.md#engineering-feedback-20261215)增加[独立快速检查](../../scripts/verify.py)。本机 `all` 的 SDK、定义、行首、段落和计算五组均通过，核对两份 SDK 锁字节不变。结果保存在本仓 `.data/logs/feedback/all-5eoe29tx/results.jsonl`。本次不出包、不替代复建或联合验收。

2026-12-15，Windows amd64、Go 1.27.3、Python 3.11.9。按[工具说明](../../docs/compute.md)验证，SDK 来自 Host `tools/export_plugin_sdk.py --compute`，版本和摘要见[锁](../../compute.lock.json)。[向量](../../examples/calc/plugin_test.go)覆盖 Calc 0.1.0 的算术成功和失败分支。移植范围不含日期和单位换算。原检索 1.0.0 复建 SHA-256 仍为 `1606148a113933c3d3f675b8feee8b594586ade6033961944ddfafd60988c869`。

- [1.0.0](../../delivery/calc-1.0.0/aboard.examples.calc-1.0.0-windows-amd64.zip) SHA-256 `74d9bf123eee4e81620031d7c106ca26e2b93d95343962c25f8f964b7b587823`。[1.1.0](../../delivery/calc-1.1.0/aboard.examples.calc-1.1.0-windows-amd64.zip) 为同算法版本切换对照，SHA-256 `95c57a33718f5c18c8651f02c231ee68f6ef677814f5cc5e6d0b99a1eb6b8220`。另用 `new` 生成 `team.exact`，未改消费者代码或手工修补工程，首轮制包成功。它复用同一算法，未安排第二位作者独立验收。
- [起步工程](../../delivery/compute-starter-v0.2.0.zip) 两次生成一致，SHA-256 `4efb491ad3499288571775b035c78111f48053f2e2c2cdfdc24eba9bf5b21907`。[干净复建](../../.data/logs/compute/clean.log)和[解压试用](../../.data/logs/compute/author.log)均与原包一致。错误 SDK、替换、本机错误摘要、覆盖已有输出均被拒绝。监听时注入语法错误保留原候选，修正后生成新候选。核对命令日志无试算输入和摘要。
- [宿主实包](../../../aboard-host/.data/logs/p13/real.log)核对三份输入、两种入口、回退、在途撤权和卸载。[界面试算](../../../aboard-workbench/.data/logs/p13/warm131.log)用 1.0.0 验证。日志和构建产物仅本机留存，远端 CI、正式模型会话、用户签收与发行未执行。
