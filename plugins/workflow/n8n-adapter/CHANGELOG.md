# Changelog

## [1.0.0] - 2026-12-25

- 首次发布 n8n 外部工作流适配器插件 `aboard.workflow.adapter.n8n@1.0.0`（`plugins/workflow/n8n-adapter`，许可证 `Apache-2.0`）。
- 实现 3 个 `aboard.tool/2` 工作区动作：`workflow.n8n.check-publication`（发布版本与节点校验）、`workflow.n8n.dispatch-order`（预核验受限订单派发）与 `workflow.n8n.lookup-order`（只读执行核查与精确金额校验）。
- 完整保留 URL/来源/字面回环/禁用重定向/API 与 Webhook 请求头隔离/有界严格 JSON 重复键阻断及 `OrderInput` 边界校验；仅依赖 Go `1.27.2` 标准库与锁定 `pluginsdk/v2@v2.4.0`（零第三方依赖），支持 `windows-amd64` 与 `linux-amd64` 离线可复现构建。
