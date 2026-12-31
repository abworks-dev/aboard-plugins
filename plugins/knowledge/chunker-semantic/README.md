# 语义与标题层级分块插件 (`aboard.knowledge.chunker.semantic`)

面向 `aboard.knowledge-runtime/1` 的纯离线 `knowledge.chunker` 原生知识槽插件（Apache-2.0 洁净室实现，仅依赖 Go 标准库与锁定 `pluginsdk/knowledge`）。

## 能力特性

- **零联网纯离线运行**：`permissions.network: false`，不发起任何网络请求，不持久化用户数据，不修改源文本。
- **三种确定性分块策略**（`policy.strategy`）：
  - `markdown-heading`（默认 / `heading-aware`）：解析 Markdown ATX 标题（自动忽略围栏代码块内的 `#` 注释），保留多级 `headingPath` 并按语义分隔符切分超长章节。
  - `sliding-window`（`recursive`）：按段落、换行、中英文句末标点与空白递归切分，并按 `overlapRunes` 保留上下文重叠。
  - `parent-child`：先构建大粒度父分块（`parent-1`、`parent-2`…），再在父边界内切分子分块并通过 `parentChunkId` 回指父分块。
- **严格 UTF-8 字节偏移不变量**：每个输出分块均保证 `0 <= startByte < endByte <= len(raw)`、起止均落在合法 UTF-8 码点边界且 `text == raw[startByte:endByte]`，确保宿主持有的 `host_verified` 精确回溯锚点不发生错位。

## 协议与构建

- 能力域：`knowledge.chunker`（契约 `aboard.knowledge-runtime/1`，操作 `operation: "chunk"`）。
- 构建要求：`CGO_ENABLED=0`、`GOPROXY=off`，仅使用 `sdk/sdk-locks.json` 锁定的 `knowledge` SDK。
