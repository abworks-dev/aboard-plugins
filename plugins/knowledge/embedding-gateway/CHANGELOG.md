# Changelog

## [1.0.0] - 2026-12-25

- 首次发布独立模型驱动知识向量网关插件 `aboard.knowledge.embedding.gateway@1.0.0`（`plugins/knowledge/embedding-gateway`，许可证 `Apache-2.0`）。
- 实现 3 个严格类型化 stdio 帧操作（32 MiB 边界、零密钥、零直接网络）：`prepare-batches`、`pack-embeddings` 与 `score-query`，完整支持 Host 代理模型向量打包、L2 归一化校验、模型与维度漂移阻断以及授权来源过滤。
- 仅依赖 Go `1.27.2` 标准库与锁定 `pluginsdk/knowledge@v1.0.0`，提供 `windows-amd64` 与 `linux-amd64` 离线双缓存可复现构建。
