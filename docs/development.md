# 插件开发与发布指南

## 目录与契约约定

1. **官方插件目录**：统一放置在 `plugins/<domain>/<slug>/`（当前包含 `agent`、`workflow`、`knowledge` 三大能力域共 10 个核心插件）。
2. **双清单分离**：
   - `manifest.json`：运行态协议声明（`aboard.plugin.v2`），声明 `id`、`version`、`publisher`、`source`、`license` 与 `domains`（四大标准契约：`aboard.workflow-runtime/1`、`aboard.workflow-studio/1`、`aboard.knowledge-runtime/1`、`aboard.agent-runtime/1`）。不手写空 `actions: []`，不硬编码 `platform`。
   - `plugin.meta.json`：市场展示与构建配置（`title`、`summary`、`category`、`tags`、`platforms`、`build`、`compatibility`）。
3. **市场目录零手写**：根目录 `market.json`（`version: 2`）完全由 `python -B tools/plugin_ctl.py sync-market` 自动汇聚生成。

## 快速验证

按影响面从快到全执行以下统一命令（诊断与临时产物统一输出到 `.data/logs/`）：

1. **静态合规与零漂移检查（秒级）**：
   ```bash
   python -B tools/plugin_ctl.py check --require-ledger
   python -B -m unittest tools/test_plugin_ctl.py -v
   ```
   一次性核验：无相邻仓引用或 `go.mod` `replace`、`sdk/sdk-locks.json` 全部 SDK 归档字节与 SHA-256 一致、插件 ID 与能力域合法、`Apache-2.0` `LICENSE`/`NOTICE` 完整、`market.json` 与源码零漂移、`release/plugins.json` 完整覆盖。

2. **单插件双缓存离线复建与真进程握手**：
   ```bash
   python -B tools/plugin_ctl.py build --plugin knowledge/source-pdf --out .data/logs/verify-pdf
   ```

3. **第三方起步模板脱离仓库自检**：
   ```bash
   python -B tools/plugin_ctl.py test-template
   ```

4. **全量双平台复建与 7 包知识矩阵联验**：
   ```bash
   python -B tools/plugin_ctl.py build --all --out .data/logs/verify-all
   ```

## SDK 升级与单插件独立发版

- **SDK 升级**：由 `aboard-host` 运行 `tools/export_plugin_sdk.py` 导出带版本的公开 SDK ZIP 与 SHA-256，拷入本仓 `sdk/` 并更新 `sdk/sdk-locks.json`，绝不直接引用 `../aboard-host`。
- **发版流程**：
  1. 递增变更插件的 `manifest.json` `version`，在对应 `CHANGELOG.md` 补充 `[<version>]` 条目。
  2. 运行 `python -B tools/plugin_ctl.py sync-market`。
  3. 运行 `python -B tools/plugin_ctl.py build --plugin <domain/slug> --out delivery/<tag> --record-release-tag <plugin-id>-v<version>`。
  4. 运行 `python -B tools/plugin_ctl.py check --require-ledger` 确认全部守卫通过后提交推送，并创建对应 GitHub Release 上传双平台 ZIP 与 `SHA256SUMS`。
