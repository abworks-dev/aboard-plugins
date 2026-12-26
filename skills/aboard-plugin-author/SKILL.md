---
name: aboard-plugin-author
description: Author, package, and verify standalone Aboard v2 plugins (aboard.plugin.v2) using the locked public pluginsdk/v2 without touching private Host or Workbench internals.
---

# Aboard v2 插件作者指南 (`aboard.plugin.v2`)

在开发或重构任何 Aboard 插件时遵循以下工程规范：

## 1. 架构与安全铁律

1. **只依赖公开锁定 SDK**：严禁引用 `aboard-host` 或 `aboard-workbench` 的内部包（`internal/...`）、本地路径 `replace` 或符号链接。所有协议与打包工具均来自 `sdk/sdk-locks.json` 中按 SHA-256 锁定的公开导出归档（现行平台 SDK 为 `github.com/abworks-dev/aboard-host/pluginsdk/v2@v2.4.0`）。
2. **受控进程边界**：插件编译为静态无 CGO 原生可执行文件（Windows 为 `worker.exe`，Linux 为 `worker`），仅通过 `stdin` / `stdout` 与 Host 交换有界协议帧。严禁往 `stdout` 打印调试日志，严禁直连宿主 SQLite 数据库或自行决定工作区授权。
3. **双文件职责分离**：
   - `manifest.json`：仅声明运行态身份（`format: "aboard.plugin.v2"`、`id`、`publisher`、`version`、`source`、SPDX `license`、`actions` 或 `domains`）。省略空 `actions` 与目标 `platform`，交由 `aboard-sdk pack -platform <target>` 注入。
   - `plugin.meta.json`：声明市场展示信息（`title`、`summary`、`category`、`tags`、`platforms`、`compatibility`）。

## 2. 标准能力域契约

| 能力域 (`domains[].id`) | 契约 (`domains[].contract`) | 对应公开 SDK |
| --- | --- | --- |
| `knowledge.{source,index,retrieval,embedding}` | `aboard.knowledge-runtime/1` | `pluginsdk/knowledge@v1.0.0` |
| `agent.runtime` | `aboard.agent-runtime/1` | `pluginsdk/agent@v1.0.0` |
| `notification.channel`（须声明 `scope`：`console` / `workspace` / `both`） | `aboard.notification-channel/1` | `pluginsdk/notification@v1.0.0` |
| 自定义动作 (`actions[]`) | `aboard.tool/2` | `pluginsdk/v2@v2.4.0` |

> 注：旧 `workflow.engine`（`pluginsdk/workflow`）与 `workflow.studio`（`pluginsdk/studio`）插件域已退役，工作流编排与执行内核现已内置于 Host `workflow/2`；工作流外部适配与迁移类插件请使用 `aboard.tool/2`（`pluginsdk/v2@v2.4.0`）。

## 3. 标准开发与验证命令

- 起步新插件：复制 `templates/plugin-starter/` 到独立目录，修改 `publisher`、`id`（须以 `<publisher>.` 为前缀）与闭合输入输出 Schema。
- 静态合规与零漂移守卫：`python -B tools/plugin_ctl.py check`
- 双缓存离线可复现构建与进程探针：`python -B tools/plugin_ctl.py build --plugin <domain/slug> --out .data/logs/build-check`
- 自动汇聚更新 `market.json`：`python -B tools/plugin_ctl.py sync-market`
