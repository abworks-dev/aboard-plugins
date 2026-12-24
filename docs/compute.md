# 开发精确算术插件

在 Windows amd64 上用 Go 1.27.2 和 Python 3.11，从插件仓根目录运行。[公共 SDK v2 锁](../pluginsdk-v2.lock.json)提供冻结归档与摘要。`--go` 可指定 Go 1.27.2 的路径，`--sdk-zip` 可指定另一份摘要相同的公开归档。命令使用本地文件代理和独立模块缓存。

```powershell
python -B -X utf8 scripts/plugin.py doctor
python -B -X utf8 scripts/plugin.py check
python -B -X utf8 scripts/plugin.py test
python -B -X utf8 scripts/plugin.py pack --out .data/logs/calc-review
python -B -X utf8 scripts/plugin.py logs
```

作者可复制 [精确算术 v2 工程](../examples/calc/v2/README.md)，修改实现、向量与清单并保留上游许可。通过 `--source` 指定作者模块。`check` 核对依赖并执行 Go 静态检查。`test` 运行真实处理函数和编译后的 worker。`pack` 和 `verify-clean` 均从两个独立目录复建和比对，输出目录须为新路径。`logs` 只记录命令名称、时间、耗时及状态。

## 检查归档与本地试算

将独立核准的整包 SHA-256 放入 PowerShell 变量 `$approved`。`inspect` 使用公开 SDK CLI 读取和校验归档清单。`try` 仅从指定的受信作者源码编译 worker，在临时目录执行一次公开 v2 协议请求，输出 JSON。它在当前 OS 用户权限下运行。需要验证安装、工作区用途、授权或受控进程执行时，使用 Host 对应入口。

```powershell
$zip = (Get-ChildItem .data/logs/calc-review/*.zip).FullName
python -B -X utf8 scripts/plugin.py inspect $zip $approved
python -B -X utf8 scripts/plugin.py try '0.1+0.2' --places 5
python -B -X utf8 scripts/plugin.py try '(2121/40)/2' --places 2 --source workflows/settlement/v2
```

表达式最多 512 个 ASCII 字符。支持四则、截断余数、右结合整数幂、括号、十进制科学计数法、二八十六进制及 `abs floor ceil round trunc min max gcd lcm fact`。`1/3` 保留精确分数，精度 5 时小数为 `0.33333` 且标记舍入。小数保留 0 至 40 位，中点远离零。`1/0` 返回 `divisionByZero`，`2^(1/2)` 返回 `domain`，缺括号返回 `syntax`。中间值分子和分母各限 4096 位二进制，深度 48，阶乘上限 500，超限返回 `limit`。参数或协议不合法时整体拒绝。试算超时不自动重试。

## 单位和日期

`convert(3*1024,KiB,MiB)` 返回 3。单位区分大小写，支持数据 bit B kB MB GB TB KiB MiB GiB TiB kb Mb Gb，时间 ns us ms s min h d wk，长度 nm um mm cm m km in ft yd mi nmi px pt pc，质量 mg g kg t oz lb，角度 deg turn grad，温度 C F K。不同量纲拒绝换算。

日期为 UTC 公历 YYYYMMDD 数字。`days(20240228,20240301)` 返回 2。`adddays`、`addmonths`、`addyears` 第二项为有符号整数，后两者遇短月截到月末。`weekday` 从周一 1 计数，`isoweek`、`yearday`、`unix` 分别返回 ISO 周数、年内天数、UTC 零点秒数。仅处理明确日期，不读取当前时间或解析时区。

## 接收与历史归档

精确算术的工作区动作是 `math.expression`，订单结算使用 `math.settlement`。管理员核准新版本及整包摘要后，由 Host 在工作流和智能体入口分别绑定适用动作并授权。结算模板另行核对摘要并接收。历史复建使用 Go 1.27.3，显式运行 `python -B scripts/plugin.py legacy-v1 verify-clean --version 1.2.0`。历史归档按原指纹查证，见[原任务记录](../specs/002-compute/tasks.md)。
