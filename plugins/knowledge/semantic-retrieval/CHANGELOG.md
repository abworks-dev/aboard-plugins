# Changelog

## [1.0.0] - 2026-12-25

- 首次发布纯 Go 标准库离线语义向量混合检索插件 `aboard.knowledge.retrieval.semantic@1.0.0`（`plugins/knowledge/semantic-retrieval`，许可证 `Apache-2.0`）。
- 支持 `semantic-vec-v1` 预计算 128 维 int8 量化向量解码与 `index-v1` 即时向量化，采用余弦相似度与词项混合排序（`0.65 * cosine + 0.35 * lexical`），并在零字面重合场景下定位精确可验证 UTF-8 引用字节区间。
- 严格强制外层平台 `frame.Generation` 与内层索引 UUID 解耦、内外包与配置摘要分离、规范产物 SHA-256 校验与 `allowed` 撤销集合隔离。
