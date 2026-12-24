# Eino ADK Agent 作者候选

`aboard.agent.runtime.eino-adk@1.0.0` 声明 `agent.runtime`，使用 `aboard-agent-runtime/1`。运行时选择为 `eino-adk@1.0.0`。Worker 使用 Eino v0.9.22 的 `ChatModelAgent` 与 `Runner` 完成文本回合，通过公开 Agent SDK 的生成 Go 类型和严格校验读取及写入 Host 帧。模型入口只接收原 Host 受控回执。运行时无凭据、远程端点、模型网络客户端、资料读取或执行端口。

每个进程为一个工作区绑定服务。使用绝对 worker 路径启动，无命令行参数，工作目录取 Host 控制的私有目录，无额外运行资产。通过 stdin/stdout 交换四字节大端长度和 UTF-8 JSON，stderr 用于诊断。先按 `AgentRuntimeControlFrame` 执行 `hostStage`、`hostPublish` 和 `hostCheck`，以原 scope、generation 与 handle 核对启动，再用 `AgentRuntimeFrame` 交换各 Run 的序号和回执。`hostCutoff` 停止派发并取消活跃回合，`hostDiscard` 清除已经停止的绑定。Host 关闭输入并独立观察该进程的 EOF 和退出。

支持每次一个在途 Run、同 Session 的文本多轮、Host 确认历史回放、通过 Host 模型网关完成一次模型请求、取消和截止时间。`runtimeEnd` 报告 ADK 实际结算后的逻辑状态和游标，等待与原 End 匹配的 `hostAck` 后，`runtimeQuiesced` 透传该 HostAck 的原帧 ID 和结果。正式会话、授权、用量、历史及物理进程状态仍归 Host。可选能力中只验证了从 Host 历史回放开启下一轮。本候选不登记业务工具、流式输出、运行中消息注入、私有检查点、异构续接、原生审批或专用界面。

## 离线复建和验证

准备 Go 1.27.2、Python 3.11 或以上以及含锁定模块的本地 Go 文件代理。使用两个单独的公开导出物。

- Agent SDK v1.0.0，ZIP SHA-256 `e081b6eb4b483f166eb6912b2152ef082bc4d654ce0340bb421e83916aac65f9`，生成协议 OpenAPI SHA-256 `fdf74eae2f10f803da65e73ede4c085406e40ba2e7a6dfcf4ee4b1721d8db356`。
- Plugin Platform SDK v2.3.0，ZIP SHA-256 `ca8bfcf1e35fcf83fe8c90bcb69c6e4a787ec53fc809cfefd83cd4e5692b84d9`。

```text
python -B build.py --go PATH_TO_GO --agent-sdk pluginsdk-agent-v1.0.0.zip --platform-sdk pluginsdk-v2.3.0.zip --module-proxy PATH_TO_FILE_PROXY --platform windows-amd64 --out WINDOWS_OUTPUT
python -B build.py --go PATH_TO_GO --agent-sdk pluginsdk-agent-v1.0.0.zip --platform-sdk pluginsdk-v2.3.0.zip --module-proxy PATH_TO_FILE_PROXY --platform linux-amd64 --out LINUX_OUTPUT
```

构建器在两个独立目录使用各自的模块缓存和编译缓存，先校验两个 SDK ZIP 及 [Go 模块锁](go.sum)，再关闭代理编译。公开 Platform SDK `pack` 与 `validate` 校验并固定包布局和 worker 字节，并以错误外部摘要复核拒绝分支。两轮结果一致才交付候选。输出包含 v2 ZIP、从 ZIP 提取的 worker、独立 Go 进程探针、`build.json` 和已链接模块的许可文件及摘要。ZIP 中仅有 `manifest.json` 与 `worker.exe` 或 `worker`。Sonic v1.15.0 在 Go 1.27.2 输出一行诊断，按原模块行为退回标准 JSON。

Windows 使用 PowerShell 在候选目录执行 `$env:ABOARD_EINO_WORKER = (Resolve-Path ./worker.exe).Path`，然后执行 `./probe.test.exe -test.v -test.count=1`。Linux 在候选目录执行 `ABOARD_EINO_WORKER="$PWD/worker" ./probe.test -test.v -test.count=1`。测试进程用冻结 SDK 校验双向帧，以合成数据执行原生 worker，模拟发布、两轮历史、模型拒绝与未知结果、取消、迟到回复、错运行时、错代次、重放、长度上限和最终退出。

输出中的 `third-party-licenses.json` 逐项记录实际链接模块、Go 模块校验和及文件摘要。两份平台报告一致：25 个模块条目中，24 个有随模块提供的独立许可或 NOTICE 文件（共 28 份）；冻结 Agent SDK 导出本身未附独立许可文件，不代写也不推定其授权。Aboard 源码沿用 `LicenseRef-Aboard-Internal`，公开发行由对应渠道另审。

## Host 接收状态

现有 Host v1 Agent 部署接受锁定 Node/JS 资产闭包。这个候选的 worker 直接运行线协议，因此不能当作旧 `pin.json` 描述器或 JS 资产启动。候选 ZIP 通过的是作者侧 v2 布局、精确字节和原生合成复核。Host 还需要显式授权并接入该二进制的受控启动与退出监督，完成同区并存和现场历史验收。
