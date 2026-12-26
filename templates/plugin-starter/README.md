# Aboard `aboard.plugin.v2` 独立插件起步模板

本目录提供开发独立第三方 Aboard v2 插件的最小黄金模板，覆盖扁平与嵌套对象/数组/浮点数 Schema、可配置帧上限、以及宿主托管工作区 KV 存储示例。第三方插件建议维护在**作者自己的独立 Git 仓库**中，无需向 `aboard-plugins` 官方核心仓提交源码。

## 目录结构

- `manifest.json`：运行态契约清单（声明发布者命名空间、`id`、版本、SPDX 许可证、`maxFrameBytes`、`permissions.storage` 与嵌套闭合 Schema；`platform` 与 `workerSha256` 由打包器自动注入）。
- `plugin.meta.json`：市场目录展示元数据（标题、摘要、分类、标签与兼容 SDK 版本）。
- `main.go` / `main_test.go`：基于 `github.com/abworks-dev/aboard-host/pluginsdk/v2` 的受控标准输入/输出 Worker，包含 `metrics.count`、`metrics.analyze-batch`（嵌套对象/数组/浮点数）与 `metrics.memo-save`（宿主托管 KV `sdk.StorageFromContext(ctx).KVPutString`）及内存管道单元测试。
- `vectors.json`：供 `aboard-sdk test` 离线校验的合成输入输出向量。

## 快速构建与离线自检

1. 在 `aboard-plugins` 仓库根可直接运行模板端到端自检：

   ```bash
   python -B tools/plugin_ctl.py test-template
   ```

2. 拷贝本目录到独立仓库后，使用公开导出的 `pluginsdk-v2.5.0.zip` 构建 `aboard-sdk` 并打包：

   ```bash
   CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -buildvcs=false -ldflags="-s -w -buildid=" -o worker.exe .
   aboard-sdk pack -manifest manifest.json -worker worker.exe -platform windows-amd64 -out acme.text-metrics-1.0.0-windows-amd64.zip
   aboard-sdk validate -package acme.text-metrics-1.0.0-windows-amd64.zip -sha256 <输出的整包摘要>
   aboard-sdk test -package acme.text-metrics-1.0.0-windows-amd64.zip -sha256 <输出的整包摘要> -vectors vectors.json
   ```

3. 分发与安装：将生成的 `.zip` 与其 `SHA-256` 摘要发布到你的 GitHub Release，用户可在 Aboard 控制台「资源库 → 插件」上传本地包并核对摘要安装，或通过自定义 `market.json` 目录源浏览。

## 开源与商业许可自由度

- **协议完全自由**：第三方独立插件仅依赖按 **Apache-2.0** 提供的公共 `pluginsdk/v2` 并通过受控 `stdin` / `stdout` 进程边界与 Aboard Host 通信，**不受 `aboard-plugins`（Apache-2.0）或 `aboard-workbench`（AGPL-3.0）的许可传染限制**。你可以为自己的插件自由选择任意开源协议（如 `MIT`、`Apache-2.0`、`BSD-3-Clause`、`GPL` 等）或**闭源商业付费许可**。
- **命名空间规范**：请将 `manifest.json` 中的 `publisher` 与 `id` 前缀替换为你自己的组织或个人标识（例如 `acme.text-metrics`），不要使用官方保留的 `aboard.*` 命名空间；详见仓库根 [TRADEMARKS.md](../../TRADEMARKS.md)。
