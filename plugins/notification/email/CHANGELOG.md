# Changelog

## [1.0.0] - 2026-12-25

- 首发纯 Go 标准库 SMTP 邮件通知渠道插件（`aboard.notify.email`），实现 `aboard.notification-channel/1` 契约并支持控制台与工作区双作用域独立绑定。
- 支持 STARTTLS 与隐式 TLS (SMTPS)、PLAIN/LOGIN 认证、MIME UTF-8 `text/plain` + `text/html` 多部分模板、严格 CRLF 头注入防护及 C-07 `unknown` 语义映射。
