# Eino 工作流引擎 (`aboard.engine.eino`)

编译并调度受控工作流控制图，处理条件分支、节点数据绑定、取消与人工等待。

## 能力声明与契约

| 属性 | 值 |
| --- | --- |
| 插件标识 | `aboard.engine.eino` |
| 当前版本 | `2.1.0` |
| 包格式 | `aboard.plugin.v2` |
| 能力域 ID | `workflow.engine` |
| 领域契约 | `aboard.workflow-runtime/1` |
| 支持平台 | `windows-amd64`、`linux-amd64` |
| 开源许可 | `Apache-2.0` |

## 核心特性

- 基于 `cloudwego/eino/compose` 编译并验证有界有向工作流图（DAG）与祖先字段绑定
- 通过 `WorkflowRuntimeFrame` 与 Host 交互节点调用、路由确认、取消中断与过期回复拒绝
- 零数据库直连、零宿主席位越权：所有物料读取、外部副作用与确认门均留存于 Host

## 安全与配额边界

- **进程隔离**：插件仅作为受控子进程通过标准输入/输出（`stdin` / `stdout`）处理单次或托管契约帧，不直接读写 Host 数据库，也不决定自身准入或工作区权限。
- **限额约束**：工作流定义上限 128 KiB，单通信帧上限 1 MiB；收到取消或失序回复时立即失败闭合退出。

## 离线可复现构建与校验

在仓库根目录执行统一构建工具，可在双隔离缓存且关闭公网代理（`GOPROXY=off`）下复建双平台安装包并执行进程握手校验：

```bash
python -B tools/plugin_ctl.py build --plugin workflow/eino-engine --out .data/logs/build-workflow-eino-engine
```
