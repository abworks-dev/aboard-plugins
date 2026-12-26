# 插件开发与发布指南

## 目录与契约约定

1. **官方插件目录**：统一放置在 `plugins/<domain>/<slug>/`（包含 `agent`、`workflow`、`knowledge` 与 `notification` 四大能力域）。
2. **双清单分离**：
   - `manifest.json`：运行态协议声明（`aboard.plugin.v2`），声明 `id`、`version`、`publisher`、`source`、`license` 以及 `domains`（标准领域契约：`aboard.knowledge-runtime/1`、`aboard.agent-runtime/1`、`aboard.notification-channel/1`，其中通知渠道契约必须声明 `scope: "console" | "workspace" | "both"`）或通用动作 `actions`（`aboard.tool/2`，用于工作流连接与迁移、业务扩展等工具插件）。不手写空 `actions: []`，不硬编码 `platform`。
   - `plugin.meta.json`：市场展示与构建配置（`title`、`summary`、`category`、`tags`、`platforms`、`build`、`compatibility`）。
3. **市场目录零手写**：根目录 `market.json`（`version: 2`）完全由 `python -B tools/plugin_ctl.py sync-market` 自动汇聚生成。

## 快速验证

按影响面从快到全执行以下统一命令（诊断与临时产物统一输出到 `.data/logs/`）：

1. **静态合规、README 卫生、Ed25519 签名与零漂移检查（秒级）**：
   ```bash
   python -B tools/plugin_ctl.py check --require-ledger
   python -B tools/plugin_ctl.py verify-ledger
   python -B -m unittest tools/test_plugin_ctl.py -v
   ```
   一次性核验：无相邻仓引用或 `go.mod` `replace`、`sdk/sdk-locks.json` 全部 SDK 归档字节与 SHA-256 一致、插件 ID 与能力域合法、`Apache-2.0` `LICENSE`/`NOTICE`/`THIRD_PARTY_NOTICES.txt`/`TRADEMARKS.md` 完整、README/CHANGELOG 无危险 HTML/追踪像素/失效链接、`market.json` 与源码零漂移、`release/plugins.json` 完整覆盖且 Ed25519 分离签名验签通过。

2. **供应链依赖许可与漏洞审计**：
   ```bash
   python -B tools/plugin_ctl.py audit-licenses --sbom-out .data/logs/sbom.spdx.json
   python -B tools/plugin_ctl.py audit-vuln --all
   ```
   扫描每个插件实际编译与 `go.mod` 引入的全部第三方模块，阻断 GPL/AGPL/LGPL/SSPL/BSL 等限制性许可传染，核对 `THIRD_PARTY_NOTICES.txt` 与上游 Apache-2.0 `NOTICE` 完整归属，并运行 `govulncheck` 阻断可达漏洞。

3. **PR 增量构建范围检测**：
   ```bash
   python -B tools/plugin_ctl.py changed-plugins --base origin/main --head HEAD
   ```
   仅改单个 Eino 插件时只构建该插件；仅改任一 Knowledge 插件时自动扩展至 7 包知识矩阵以保证跨插件联验；改动 `sdk/`、`tools/`、`.github/workflows/` 或许可声明时自动触发全量构建；纯文档改动跳过二进制重编。

4. **单插件双缓存离线复建与真进程握手**：
   ```bash
   python -B tools/plugin_ctl.py build --plugin knowledge/source-pdf --out .data/logs/verify-pdf
   ```

5. **第三方起步模板脱离仓库自检**：
   ```bash
   python -B tools/plugin_ctl.py test-template
   ```

6. **全量双平台复建与 7 包知识矩阵联验**：
   ```bash
   python -B tools/plugin_ctl.py build --all --out .data/logs/verify-all
   ```

## SDK 升级与单插件独立发版

- **SDK 升级**：由 `aboard-host` 运行 `tools/release/export_plugin_sdk.py`（或根目录 `python -B tools/sync-sdk.py --sdk <key>`）导出带版本的公开 SDK ZIP 与 SHA-256，拷入本仓 `sdk/` 并更新 `sdk/sdk-locks.json`，绝不直接引用 `../aboard-host`。
- **发版流程（Tag 驱动 + Ed25519 签名 + SLSA Build Level 3）**：
  1. 递增变更插件的 `manifest.json` `version`，在对应 `CHANGELOG.md` 补充 `[<version>]` 条目。
  2. 运行 `python -B tools/plugin_ctl.py sync-market`。
  3. 运行 `python -B tools/plugin_ctl.py build --plugin <domain/slug> --out delivery/<tag> --record-release-tag <plugin-id>-v<version>`。
  4. 使用仓库外根私钥或 CI Secret 递增 `sequence` 签名账本：`python -B tools/plugin_ctl.py sign-ledger --key-file <outside-repo.ed25519.key>`。
  5. 运行 `python -B tools/plugin_ctl.py check --require-ledger` 与 `audit-licenses` 确认全部守卫通过后提交推送并打 Tag `<plugin-id>-v<version>`；GitHub Actions [`release-plugins`](../.github/workflows/release.yml) 将自动复建核对签名账本、执行 `govulncheck`、签发 **SLSA Build Level 3** 溯源证明并发布 GitHub Release（附带 `*.zip`、`SHA256SUMS`、`sbom.spdx.json`、`plugins.json`、`plugins.json.sig`、`root-keys.json` 及完整许可声明）。
