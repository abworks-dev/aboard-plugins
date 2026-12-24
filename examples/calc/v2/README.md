# 精确算术 2.0.0

`aboard.examples.calc@2.0.0` 声明工作区动作 `math.expression`。表达式支持精确算术、单位换算和显式 UTC 公历计算。`places` 取 0 至 40，十进制中点远离零舍入。成功时返回约分后的 `exact`、去除小数尾零的 `decimal` 和 `rounded`，计算失败时返回 `syntax`、`divisionByZero`、`domain` 或 `limit`。格式无效的请求由调用边界拒绝。源码和移植许可见 [MIT 许可](LICENSE)。

在 Windows amd64 上用 Go 1.27.2、Python 3 和 Host 公共 SDK r2，指定新输出目录运行以下命令。脚本核对[仓库的冻结归档](../../../pluginsdk-v2.lock.json) SHA-256 `e3d8ec2cd5a1167cc47919fd1507a3d28f6462a1bf8cb6e12de7d048720d55c9` 和 [Go 模块摘要](go.sum)。

```text
python -B -X utf8 verify.py --go C:/path/to/go.exe --out C:/exports/calc-v2
```

脚本只从本地文件代理获取模块，在两个独立临时目录关闭代理后分别编译。它使用[算术向量](vectors.json)检查真实处理函数和编译后进程，核对公开 CLI 的 `pack`、`inspect`、`validate` 与 `test`，并比对两次 ZIP 及 worker 摘要。输出包括 ZIP、MIT 许可和它们各自的 `.sha256`。

## 作者试算与检查

`scripts/plugin.py inspect` 使用 SDK v2 的只读 CLI，要求独立核准的整包 SHA-256。`scripts/plugin.py try` 从受信作者源码编译新进程，以公开 `sdk.Exchange` 取得 JSON 结果。`--source` 可指定作者模块。两条命令均使用同一 [SDK v2 锁](../../../pluginsdk-v2.lock.json)。已接收插件的工作区绑定、授权和受控进程由 Host 验证。
