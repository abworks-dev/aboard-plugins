# Wiki / 大纲树派生索引与离线阅读插件 (`aboard.knowledge.index.wiki-tree`)

面向 `aboard.knowledge-runtime/1` 的非分块派生索引与检索双域插件（Apache-2.0 洁净室实现，仅依赖 Go 标准库与锁定 `pluginsdk/knowledge`），同时内置纯离线 CSP 合规 `uiApp` 阅读视图。

## 能力特性

- **双域覆盖（`knowledge.index` + `knowledge.retrieval`）**：
  - `operation: "index"`：支持 `wiki-v1`、`tree-v1` 与 `graph-v1` 非分块派生索引格式，自动解析 Markdown 多级标题树（忽略围栏代码块内的 `#` 注释）、提取 `[[Wiki 链接]]` 与 `[锚点](#heading)` 交叉引用，并在 `PluginIndexArtifact.derivedProjection` 与 `PluginIndexBuildResult.derivedProjection` 中输出节点、边、大纲及精确 UTF-8 字节锚点。
  - `operation: "retrieval"`：校验涵盖 `derivedProjection` 在内的规范 `indexDigest` 后，结合大纲标题与交叉引用入度评分，严格返回与原文 `entry.Text[start:end]` 完全一致的 `host_verified` 可回溯候选区间。
- **纯离线交互大纲阅读器（`ui/index.html`）**：支持大纲过滤、节点详情查看、交叉引用跳转与精确原始字节锚点展示；零外部 CDN、零表单、零禁用标签，遵循 `aboard.plugin.v2` 离线安全边界。

## 协议与构建

- 能力域：`knowledge.index`、`knowledge.retrieval`（契约 `aboard.knowledge-runtime/1`）。
- 权限：`permissions.network: false`（纯离线）。
- 构建要求：`CGO_ENABLED=0`、`GOPROXY=off`，仅使用 `sdk/sdk-locks.json` 锁定的 `knowledge` SDK。
