# SMTP 邮件通知渠道 (`aboard.notify.email`)

基于纯 Go 标准库 `net/smtp` 与 `crypto/tls` 构建的零 CGO、零外部依赖外发邮件通知渠道插件，支持 STARTTLS、隐式 TLS (SMTPS)、PLAIN/LOGIN 认证与 UTF-8 多部分邮件模板。

## 能力声明与契约

| 属性 | 值 |
| --- | --- |
| 插件标识 | `aboard.notify.email` |
| 当前版本 | `1.0.0` |
| 包格式 | `aboard.plugin.v2` |
| 领域契约 | `aboard.notification-channel/1` |
| 支持作用域 | `both`（控制台与各工作区独立绑定） |
| 支持平台 | `windows-amd64`、`linux-amd64` |
| 开源许可 | `Apache-2.0` |

## 核心特性

- **安全传输与认证**：支持 `starttls`（默认，常用于 587 端口）、`implicit`（SMTPS，常用于 465 端口），以及 `plain`、`login`、`none` 三种认证模式（默认禁止明文无加密发送）。
- **MIME UTF-8 富文本模板**：自动对主题与发件人显示名进行 RFC 2047 UTF-8 编码，生成 `multipart/alternative`（`text/plain` + HTML 转义保护的 `text/html`）通知邮件，支持 `to` 与 `cc` 列表。
- **严格防头注入**：在 `validate_config` 与构建 MIME 阶段双重拦截 `\r`、`\n`、`\x00` 与非规范地址格式，杜绝邮件头注入与收件人走私。
- **C-07 语义保真**：发送前认证/收件人 5xx 拒收返回 `rejected`，建连/4xx 瞬态返回可重试 `failed`，`DATA` 正文写入后发生超时或连接中断则返回 `unknown`。

## 安全与依赖边界

- **进程隔离**：纯进程外受控 Worker，密码仅通过 Host 密钥通道注入，不写入明文配置或日志。
- **零第三方依赖**：纯 Go 标准库实现（`CGO_ENABLED=0`），彻底杜绝外部或传染性开源依赖。

## 离线可复现构建与校验

```bash
python -B tools/plugin_ctl.py build --plugin notification/email --out .data/logs/build-notify-email
```
