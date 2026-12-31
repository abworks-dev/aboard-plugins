# Changelog

## [1.0.0] - 2026-12-31

- 新增 `knowledge.rerank`（`aboard.knowledge-runtime/1`）重排插件。
- 实现零联网确定性 BM25 + 精确短语 + 标题路径混合重排，以及经 `egress` SSRF/DNS 重绑定守卫与 Route-A 密钥脱敏保护的外部 Rerank API 网关模式。
- 补充离线确定性、401 密钥零回显、SSRF/DNS 重绑定阻断及越界/重复索引防呆单测。
