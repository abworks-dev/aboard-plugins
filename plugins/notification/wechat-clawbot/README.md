# 微信 ClawBot (iLink) 通知渠道 (`aboard.notify.wechat-clawbot`)

基于腾讯微信官方 **ClawBot iLink 协议**（默认端点 `https://ilinkai.weixin.qq.com`，支持自定义 `baseUrl` 用于代理或测试）的受控外发通知渠道插件。

## 能力声明与契约

| 属性 | 值 |
| --- | --- |
| 插件标识 | `aboard.notify.wechat-clawbot` |
| 当前版本 | `1.0.0` |
| 包格式 | `aboard.plugin.v2` |
| 领域契约 | `aboard.notification-channel/1` |
| 支持作用域 | `both`（控制台与各工作区独立绑定） |
| 支持平台 | `windows-amd64`、`linux-amd64` |
| 开源许可 | `Apache-2.0` |

## 核心特性

- **扫码绑定辅助**：支持 iLink 二维码登录绑定端点（`/ilink/bot/get_bot_qrcode?bot_type=3` 与 `/ilink/bot/get_qrcode_status?qrcode=...`），凭据仅由 Host 安全托管，不落入明文配置。
- **鉴权外发**：通过 Host 注入的 `botToken` 密钥与 `ilinkBotId`、`targetUserId` 经 `/ilink/bot/sendmessage` 发送通知消息。
- **UTF-8 安全 4000 字符分片/截断**：按 Unicode 码点安全切分（绝不破坏多字节中文字符），支持 `chunk`（带 `[i/N]` 编号有序分片，超出上限附带截断提示）与 `truncate`（单条安全截断并附明确提示）两种模式。
- **结构化错误与 C-07 语义**：精确识别会话失效（`ret=-14`）、鉴权失败、限流（HTTP 429）；5xx、超时、EOF 或多分片部分发送中断均返回 `unknown`。

## 安全与依赖边界

- **进程隔离**：纯进程外受控 Worker，仅处理本次授权脱敏通知输入，不持久化本地令牌或读写 Host 数据库。
- **零第三方依赖**：纯 Go 标准库实现（`CGO_ENABLED=0`），默认强制 HTTPS 与私网 SSRF 拦截。

## 离线可复现构建与校验

```bash
python -B tools/plugin_ctl.py build --plugin notification/wechat-clawbot --out .data/logs/build-notify-wechat-clawbot
```
