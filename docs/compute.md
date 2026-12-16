# 开发精确算术插件

在 Windows amd64 上使用 Go 1.27.3 和 Python 3.11，从工程根目录运行。SDK v0.2.0 随包提供，使用本地模块代理和空模块缓存。开发命令会编译和运行当前工程，仅用于本人信任的源码。

```powershell
python -B scripts/plugin.py doctor
python -B scripts/plugin.py new ../mycalc team.exact
cd ../mycalc
python -B scripts/plugin.py check
python -B scripts/plugin.py test
python -B scripts/plugin.py pack --version 1.0.0 --out delivery/review
python -B scripts/plugin.py verify-clean
python -B scripts/plugin.py logs
```

`new` 生成可独立运行的项目。修改 [实现](../examples/calc/expr.go)、[向量](../examples/calc/plugin_test.go) 与[作者信息](../examples/calc/plugin.go)，保留上游许可。`check` 核对依赖和 Go 静态检查。`pack` 要求新目录，执行测试、两次构建比对和新工作进程握手。`dev` 观察本项目文件变化，每次只生成新候选。构建失败保留上个候选，按 Ctrl+C 结束。`starter` 后接新 ZIP 路径，生成仅含公开材料的起步包。`logs` 显示最近 20 条命令的时间、耗时与状态，省略表达式和结果。

## 试用已审查的包

从可信渠道另取 Host 的 `aboard-plugin.exe` 和已复核的整包 SHA-256。将其路径和核准摘要分别放入 PowerShell 变量 `$receiver` 与 `$approved`。只读检查不运行归档，试用只在临时私有目录执行一次，不安装、不授予工作区权限。原生程序可访问操作系统，仅限受信代码。

```powershell
$zip = (Get-ChildItem delivery/review/*.zip).FullName
python -B scripts/plugin.py inspect $zip $approved --receiver $receiver
python -B scripts/plugin.py try $zip $approved '0.1+0.2' --places 5 --receiver $receiver
```

表达式最多 512 个 ASCII 字符。支持四则、截断余数、右结合整数幂、括号、十进制科学计数法、二八十六进制及 `abs floor ceil round trunc min max gcd lcm fact`。`1/3` 保留精确分数，精度 5 时小数为 `0.33333` 且标记舍入。小数保留 0 至 40 位，中点远离零。`1/0` 返回 `divisionByZero`，`2^(1/2)` 返回 `domain`，缺括号返回 `syntax`。中间值分子和分母各限 4096 位二进制，深度 48，阶乘上限 500，超限返回 `limit`。参数或协议不合法时整体拒绝。试算超时不自动重试。

## 1.2.0 单位、日期与诊断

`convert(3*1024,KiB,MiB)` 返回 3。单位区分大小写，支持数据 bit B kB MB GB TB KiB MiB GiB TiB kb Mb Gb，时间 ns us ms s min h d wk，长度 nm um mm cm m km in ft yd mi nmi px pt pc，质量 mg g kg t oz lb，角度 deg turn grad，温度 C F K。不同量纲拒绝换算。

日期为 UTC 公历 YYYYMMDD 数字。`days(20240228,20240301)` 返回 2。`adddays`、`addmonths`、`addyears` 第二项为有符号整数，后两者遇短月截到月末。`weekday` 从周一 1 计数，`isoweek`、`yearday`、`unix` 分别返回 ISO 周数、年内天数、UTC 零点秒数。仅处理明确日期，不读取当前时间或解析时区。

运行 `python -B scripts/plugin.py report report.json`，在工作台开发者中心打开新报告。报告包含工程摘要、SDK 摘要、协议、环境和校验结果，以及近期 20 次命令的脱敏状态。失败报告也可查看，报告本身不能核准插件。制包与复建时显式传入 `--version 1.2.0`。

## 兼容和升级

|能力|SDK|进程协议|升级方式|
|---|---|---|---|
|原检索实现|v0.1.0|`aboard.retrieval/1`|保持原锁与 `scripts/build.py`|
|精确算术|v0.2.0|`aboard.compute/1`|更新版本、独立复建、核准新摘要、预览安装，再分别选择两个入口|

换版时已有摘要不能复用同一版本号。回退时重新选用旧包，撤销所有工作区引用并等待调用结束后才可卸载。上游 [Calc 0.1.0](https://github.com/magpie-community/plugins/tree/58b4d282eb3d681f951e5403a873acf29e4ff30f/packages/calc) 无运行依赖，算术部分按 [MIT](../examples/calc/LICENSE) 移植到 Go，采用更小的资源上限。没有引入上游网关、日期或单位换算。
