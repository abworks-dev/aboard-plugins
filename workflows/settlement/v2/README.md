# 订单结算 2.0.0

`aboard.workflow.settlement@2.0.0` 声明工作区动作 `math.settlement`，供 Host 绑定工作流计算。表达式支持有符号十进制、括号和四则。节点之间传递约分后的 `exact`，展示时按 `places` 对 `decimal` 舍入。输入只包含当前表达式和精度。包沿用 `LicenseRef-Aboard-Internal`。

[独立节点模板](node-template.json)保留订单结算 1.1.0 的纵向四步。数量初值为 3，扣款为 200 分，服务费率为 500 基点，分为 2 份。四个节点的展示精度均为两位。以单价 17.5 为例，四步精确值分别为 `105/2`、`101/2`、`2121/40`、`2121/80`，每份显示 `26.51`。模板与 v2 ZIP 分别固定 SHA-256，Host 审核模板并绑定对应工作流动作。

在 Windows amd64 上，用 Go 1.27.2、Python 3 和 Host 公共 SDK r2 从仓库根运行共同的[离线复建验证器](../../../examples/calc/v2/verify.py)。验证器通过 `--source` 只取本结算模块的源码、模块锁、模板和合成向量。

```text
python -B -X utf8 examples/calc/v2/verify.py --source workflows/settlement/v2 --go C:/path/to/go.exe --out C:/exports/settlement-v2
```

脚本校验 [Go 模块摘要](go.sum)。两轮复建各自运行[合成向量](vectors.json)、[节点串联验证](template_test.go)和编译后 Worker 测试。输出包括 ZIP、节点模板和它们各自的 `.sha256`。
