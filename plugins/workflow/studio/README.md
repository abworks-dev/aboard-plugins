# Eino 工作流编排执行器 (`aboard.workflow.studio`)

为工作流画布与发布流程提供有界图编排、精确有理数条件判断、智能体节点挂起与人工复核恢复。

## 能力声明与契约

| 属性 | 值 |
| --- | --- |
| 插件标识 | `aboard.workflow.studio` |
| 当前版本 | `2.0.0` |
| 包格式 | `aboard.plugin.v2` |
| 能力域 ID | `workflow.studio` |
| 领域契约 | `aboard.workflow-studio/1` |
| 支持平台 | `windows-amd64`、`linux-amd64` |
| 开源许可 | `Apache-2.0` |

## 核心特性

- 支持 `flow/1` 画布节点（`search`、`calculate`、`condition`、`agent`、`review`）的可达子图编译与步进
- 内置 `math/big.Rat` 精确有理数与小数条件比较，消除 IEEE-754 浮点舍入误差
- 支持 `awaitingAgent` 与 `awaitingReview` 挂起态落盘及后续显式 `resume` / `accept` / `reject` 恢复

## 安全与配额边界

- **进程隔离**：插件仅作为受控子进程通过标准输入/输出（`stdin` / `stdout`）处理单次或托管契约帧，不直接读写 Host 数据库，也不决定自身准入或工作区权限。
- **限额约束**：条件表达式上限 4096 字节；单次调用仅执行当前可达片段并在挂起点干净退出进程。

## 离线可复现构建与校验

在仓库根目录执行统一构建工具，可在双隔离缓存且关闭公网代理（`GOPROXY=off`）下复建双平台安装包并执行进程握手校验：

```bash
python -B tools/plugin_ctl.py build --plugin workflow/studio --out .data/logs/build-workflow-studio
```
