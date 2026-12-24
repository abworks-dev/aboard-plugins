# SAG Wiki 托管候选（Windows amd64）

这是 Plugins 仓内独立、显式启用的托管运行时候选，不是 Host 安装包，也不定义或替换 Host 领域协议。它验证官方原生 CLI/HTTP 服务、固定版本字节、仅快速检索的适配和最小的进程生命周期，供 Host 019 集成评估。没有桌面界面、模型配置、深入检索、问答、格式转换或自动启动登记。未接入日用环境，未提交、推送或发布。

## 固定来源与制品身份

| 对象 | 已核对的身份 | 边界 |
| --- | --- | --- |
| 上游 API 文档 | `Zleap-AI/SAG-Wiki` 的 `d127a7cac741b7ed7f25f18cf255bf8f10d64947`，MIT 许可 | 设计所引用的文档快照，不等于 v1.0.5 发布提交 |
| GitHub `v1.0.5` | annotated tag 对象 `dd5142dca94b215d1254d002003a587affa4ce1f` 解引用到提交 `0f2e860c4e576fe513ee2e18bfa9f4e0585b694d`；Windows 发布 metadata 的 build ID 为 `release-df5bffd7852b16c5` | GitHub 该版 Windows 附件是带桌面的 `setup.exe`，本候选未下载或运行安装器 |
| npm `@zleap-ai/sag@1.0.5` | 官方 tarball `sag-1.0.5.tgz`，139,340,722 字节，SHA-256 `9303a880f6aa86f496eac5bdc962fd34721de79a8b67eebe3bd0d16521f6f40c` | 本候选实际消费的官方分发；npm 版本元数据没有 `gitHead`，不能声称从发布提交独立重建了官方二进制 |
| 原生 Windows CLI | tarball 中 `package/native/win32-x64/sag.exe`，51,183,616 字节，SHA-256 `6be3fefb660e5377ebcd29c08ada9b4478546331097bdc233a50e8e6ab44e68f` | 只提取这一可执行文件，不安装 npm 包、其他平台文件、PDF 组件或桌面应用。`--build-info` 返回的内嵌 ID 与 GitHub Windows 发布 metadata 一致；这是身份交叉证据，不是发布签名验证 |
| 上游许可 | 固定文档提交的 `LICENSE`，SHA-256 `735a34d013f65abea13a18ded72eda3362156cdab391fe3e48649730b3aafa2c` | MIT；随候选保存为 [LICENSE.upstream.txt](LICENSE.upstream.txt) |

上述准确版本、大小、摘要及 registry integrity 在 [upstream.lock.json](upstream.lock.json)。[build.py](build.py) 核对整个 npm 压缩包大小、SHA-256、SHA-512 integrity、包名/版本、精确成员名/大小、原生文件摘要及构建 ID 字串，再仅把原生程序、适配器、许可和锁打包。构建不执行上游程序、不读取相邻仓、不需要第三方 Python 包。字节锁定不等于独立验证上游签名或安全性；原生程序是受信本机代码，不是恶意代码隔离。

从本仓根目录运行（输出目录必须不存在；省略 `--fetch` 时完全离线）：

```powershell
python -B -X utf8 knowledge/sag-managed/build.py --fetch --archive <新的压缩包路径> --out <新的输出目录>
python -B -X utf8 knowledge/sag-managed/build.py --archive <已核验的压缩包路径> --out <另一新目录>
```

每次输出 `sag-wiki-managed-candidate-1.0.5-windows-amd64.zip` 和同名 `.zip.sha256`。包内仅 `sag.exe`、`adapter.py`、`upstream.lock.json`、`LICENSE.upstream.txt`。本候选使用 Windows 本地 `sag.exe` 入口，运行时无需 Node.js 或 npm。接收格式由 Host 负责人另行确认。

## 类型化快速检索

[adapter.py](adapter.py) 只通过 `127.0.0.1` 使用实例专属端口和 Bearer，不读取全局环境中的 URL/Key，不接受任意基础 URL，也没有深层模式回退。

- `SagClient.status(scope)` → `Status(api_healthy, index_ready, indexed_files)`。`api.enabled && api.running` 只说明 HTTP API 健康；只有 `/v1/status` 中恰好一个匹配本实例目录的 root 为 `ready` 且索引文件数等于本次允许的快照数，才报告本范围索引就绪。版本不符、结构无效或重复 root 都报错。不把服务存活冒充索引就绪。
- `SagClient.search(scope, query, limit=10)` → `SearchResult(request_id, elapsed_ms, passages, truncated)`。请求固定 `mode: "fast"`、`paths: [scope.root]`、非空非纯空白查询（最多 2000 字符）和 `1..100` 的整数 limit。响应必须是 fast、在限额内；`truncated` 单独保留，HTTP 非 200 与无命中绝不混为一谈。响应及请求各有 512 KiB、32 KiB 上限。
- 每条 `Passage` 带 Host 的 `source_id`、`content_version`、本范围内 `/` 分隔的相对 `filename`、一基 `start_line`/`end_line` 和原句 `content`。适配器先核对快照清单与规范路径，拒绝链接/非规范路径、未授权额外文件及范围外返回路径；再按快照 SHA-256 重读原文，用 LF 规范化后的确切源码行逐字比对返回片段。文件名、行号、内容或版本内容漂移不能成为引用。对没有定位映射的转换正文不作此承诺；本候选只接受经 Host 投递的 UTF-8 Markdown/纯文本合成或获准快照。

这是适配与交付前本地复核，不代替 Host：Host 仍须计算调用者权限、授权目录/内容版本/generation、撤销和升级漂移，按正式来源映射引用，并在交付前再次核对。上游 Key 的目录级限制不能表达更细粒度权限；所需粒度更细时，Host 必须缩小实际可检索副本或拒绝，不能只依赖适配器过滤。候选不访问正式资料数据库，不生成正式引用，不把上游分数当作跨后端替换依据。

## Host 托管边界与生命周期要求

[smoke.py](smoke.py) 是可重复的合成实进程见证，不是生产监督器。它展示 Host 需要承担的以下职责；Host 端口、资源限制、配额、安装/升级/回滚、冷读和组合验收未在此实现或声明。

1. **按实例分配私有资源。** Host 为目标工作区显式启用时，为实例分配私有 `127.0.0.1` 端口、独立 `SAG_DATA_DIR`、私有暂存目录、进程和预算。上游默认监听 `0.0.0.0:24681`，不能沿用默认值。见证显式 `api start --host 127.0.0.1 --port <分配端口>`，再从 Windows TCP 表确认只有该 loopback 地址/端口和唯一 PID，且 `autostart=false`、`lan_urls=[]`。端口号由 Host 实际分配；候选不预留固定端口。
2. **暴露可写私有副本，不暴露正式目录。** 实际 `sag add` 会在每个被索引根目录生成 `.sagignore`（本次写入扩展名及转换选项）。因此 Host 必须向服务暴露本实例专属、可写的获准内容副本或投递目录，而不是用户正式原文目录。适配器仅容许根目录这个服务控制文件，嵌套同名文件、其他额外文件、链接均拒绝，且 `.sagignore` 永远不会成为引用。索引器没有改动合成源文件，但可写 `.sagignore` 是已观察的副作用。
3. **区分 API 与索引，拥有真实进程。** 上游 `api start` 会拉起/连接后台服务，CLI 子进程不是服务生命周期。见证以真实监听 PID 持有等待句柄，只在各自 `SAG_DATA_DIR` 下调用 API、导入、创建测试范围和停服，并等待该 PID 退出、端口消失。`service stop` 会停止整个上游实例服务；Host 不能把它当作可误停别的实例的操作。若服务启动失败，上游 CLI 可能等待并返回笼统错误，监督器应有界等待、收尾自己创建的资源并保留失败证据。
4. **每次授权一个范围与凭据。** 见证对每个独立实例登记一个合成目录，用上游 `api key create --path <该实例根>` 创建实例专属测试 Key；不打印或落日志，Key 仅存于实例私有状态。不读取真实 Key、正式目录或已有日用实例。生产保管、撤销、重启后 desired/actual/health/authorization 对账由 Host 负责。
5. **保留 Windows 已知文件夹解析上下文。** 初始剥离 `USERPROFILE`/`APPDATA` 等环境时，原生服务报告“无法获取用户配置目录”，并未开始服务；这不等于安全隔离已验证。最终见证仅传递允许列表中的系统/用户配置发现变量（不含任意凭据），把 `TEMP`/`TMP`/`SAG_DATA_DIR` 指向各自夹具。Host 若用受限环境启动，应验证该依赖并监控实际读写，不能把失败探针当作沙箱保证。

## 已执行验证与限制

在 Plugins 仓根目录运行：

```powershell
python -B -X utf8 -m unittest discover -s knowledge/sag-managed/tests -v
python -B -X utf8 knowledge/sag-managed/smoke.py --exe <核验过的 sag.exe 路径> --evidence <Plugins 的 .data/logs 下新证据目录>
```

证据位于 Plugins 的 [`.data/logs/knowledge-sag-managed-1223`](../../.data/logs/knowledge-sag-managed-1223)，包括 28 项适配器与构建单测、独立双构建比较、真实原生版本/构建身份、最终 ZIP 解包的两实例见证及失败探针记录。真实见证核对不同 PID、端口与状态目录、仅 loopback、API 健康与合成索引就绪、精确文件名和原句行范围、互查目录被 403 拒绝、互查标记无结果、上游撤销测试 Key 后其状态与检索均被 401 拒绝、另一实例继续健康、源文件未改，以及停服后两个进程退出且端口关闭。单测覆盖非 200、错误模式、越界路径、额外文件、源漂移、行内容不符、响应预算和就绪标志。

尚需 Host 和 Workbench 联合验收。待验证事项包括 Host 安装与权限绑定、CPU/内存/磁盘/网络出站隔离、转换文档定位、索引重建、升级回退和撤权后的旧引用冷读。
