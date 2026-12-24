# Changelog

## [1.0.0] - 2026-12-25

- 首次发布外部知识连接器与离线 DSL 转换参考插件 `aboard.knowledge.connector.external@1.0.0`（`plugins/knowledge/external-connector`，许可证 `Apache-2.0`）。
- 实现 3 个 `aboard.tool/2` 工作区动作：`external.knowledge.prepare-query`（外发最小查询与凭据/跨工作区阻断）、`external.knowledge.verify-result`（固定实例/资源/版本校验与 `verifiable_citation` / `unverified_clue` 分级）以及 `external.knowledge.convert-dsl`（Dify/RAGFlow 管道离线四分类差异转换与凭据剥离）。
- 仅依赖 Go `1.27.2` 标准库与锁定 `pluginsdk/v2@v2.4.0`（零第三方依赖、零直接网络），支持 `windows-amd64` 与 `linux-amd64` 离线可复现构建。
