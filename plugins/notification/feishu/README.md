# 飞书 / Lark 通知渠道 (`aboard.notify.feishu`)

同时支持 **飞书自定义群机器人 Webhook** 与 **飞书开放平台企业自建应用消息 API**（兼容飞书与 Lark 国际版 `apiBaseUrl` 配置）的受控外发通知渠道插件。

## 能力声明与契约

| 属性 | 值 |
| --- | --- |
| 插件标识 | `aboard.notify.feishu` |
| 当前版本 | `1.0.0` |
| 包格式 | `aboard.plugin.v2` |
| 领域契约 | `aboard.notification-channel/1` |
| 支持作用域 | `both`（控制台与各工作区独立绑定） |
| 支持平台 | `windows-amd64`、`linux-amd64` |
| 开源许可 | `Apache-2.0` |

## 核心特性

- **双接入模式**：
  - `webhook` 模式：向自定义群机器人地址发送通知，支持 Host 托管 `signingSecret` 的官方 HMAC-SHA256 `timestamp`/`sign` 签名校验。
  - `app` 模式：通过 `/open-apis/auth/v3/tenant_access_token/internal` 获取租户令牌，并经 `/open-apis/im/v1/messages` 向 `open_id`、`user_id`、`union_id`、`email` 或 `chat_id` 发送带 `uuid` 幂等键的消息。
- **富交互卡片与纯文本**：支持按严重级别自动着色的飞书交互卡片（`interactive`）与纯文本（`text`）两种格式，并对深链接进行安全协议过滤。
- **精确错误映射与 C-07 语义**：识别签名失败（`19021`）、频控限流（`11232` / `99991400` / HTTP 429），5xx/超时/EOF 严格返回 `unknown`。

## 安全与依赖边界

- **进程隔离**：纯进程外受控 Worker，不将应用密钥或签名密钥写入明文配置，默认强制 HTTPS 与私网 SSRF 保护。
- **零第三方依赖**：纯 Go 标准库实现（`CGO_ENABLED=0`）。

## 离线可复现构建与校验

```bash
python -B tools/plugin_ctl.py build --plugin notification/feishu --out .data/logs/build-notify-feishu
```
