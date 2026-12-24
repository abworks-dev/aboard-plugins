# Changelog

## [1.0.0] - 2026-12-25

- 首次发布纯 Go 标准库离线语义向量索引插件 `aboard.knowledge.index.semantic@1.0.0`（`plugins/knowledge/semantic-index`，许可证 `Apache-2.0`）。
- 支持 `semantic-vec-v1`（每单元独立 128 维 L2 归一化 int8 量化向量 `vec1:<base64>`，零跨源 IDF 泄漏）与 `index-v1`（严格逐字子串，兼容 Host 局部视图校验），覆盖 `existing`、`srt`、`vtt`、`txt`、`xlsx` 与 `pdf-text` 全源类型。
- 基于 `pluginsdk v2.4.0` 与 `pluginsdk/knowledge v1.0.0`（契约 `aboard.knowledge-runtime/1`），提供 `windows-amd64` 与 `linux-amd64` 双平台离线可复现安装包。
