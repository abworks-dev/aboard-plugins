# Agent 多轮运行时制品

`aboard.agent.runtime` 1.0.0 使用 v2 域 `agent.runtime` 和 `aboard-agent-runtime/1`。每个平台的域 ZIP 携带清单和小型原生描述程序。作者探针以无参数方式运行描述程序，核对标准输出与构建时嵌入的 `pin.json` 原字节。Host 在准入时校验描述程序的字节摘要，按核准的工作区绑定和资产固定值直接托管 Node 进程。角色包继续通过各自的 `agent.role.plan` 提供角色策略。

`aboard.agent.runtime-assets` 1.0.0 按 `windows-amd64` 或 `linux-amd64` 单独交付。ZIP 中的 `manifest.json` 列出固定入口、Node 版本及摘要、生成绑定、npm 锁文件摘要和每份有效载荷文件的路径、长度、摘要与可执行标记。`pin.json` 固定平台、资产身份、整包和清单摘要。资产包保留锁定输入中的许可与声明文件。部署时从同一资产包核验 `node.exe` 或 `node`、`bindings/host_runtime.mjs`、`runtimes/agent-js/entry.mjs` 及同目录依赖。包和资产固定值由 Host 审查与装配，工作区权限仍由 Host 核定。

## 离线复建

作者输入来自 Host 的冻结导出物。每个平台需要源 ZIP 及其发布方提供的 JSON 锁。锁包含 `schemaVersion`、`sourceId`、`platform`、`archiveSha256` 和 `nodeVersion`。另需公开 v2 SDK ZIP 及其 SHA-256。构建器使用 Python 3.11 标准库和 Go 1.27.2。将本目录拷贝到独立目录，准备已核验的导出物，再指定空闲的输出路径。

```text
python -B build_assets.py build --source EXPORT.zip --source-lock EXPORT.lock.json --out assets
python -B build_assets.py verify --archive assets/ASSETS.zip --pin assets/pin.json
python -B build_domain.py --go PATH_TO_GO --sdk-zip SDK.zip --sdk-sha256 SDK_SHA256 --asset-archive assets/ASSETS.zip --asset-pin assets/pin.json --out domain
```

`ASSETS.zip` 是构建打印的固定平台对应的 `aboard.agent.runtime-assets-1.0.0-<platform>.zip`。旁置 `manifest.json` 与 ZIP 内清单逐字节相同。旁置 `pin.json` 固定两者的摘要，其原字节嵌入域 Worker。用相同锁定输入在第二个独立目录重复执行资产构建，比较 ZIP、清单和固定值的 SHA-256。域构建在独立源码目录编译两份 Worker，要求可执行字节与 SDK 打包结果一致，并调用公开 CLI 验包。`build.json` 记录实际 Go、SDK、平台、Worker 与域 ZIP 摘要。

在对应原生平台，可以用 Host 已导出的合成 Agent 控制向量验证 Node 版本、真实进程启动、`HostStage` 应答和退出。

```text
python -B probe_assets.py --archive assets/ASSETS.zip --pin assets/pin.json --vectors VECTORS.json --vectors-sha256 VECTORS_SHA256
```

作者探针只使用合成控制帧。Host 的正式会话、工具授权、取消、物理收尾与冷读由集成验收覆盖。

## 为 Host 准备部署目录

使用按已核准摘要取得的资产 ZIP 和 `pin.json`，在新目录验证并物化固定闭包。`materialize` 保留 Node、JS 入口、生成绑定与依赖路径，逐文件验证写入字节后再落清单和固定值。

```text
python -B build_assets.py materialize --archive assets/ASSETS.zip --pin assets/pin.json --out product
```

输出是供 Host 部署接收的普通文件目录。通过对应系统的部署入口将其放入 Host 控制的只读位置，并使用该平台的域 ZIP 与工作区绑定。Host 保有安装批准、权限校验、长驻进程与结果事实。Windows 和 Linux 的一轮请求及工作区租约均沿用已有 Agent 控制帧与 Run 帧。

## 已核验的 1.0.0 本地制品与边界

本版 Windows 资产从 Host 指定并锁定的合成验收导出物 `synthetic.fixed.agent.008` 复建；Linux 资产从先前实际 Linux 验收保留的 Node `v24.22.1` 和 npm 产品闭包导出。Linux 来源的产品清单重新计算为 `ce5a2c8d95516527186f126289ef22d7d64df344805a4918b005f2b320fa8c20`，与历史验收一致。两条 npm `.bin` 便捷链接（`pi-ai`、`anthropic-ai-sdk`）未纳入只含普通文件的导出；其目标文件全部保留。没有改写源目录。

两个平台的 ZIP、域包、固定值和本地真实启动证据位于 Plugins 的 `delivery/agent-runtime-1.0.0`。域 Worker 以无参数方式实际运行并核对标准输出与固定值原字节。资产探针在私有目录逐文件解包并核验，再实际执行包内 Node；Windows 与 WSL Ubuntu 均返回匹配请求的 `runtimeStaged` 帧并正常退出。这里是作者侧打包及进程控制启动证据，不等同于 Host 准入、模型或工具调用、正式会话、取消、物理收尾或产品验收。

Windows 输入是保留的合成资格样本，源清单中的 `LicenseRef-Synthetic008Fixture` 及 npm 包自带许可文本不构成发行许可证明。Linux 保留的是本地验收闭包；本版保留输入内已有许可文件，不新增许可授权或发布范围，也未将第三方代码宣称为已获对外发行批准。安装包与资产包的准入、来源与许可核定仍由 Host 负责。
