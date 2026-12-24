# AG-009 售后起草与只读复核样例

[起草定义](draft.agent.json)与[复核定义](review.agent.json)都是现行 `agent-definition-v1` 的最小原生定义。两份定义的工具列表为空，角色只能处理 Host 已交给回合的合成文本。起草只形成待审候选。复核只报告是否有资料支持及修改意见，不能修改草稿。正式发送和其他有副作用的业务操作继续由原业务审批链管理。

[向量](cases.json)在定义之外记录预期运行时，起草用 `pi@1.5.0`，复核用 `eino-adk@1.0.0`。Host 分配并核对正式实例、工作区、主体、资料版本、预算、原任务、派发与 Run 编号。样例包内没有 Agent 实例、授权、审批、正式资源或执行状态。向量中的 `fixture-case` 和 `fixture-policy` 仅是合成文本标签。探针在本地进程通道使用临时合成 UUID，并从输入字节推导摘要。

当前 Windows Host 的 `agent.role.plan` 动作只接受 `pi` 与旧 `eino`，因此本次采用无 `adapter` 的原生定义。角色本身没有运行时身份字段。Host 在相应工作区的实际用途绑定中选择并核对运行时。现行角色包与 v2 插件锁保留原样。正式任务仍沿 [020 AG-009](../../../../aboard-host/specs/020-agent-capability-plugin/tasks.md) 与 018 的发布动作接入。

## 作者侧结果向量

- 起草要求严格 JSON 对象 `{"draft":"…"}`，`draft` 为 1 至 1,000 字符的单行纯文本。
- 复核要求严格 JSON 对象 `{"verdict":"supported","findings":[]}` 或 `{"verdict":"needs_revision","findings":["…"]}`。每条意见为 1 至 300 字符的单行纯文本，上限四条。
- 作者验证拒绝多余字段、重复键、空白或超长文本、意见与结论不一致。模型回答中不接收来源编号、批准、发送、写入或原输入引用。测试中由本地 Host 替身绑定原输入文本版本与摘要。正式输出结构与持久化关联由 Host 确认。

## 离线复建

在本目录运行 Python 3.11 或更高版本。构建器将两份原生定义和合成向量置于一个排序固定的 ZIP，附逐文件 `SHA256SUMS`。包为作者样例工件，Host 安装目录只应接收自己正式批准的制品。需要两个新输出路径。

```text
python -B -X utf8 deliver.py --out OUTPUT_FIRST
python -B -X utf8 deliver.py --out OUTPUT_SECOND
python -B -X utf8 deliver.py --verify OUTPUT_FIRST/support-delegated-review-author.zip
```

## 双运行时进程探针

使用 AG-001 已核验的 Pi 物化文件目录及 AG-006 同平台的 Eino ADK ZIP。探针重新核对 Pi 完整文件树和 Eino ZIP/worker 摘要，启动两个本机进程。只通过 Agent `/1` 帧模拟授权模型端口，返回固定合成应答，不连接模型服务、不加载凭据。回复通过真进程往返后，作者替身验证候选形状。

```text
python -B -X utf8 probe.py --fixture SUPPORT_AUTHOR_ZIP --pi-product VERIFIED_PI_PRODUCT --eino-package VERIFIED_EINO_ZIP --work PRIVATE_WORK
```

覆盖两份定义、两种复核结论、缺依据的草稿、越权字段、伪造引用、重复字段、复核结论和意见不一致、模型拒绝、两端拒绝合成写入工具调用、原控制帧回执与进程退出。探针只打印测试状态、测试标签、资料版本和摘要。正式授权、预算、审批、冷读和工作流父子原号仍由 Host 联验。

2026-12-23 的作者记录显示 Windows 与 WSL Ubuntu 都通过上述运行。冻结 Pi 保留已发布原句柄供调查，所以 cutoff 后再 discard 被拒绝；只丢弃未发布的暂存句柄。Eino ADK 候选丢弃已截止的句柄。作者探针分别核对两种回执，不把控制应答当成进程收尾。
