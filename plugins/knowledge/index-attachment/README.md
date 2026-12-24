# 知识附件索引构建器 (`aboard.knowledge.index.attachment`)

为已有文本及 TXT、PDF、XLSX、SRT、VTT 解析单元构建可复现词项索引，完整保留原文档精确位置坐标。

## 能力声明与契约

| 属性 | 值 |
| --- | --- |
| 插件标识 | `aboard.knowledge.index.attachment` |
| 当前版本 | `1.0.0` |
| 包格式 | `aboard.plugin.v2` |
| 能力域 ID | `knowledge.index` |
| 领域契约 | `aboard.knowledge-runtime/1` |
| 支持平台 | `windows-amd64`、`linux-amd64` |
| 开源许可 | `Apache-2.0` |

## 核心特性

- 同时支持 `terms-v1` 与保留细粒度位置的 `index-v1` 两种确定性索引格式，输出稳定 `indexDigest`
- 解耦外层插件平台调用代次（`frame.Generation`）与内层知识索引快照代次（`generationId`）
- 保证投影为 `existing-text` 的文本摘要与保留原始坐标的 `terms-v1` 摘要严格一致

## 安全与配额边界

- **进程隔离**：插件仅作为受控子进程通过标准输入/输出（`stdin` / `stdout`）处理单次或托管契约帧，不直接读写 Host 数据库，也不决定自身准入或工作区权限。
- **限额约束**：无状态纯函数式进程构建：索引产物交由 Host 持久化，插件进程不落盘任何缓存或用户文本。

## 离线可复现构建与校验

在仓库根目录执行统一构建工具，可在双隔离缓存且关闭公网代理（`GOPROXY=off`）下复建双平台安装包并执行进程握手校验：

```bash
python -B tools/plugin_ctl.py build --plugin knowledge/index-attachment --out .data/logs/build-knowledge-index-attachment
```
