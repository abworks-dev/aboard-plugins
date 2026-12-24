# 独立插件作者样例

`acme.demo@1.0.0` 在同一个 Windows amd64 包里声明两个动作。`demo.count` 只面向工作区，计算 `text` 的 Unicode 码点数。`demo.summary` 只面向控制台，返回本次传入的 `count`。程序通过标准输入输出处理一次 SDK 调用。Host 审查包并绑定调用目标。样例源代码使用 [MIT 许可](LICENSE)，清单中的 `https://example.org/demo` 是示例地址。

## 离线复建

使用 Windows amd64 上的 Go 1.27.2、Python 3，以及 Host 017 的最终公共 SDK 导出 r2 `pluginsdk-v2.0.0.zip`。本工程锁定模块 `github.com/abworks-dev/aboard-host/pluginsdk/v2 v2.0.0`，归档 SHA-256 为 `e3d8ec2cd5a1167cc47919fd1507a3d28f6462a1bf8cb6e12de7d048720d55c9`。[go.sum](go.sum) 固定 Go 模块和 `go.mod` 的校验值。

进入此工程目录，将示例路径替换为本机 Go 和收到的 SDK ZIP。输出目录须是新路径。

```text
python -B -X utf8 verify.py --go C:/path/to/Go/bin/go.exe --sdk-zip C:/exports/pluginsdk-v2.0.0.zip --out ../../.data/logs/platform-author-new
```

验证器核对归档摘要并建立本地文件代理，在两个临时目录分别编译并比较整包摘要。模块缓存独立，Go 模块下载只访问本地代理，编译与测试期间关闭代理。在输出目录取得 `acme.demo-1.0.0-windows-amd64.zip` 及其同名 `.sha256`。

## 合成验证

验证器以公开 CLI 执行 `pack`、`inspect`、`validate` 与 `test`。`pack` 从 [作者清单](manifest.json) 和编译后的 worker 建包并填充 `workerSha256`，其他命令使用独立计算的整包摘要。SDK 的 CLI `test` 以合成对端验证向量。[正例](vectors.json)覆盖多字节文本、空文本和控制台摘要。[反例](vectors.invalid.json)为字符串字段传入数字，`test` 返回非零。

[Go 测试](main_test.go)复用同一组正例，分别通过 `sdk.TestExchange` 验证实际处理函数，通过 `sdk.Exchange` 验证编译后 worker 的标准输入输出。进程测试要求动作返回预期、标准输出在协议结果后结束、程序成功退出。Host 准入、按目标授权与 Workbench 联验另有验收入口。

## 换版与实现替换

三个候选包共用 SDK 及动作输入输出声明。`demo.count` 声明 `both`，Host 可在控制台和工作区分别绑定该动作。`demo.summary` 沿用控制台范围。每个 worker 只从标准输入接收本次参数并向标准输出返回结果。三个包均为合成样本，发布者与来源标识仅用于验收。

- `acme.demo@1.1.0` 使用 Go 的 `range` 迭代字符串，提供同一发布者下的换版和回退输入。回退原件为冻结的 `acme.demo@1.0.0`，其计数动作面向工作区。[Acme 实现](testdata/alternatives/acme/count.go)
- `contoso.demo@1.0.0` 将字符串转成 `[]rune` 后读取长度。[Contoso 实现](testdata/alternatives/contoso/count.go)
- `fabrikam.demo@1.0.0` 逐个解码 UTF-8 码点并按字节宽度前进。[Fabrikam 实现](testdata/alternatives/fabrikam/count.go)

将 `--baseline` 指向用 SDK r2 编译的原始 `acme.demo@1.0.0` ZIP。用新输出目录运行候选验证。[候选复建器](verify_alternatives.py)

```text
python -B -X utf8 verify_alternatives.py --go C:/path/to/Go/bin/go.exe --sdk-zip C:/exports/pluginsdk-v2.0.0.zip --baseline C:/exports/acme.demo-1.0.0-windows-amd64.zip --out ../../.data/logs/platform-author-alternatives-new
```

复建器核对基线摘要，并在两轮使用独立 Go 缓存构建三个候选。每轮都运行公开 CLI 和实际 worker 测试，复用三条正例与类型负例。新增正例验证 `e` 加组合重音计为两个码点。输出目录包含三个 ZIP 及各自的 SHA-256 校验文件。复建器要求每个包在两轮字节一致，三个候选和基线的 worker 摘要各异。Host 负责安装、授权、切换、回退和重开后的调用验证。
