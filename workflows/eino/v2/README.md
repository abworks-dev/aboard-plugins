# Eino 工作流域插件

`aboard.engine.eino@2.1.0` 使用 `aboard-workflow-runtime/1`，在 v2 清单中声明 `workflow.engine` 域。Host 通过确认后的节点调用和路由确认提供数据与效果。Eino v0.9.22 编译并调度图，按控制边选择分支，按已验证的数据绑定传递确认值。条件只转发 Host 确认的决定，确认失败、取消或协议失配时终止当前运行。

[作者源码](source/)通过 Workflow SDK 的 `worker.Serve` 使用一次性 stdin/stdout 连接。SDK 负责帧处理、取消和调用关联，并以 Host 生成的结构校验定义和值。包由公开插件 SDK 的 CLI 打包和检查。[域清单](source-manifest.json)

## 从源码离线复建

默认在 Windows amd64 构建 Windows 制品。使用 Go `1.27.2` 和 Python `3.11` 或以上。准备两个公开 SDK 归档，以及包含 [作者模块锁](source/go.sum)所列 Eino 依赖的本地文件代理。已有的 Go 下载缓存 `cache/download` 可作为文件代理。

- Workflow SDK `github.com/abworks-dev/aboard-host/pluginsdk/workflow@v1.0.0` 的 ZIP SHA-256 为 `fe2a67d189e73324c0007df0e1724a5216768cb73fde5326a07e9ded2cccfd27`。
- 插件平台 SDK `github.com/abworks-dev/aboard-host/pluginsdk/v2@v2.1.0` 的 ZIP SHA-256 为 `ef294175c379a2f82c71caedd518f3f40d96d1400533581482094462b9627e14`。[Windows CLI 依赖锁](go.sum)

从此目录运行以下命令。将路径替换为已核验的归档、Go 可执行文件和本地模块代理。输出目录须为新路径。

```text
python -B -X utf8 build_source.py --go C:/Go/bin/go.exe --workflow-sdk-zip C:/exports/pluginsdk-workflow-v1.0.0.zip --workflow-sdk-sha256 fe2a67d189e73324c0007df0e1724a5216768cb73fde5326a07e9ded2cccfd27 --platform-sdk-zip C:/exports/pluginsdk-v2.1.0.zip --module-proxy C:/GoCache/pkg/mod/cache/download --out C:/exports/eino-2.1.0
```

复建器在两个临时目录和独立 Go 缓存中分别验证模块摘要，关闭代理后编译 worker，并用公开 CLI 打包、检查清单和校验归档。每轮都运行编译后 worker，核对两个终止分支、从非直接祖先读取值、取消、迟到回复和进程输出结束。两轮结果一致后交付 ZIP、整包摘要及 worker 摘要。

## Linux amd64 制品

从 Windows 交叉构建时，用已安装的 WSL Ubuntu 执行 Linux worker。通过 `--wsl-distribution` 选择现有发行版，默认 `Ubuntu`。构建需要 Linux 可用的挂载路径，容许原生执行。脚本也接受 Linux amd64 的 Go 1.27.2，届时直接运行 ELF。Linux CLI 使用独立的插件平台 SDK v2.2.0 和显式 ZIP 指纹。[Linux CLI 依赖锁](linux-sdk/go.sum)

```text
python -B -X utf8 build_source.py --go C:/Go/bin/go.exe --platform linux-amd64 --workflow-sdk-zip C:/exports/pluginsdk-workflow-v1.0.0.zip --workflow-sdk-sha256 fe2a67d189e73324c0007df0e1724a5216768cb73fde5326a07e9ded2cccfd27 --platform-sdk-zip C:/exports/pluginsdk-v2.2.0.zip --platform-sdk-sha256 eb0b06a6f528758743f02fd45fba08e7bccd7a3f21bb702e0cde6e2e4ba39814 --module-proxy C:/GoCache/pkg/mod/cache/download --out C:/exports/eino-2.1.0-linux
```

Linux ZIP 含 `manifest.json` 和 Linux ELF `worker`，Windows ZIP 继续使用 `worker.exe`。Linux 执行方须在可信暂存目录赋予 `worker` 执行权限。当前 Windows 交付使用原 SDK 和摘要。Linux 作者验收覆盖 ELF 与帧协议，由 Host 另行验收自托管安装、权限和受控进程。[Linux 域清单](source-manifest-linux-amd64.json)

构建元数据用于盘点实际链接模块的许可文件。许可材料附在 ZIP 之外，包含 Go 工具链、链接上游模块的原许可和适用 NOTICE。Aboard 工程沿用 `LicenseRef-Aboard-Internal`，对外发行须另行核准。[本地许可清单](../../../.data/logs/eino-linux-source-1223/third-party-licenses.json)

旧 Eino 1.0.0 由历史构建脚本复建。Eino 2.0.0 的 v2 域包通过固定 worker 字节复打包。两份历史制品的身份和验证见[任务记录](../../../specs/004-workflow-engine/tasks.md)。正式工作区准入、授权和运行由 Host 验证。
