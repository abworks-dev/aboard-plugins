# Aboard `aboard.plugin.v2` 独立插件起步模板

本目录提供开发独立第三方 Aboard v2 插件的起步模板，覆盖扁平与嵌套对象/数组/浮点数 Schema、可配置帧上限、以及宿主托管空间 KV 存储示例。第三方插件建议维护在**作者自己的独立 Git 仓库**中，无需向 `aboard-plugins` 官方核心仓提交源码。

## 目录结构

- `manifest.json`：运行态契约清单（声明发布者命名空间、`id`、版本、SPDX 许可证、`maxFrameBytes`、`permissions.storage` 与嵌套闭合 Schema；`platform` 与 `workerSha256` 由打包器自动注入）。
- `plugin.meta.json`：市场目录展示元数据（标题、摘要、分类、标签与兼容 SDK 版本）。
- `main.go` / `main_test.go`：基于 `github.com/abworks-dev/aboard-host/pluginsdk/v2` 的受控标准输入/输出 Worker，包含 `metrics.count`、`metrics.analyze-batch`（嵌套对象/数组/浮点数）与 `metrics.memo-save`（宿主托管 KV `sdk.StorageFromContext(ctx).KVPutString`）及内存管道单元测试。
- `vectors.json`：供 `aboard-sdk test` 离线校验的合成输入输出向量。

## 快速构建与离线自检

### 独立作者使用平台 SDK v2.11.0

准备本机 Go 1.27.5、Python 3.11 和一个空目录。在目录内放入本模板的副本 `plugin-starter/` 和上游提供的 `pluginsdk-v2.11.0.zip`。以下示例面向 Windows amd64。脚本中的摘要取自本版 `sdk/sdk-locks.json` 的 `sdks.platform.sha256`，使用其他版本时须先向上游核对锁定材料。

模板附带新版本的 `go.sum`。空模块缓存仍需从本地导入对应的 SDK 归档。将以下代码保存为与 ZIP 同级的 `build.py`，在该目录执行 `python -B build.py`。脚本只使用本地文件代理导入已核对的 SDK，核对项目的 `go.sum`，再离线构建官方 CLI、测试处理函数并打包。每次构建使用新的输出目录，保留原有制品。

```python
from pathlib import Path
from zipfile import ZipFile
import hashlib, io, json, os, subprocess

module = "github.com/abworks-dev/aboard-host/pluginsdk/v2"
v = "v2.11.0"
raw = Path(f"pluginsdk-{v}.zip").read_bytes()
if hashlib.sha256(raw).hexdigest() != "39c066c61f0ccbe8fe36ede51acd2bf9cabae46443b3d46f807ce78f2c2a3563":
    raise SystemExit("SDK SHA-256 mismatch")
out = Path("out").resolve()
out.mkdir()
proxy = out / "proxy"
dest = proxy / module / "@v"
dest.mkdir(parents=True)
(dest / f"{v}.zip").write_bytes(raw)
with ZipFile(io.BytesIO(raw)) as z:
    (dest / f"{v}.mod").write_bytes(z.read(f"{module}@{v}/go.mod"))
(dest / f"{v}.info").write_text(json.dumps({"Version": v, "Time": "1980-01-01T00:00:00Z"}))

env = dict(os.environ, GOENV="off", GOWORK="off", GOTOOLCHAIN="local", GOFLAGS="",
           GOMODCACHE=str(out / "modules"), GOPROXY="off", GONOPROXY="none",
           GOSUMDB="off", GOVCS="*:off", CGO_ENABLED="0", GOOS="windows", GOARCH="amd64")
def run(*args, **overrides):
    subprocess.run(args, cwd="plugin-starter", env={**env, **overrides}, check=True)

run("go", "mod", "download", f"{module}@{v}", GOPROXY=proxy.as_uri())
run("go", "test", "-count=1", "-mod=readonly", "./...")
cli, worker = out / "aboard-sdk.exe", out / "worker.exe"
build = ["go", "build", "-mod=readonly", "-trimpath", "-buildvcs=false", "-ldflags=-s -w -buildid="]
run(*build, "-o", cli, module + "/cmd/aboard-sdk")
run(*build, "-o", worker, ".")
pkg = out / "acme.text-metrics-1.0.0-windows-amd64.zip"
run(cli, "pack", "-manifest", "manifest.json", "-worker", worker, "-platform", "windows-amd64", "-out", pkg)
pin = hashlib.sha256(pkg.read_bytes()).hexdigest()
run(cli, "validate", "-package", pkg, "-sha256", pin)
run(cli, "test", "-package", pkg, "-sha256", pin, "-vectors", "vectors.json")
```

`go test` 通过模板的 `main_test.go` 调用真实 Go 处理函数并模拟 KV。`aboard-sdk test` 使用向量中的合成输出验证协议对话，不运行归档中的 Worker。安装、授权和实际调用仍需在 Host 中独立验证。保留生成的 `go.sum`。分发时附带核对过的整包 SHA-256 及适用的许可和署名，勿分发缓存。

### 仓库维护者自检

在完整 `aboard-plugins` 仓库根执行 `python -B tools/plugin_ctl.py test-template` 可检查模板并构建各目标平台的归档。独立作者无需该仓工具。

分发与安装可使用 GitHub Release 和 Aboard 控制台「资源库 → 插件」的本地包入口，也可通过自定义 `market.json` 目录源浏览。

## 开源与商业许可自由度

- **协议完全自由**：第三方独立插件仅依赖按 **Apache-2.0** 提供的公共 `pluginsdk/v2` 并通过受控 `stdin` / `stdout` 进程边界与 Aboard Host 通信，**不受 `aboard-plugins`（Apache-2.0）或 `aboard-workbench`（AGPL-3.0）的许可传染限制**。你可以为自己的插件自由选择任意开源协议（如 `MIT`、`Apache-2.0`、`BSD-3-Clause`、`GPL` 等）或**闭源商业付费许可**。
- **命名空间规范**：请将 `manifest.json` 中的 `publisher` 与 `id` 前缀替换为你自己的组织或个人标识（例如 `acme.text-metrics`），不要使用官方保留的 `aboard.*` 命名空间；详见仓库根 [TRADEMARKS.md](../../TRADEMARKS.md)。
