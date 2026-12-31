# 更新日志

## [1.0.0] - 2026-12-31

- 首发 Apache-2.0 Clean-Room MaxKB 知识库提供方插件（`aboard.knowledge-provider/1`）。
- 完整支持 `describe`、`validate_connection`、`test_connection`、`list_datasets`、`get_dataset`、`list_documents`、`get_document`、`list_chunks`、`retrieve` 及隔离视图 `ui/index.html`。
- 集成 `pluginsdk/knowledgeprovider/egress` SSRF/回环守卫、Route-A 凭据零回显脱敏与离线 `testkit` 合规套件验证。
