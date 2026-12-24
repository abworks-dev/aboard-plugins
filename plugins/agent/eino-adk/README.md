# Eino ADK 智能体运行时 (`aboard.agent.runtime.eino-adk`)

提供基于 Eino ADK 的多轮会话、Host 模型网关调用、受控取消与工作区业务工具编排运行时。

## 能力声明与契约

| 属性 | 值 |
| --- | --- |
| 插件标识 | `aboard.agent.runtime.eino-adk` |
| 当前版本 | `1.1.0` |
| 包格式 | `aboard.plugin.v2` |
| 能力域 ID | `agent.runtime` |
| 领域契约 | `aboard.agent-runtime/1` |
| 支持平台 | `windows-amd64`、`linux-amd64` |
| 开源许可 | `Apache-2.0` |

## 核心特性

- 支持多轮上下文会话（Multi-Turn）与 Host 历史恢复（HostHistoryRecovery）
- 仅通过 Host 模型网关发起推理，插件进程自身不持有 API Key 或发起外部网络连接
- 支持工作区受控业务工具调用（WorkspaceBusinessTools）与请求级取消传播（ControlledCancellation）

## 安全与配额边界

- **进程隔离**：插件仅作为受控子进程通过标准输入/输出（`stdin` / `stdout`）处理单次或托管契约帧，不直接读写 Host 数据库，也不决定自身准入或工作区权限。
- **限额约束**：单帧通信严格受 `aboard-agent-runtime/1` 4 MiB 运行帧上限约束；工具调用与写入提案全部由 Host 二次鉴权。

## 离线可复现构建与校验

在仓库根目录执行统一构建工具，可在双隔离缓存且关闭公网代理（`GOPROXY=off`）下复建双平台安装包并执行进程握手校验：

```bash
python -B tools/plugin_ctl.py build --plugin agent/eino-adk --out .data/logs/build-agent-eino-adk
```
