# 声明式交付边界

## 独立模板

[FR-003](spec.md#templates-93) 按 [Host T027 的冻结输入](../../../aboard-host/specs/014-unified-workspace/tasks.md#templates-93)消费 abworks-dev/aboard-host 的 `contracts/openapi.json` 中的 PortableFlow、PortableRole 与 TemplateCapability。交付依据为 dev.97 的 SHA-256 `845babb544ee0929c2f50d21bedad903a8ba33b6f10043d07cd1f9cdfc3c2f3f`。后续作者工具与受测版本的[字段对照](../../../aboard-host/.data/logs/templates93/author-check.log)只覆盖模板相关类型。交付目录 2.0.0 分别包含 [流程](../../definitions/2.0.0/order.flow.json)、[角色](../../definitions/2.0.0/support.role.json) 与 [原摘要](../../definitions/2.0.0/SHA256SUMS)。两份数据各有自己的模板标识和正整数版本，可分别发送。清单用于核对交付字节，不能证明来源可信。验收样例核对节点和需求，通用解析由消费方按生成协议执行。原指令和研读定义仍是各自的专用入口。

## 智能体适配

[FR-002](spec.md#agent-bundle) 使用 Host 导出的 `github.com/abworks-dev/aboard-host/pluginsdk` v0.10.0，SHA-256 `d3d95ca0bc72a4f11800cbaefa161c102408e695c73fd32be136d16106a60093`，见[锁](../../agent.lock.json)。仅用锁定 ZIP 和标准库。按包版本固定 Pi 对话或 Eino 核对布局，无工具、读资料、核算与追问使用不同策略。进程只接收引擎、允许列表和追问标记，不支持传入脚本、正文或地址，异常直接停止。独立备忘仅本人使用。

## 原声明交付

源自 abworks-dev/aboard-host 的 `contracts/openapi.json`，本批 SHA-256 `08312b6bcb15e7ab67b6c2dc5d88226c19c4462cf693075ac3fef0dc643070a0`。使用其 CompositionEntry 和 AgentDefinition 的受限子集。离线样例由本仓单写，使用本仓版本目录和 SHA-256 交付，不从相邻项目加载模块。无动态代码，工作区内模型及工具仍须单独绑定。

使用者在工作流或新建智能体页面选择一份文件。实际工作区重新核定目录、方法和包，工作流保留本区名称和已选资料范围。条件、步骤、摘录数量和输出规则在应用前可查看。智能体只写入空白指令草稿。临时失败、失权、标签离开或输入变化均不发送。卸载或切换检索包后复用仍须重新核对。
