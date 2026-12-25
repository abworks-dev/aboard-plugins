# Changelog

## [1.0.0] - 2026-12-25

- 首发通用 JSON Webhook 通知渠道插件（`aboard.notify.webhook`），实现 `aboard.notification-channel/1` 契约并支持控制台与工作区双作用域独立绑定。
- 支持自定义 HTTP 方法与请求头、HMAC-SHA256 签名（`X-Aboard-Signature-256`）、`Idempotency-Key` 幂等头、SSRF 保护及 C-07 `unknown` 语义映射。
