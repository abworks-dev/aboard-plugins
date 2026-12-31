# Aboard 个人/团队自定义插件市场模板仓 (`aboard-plugin-market-template`)

本目录是 Aboard「插件工坊」云端构建工厂的权威个人/团队自定义市场模板仓，可直接单向镜像至 `abworks-dev/aboard-plugin-market-template`，并由 Aboard Host `POST /v1/workshop/github/bootstrap-market` 一键初始化为独立的 `third-party-verified` 自定义插件市场。

## 安全分层设计

本模板将 CI 权限严格拆分为两层，彻底杜绝外部 Issue/PR 提示词注入或未经审阅的代码触碰签名私钥：

1. **非受信构建与 PR 审阅区（零签名私钥、零 `pull_request_target`、零自动合并）**：
   - [workshop-build.yml](.github/workflows/workshop-build.yml)：接收 `workflow_dispatch`（传入 `specs/<id>.json`），校验 `PluginSpecIR/1`、执行五平台（`windows-amd64`、`linux-amd64`、`linux-arm64`、`darwin-arm64`、`darwin-amd64`）无 CGO 构建、运行单元测试与 `testkit`、执行许可证与漏洞扫描、生成权限与 Schema 差异报告，并**严格停留在发起 PR**，等待人类维护者审阅合并。
   - [pr-security-gate.yml](.github/workflows/pr-security-gate.yml)：对所有指向 `main` 的 `pull_request` 强制执行**受保护路径写锁**（禁止修改 `.github/workflows/**`、`tools/**`、`sdk/**`、`public-key.json`、`LICENSE`）、禁止冒充官方命名空间 `aboard.*`、验证五平台复建与权限差异报告。
2. **受保护签名发布区（独立 Environment + 合并后触发）**：
   - [release-custom-market.yml](.github/workflows/release-custom-market.yml)：仅绑定受保护环境 `custom-market-release`，仅在人类合并至 `main` 或维护者手动触发时运行；唯一有权读取 `secrets.ABOARD_CUSTOM_MARKET_SIGNING_KEY`，完成五平台双缓存复建、生成 `market.json`、通过 `tools/ledgersign -domain custom-market` 生成符合 Host `ABOARD-CUSTOM-MARKET/v1` 协议的 `market.json.sig`、立即擦除临时私钥文件、生成 SLSA Build Level 3 溯源证明并发布不可变 GitHub Release。

## 目录结构

- `.github/workflows/`：构建、PR 安全门禁与受保护签名发布工作流
- `plugins/example/hello-tool/`：洁净室 Apache-2.0 示例插件（非官方命名空间 `example.hello.tool`）
- `specs/`：`PluginSpecIR/1` 规格目录与参考样例 [example-spec.ir.json](specs/example-spec.ir.json)
- `sdk/sdk-locks.json`：与官方 `aboard-plugins` 同步的公开锁定 SDK 摘要清单
- `tools/`：自包含校验构建脚本 `custom_market_ctl.py`、离线权限检查器 `inspect_plugin_permissions.py`、纯标准库 Ed25519 签名器 `ledgersign/` 及零漂移同步清单 `sync-manifest.json`
- `market.json`、`public-key.json`：自定义市场目录与公钥登记占位文件（严禁向仓库提交任何私钥）

## 在 Aboard 中订阅本市场

1. 通过 Aboard「插件工坊 -> 双轨市场与环境 -> 一键初始化个人/团队市场仓」，或手动基于本模板创建 GitHub 仓库并在仓库设置中创建受保护环境 `custom-market-release`。
2. 使用 `tools/ledgersign keygen` 生成独立 Ed25519 密钥对：将私钥写入环境机密 `ABOARD_CUSTOM_MARKET_SIGNING_KEY`，将公钥登记到仓库根目录 `public-key.json`。
3. 在 Aboard 管理控制台「资源市场 -> 自定义市场源」中订阅：
   - 市场目录地址：`https://raw.githubusercontent.com/<owner>/<repo>/main/market.json`
   - 签名验签模式：`third-party-verified`（填入 `public-key.json` 中的 Base64 Ed25519 公钥）
