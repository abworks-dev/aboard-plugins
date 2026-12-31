# Changelog

## [1.0.0] - 2026-12-31

- 新增 `knowledge.chunker`（`aboard.knowledge-runtime/1`）纯离线语义与标题层级分块插件。
- 支持 `markdown-heading`、`sliding-window` 与 `parent-child` 三种确定性策略，返回精确 UTF-8 字节区间、`headingPath` 与 `parentChunkId`。
- 补充 CJK/Emoji 多字节边界、代码块防误判、帧往返与预算/参数防呆单测。
