# QQ 机器人开放平台通知渠道 (`aboard.notify.qqbot`)

基于腾讯官方 **QQ 机器人开放平台**（默认鉴权端点 `https://bots.qq.com`、API 端点 `https://api.sgroup.qq.com`，支持自定义 `authBaseUrl` / `apiBaseUrl` 切换沙箱或测试环境）的受控外发通知渠道插件。

## 能力声明与契约

| 属性 | 值 |
| --- | --- |
| 插件标识 | `aboard.notify.qqbot` |
| 当前版本 | `1.0.0` |
| 包格式 | `aboard.plugin.v2` |
| 领域契约 | `aboard.notification-channel/1` |
| 支持作用域 | `both`（控制台与各工作区独立绑定） |
| 支持平台 | `windows-amd64`、`linux-amd64` |
| 开源许可 | `Apache-2.0` |

## 核心特性

- **OAuth 凭证管理**：通过 `POST /app/getAppAccessToken` 使用 `appId` 与 Host 托管的 `clientSecret` 获取 `QQBot` 访问令牌，支持内存 TTL 复用与过期自动刷新。
- **三类发送目标全覆盖**：
  - QQ 群消息：`POST /v2/groups/{group_openid}/messages`（支持文本 `msg_type=0` / Markdown `msg_type=2` 及可选 `msg_id`/`event_id`）
  - QQ 单聊 C2C：`POST /v2/users/{openid}/messages`
  - QQ 频道子频道：`POST /channels/{channel_id}/messages`
- **精确配额与 C-07 语义**：区分主动消息配额耗尽（`quota_exceeded`，不重试）、频率限制（`rate_limited`，可重试）、预检鉴权故障（`failed`）与发送中 5xx/超时/EOF（`unknown`）。

## 安全与依赖边界

- **进程隔离**：纯进程外受控 Worker，严格校验路径标识防止路径穿越，默认拦截非 HTTPS 与私网 SSRF 目标。
- **零第三方依赖**：纯 Go 标准库实现（`CGO_ENABLED=0`）。

## 离线可复现构建与校验

```bash
python -B tools/plugin_ctl.py build --plugin notification/qqbot --out .data/logs/build-notify-qqbot
```
