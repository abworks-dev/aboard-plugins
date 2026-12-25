# Changelog

## [1.0.0] - 2026-12-25

- 首发飞书 / Lark 通知渠道插件（`aboard.notify.feishu`），实现 `aboard.notification-channel/1` 契约并支持控制台与工作区双作用域独立绑定。
- 支持自定义群机器人 Webhook（含可选 HMAC-SHA256 签名）与开放平台应用消息（`tenant_access_token` + `im/v1/messages`）双模式，以及交互卡片与纯文本模板。
