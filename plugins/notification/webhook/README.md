# 通用 JSON Webhook 通知渠道 (`aboard.notify.webhook`)

通过自定义 HTTP/HTTPS JSON Webhook 推送经 Host 脱敏的外发通知，支持自定义请求方法、自定义请求头、HMAC-SHA256 签名验证与 `Idempotency-Key` 幂等键，并严格遵循 C-07 `unknown` 语义边界。

## 能力声明与契约

| 属性 | 值 |
| --- | --- |
| 插件标识 | `aboard.notify.webhook` |
| 当前版本 | `1.0.0` |
| 包格式 | `aboard.plugin.v2` |
| 领域契约 | `aboard.notification-channel/1` |
| 支持作用域 | `both`（控制台与各工作区独立绑定） |
| 支持平台 | `windows-amd64`、`linux-amd64` |
| 开源许可 | `Apache-2.0` |

## 核心特性

- **可定制请求**：支持 `POST`（默认）、`PUT`、`PATCH` 与自定义请求头，自动拒绝 CRLF/控制字符注入及保留头覆盖。
- **签名与鉴权**：支持通过 Host 密钥传入 `signingSecret` 自动生成 `X-Aboard-Timestamp` 与 `X-Aboard-Signature-256: sha256=<hex(HMAC-SHA256(secret, timestamp + "." + rawBody))>`，并支持可选 `bearerToken`。
- **幂等与 C-07 语义**：随请求发送 `Idempotency-Key`、`X-Aboard-Operation-Id` 与 `X-Aboard-Notification-Id`；HTTP 2xx 返回 `delivered`，HTTP 4xx 返回 `rejected`（429 标为可重试限流），HTTP 5xx、超时或意外 EOF 均诚实返回 `unknown`（不盲目自动重试）。
- **默认安全防护**：默认强制 `https://`、禁止在 URL 中内嵌凭据、禁止自动重定向，并拦截环回/私网/链路本地 SSRF 地址（本地测试需显式启用 `allowPrivateNetwork` 与 `allowInsecureHttp`）。

## 安全与依赖边界

- **进程隔离**：纯进程外受控 Worker，仅通过标准输入/输出（`stdin` / `stdout`）按 `aboard.notification-channel/1` 契约帧通信，不接触宿主数据库或其他工作区数据。
- **零第三方依赖**：纯 Go 标准库实现（`CGO_ENABLED=0`），无任何外部或传染性开源依赖。

## 离线可复现构建与校验

```bash
python -B tools/plugin_ctl.py build --plugin notification/webhook --out .data/logs/build-notify-webhook
```
