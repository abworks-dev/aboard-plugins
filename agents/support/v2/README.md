# 售后角色计划 2.x

`aboard.agent.support` 通过工作区动作 `agent.role.plan` 为一次调用选择回答风格。请求必须包含 `runtime`、`followUp`、`readResourceVersion`、`searchKnowledge` 和 `calculate`。其中 `runtime` 为至多 16 字符的字符串，其余字段均为布尔值。返回对象有一个必填的 `style` 字段。两个对象都拒绝多余字段。布尔值表示本次调用已经选定的工具，工作区授权、模型会话及实际工具调用由 Host 处理。

- **2.0.0 Pi 售后答疑员** 使用对话布局 `conversation`，可选 `read_resource_version`。普通回答返回 `brief`，读取版本时返回 `sources`。[Pi 角色声明](profiles/pi/role-contribution.json)
- **2.1.0 Eino 售后复核员** 使用核对布局 `review`，可选 `read_resource_version`、`search_knowledge` 和 `calculate`。普通回答返回 `checklist`。选择了计算时返回 `amounts`，其余已选工具返回 `sources`。[Eino 角色声明](profiles/eino/role-contribution.json)

两版允许无工具追问，返回 `follow-up`。带工具追问、错误运行时和超出角色候选范围的工具请求均被拒绝。Worker 只接收上述五个字段，使用公开 SDK 在标准输入输出上应答一次。

角色声明包含 `id`、`packageId`、`packageVersion`、`actionId`、`label`、`runtime`、`layout`、`allowedTools`。每份声明与对应 ZIP 分别校验 SHA-256。候选工具由 Host 结合已确认的工作区设置与权限判断。该作者验证覆盖声明和 worker，实际接收与多轮运行另行验证。

## 离线复建

在 Windows amd64 使用 Go 1.27.2、Python 3.11 和冻结的公共 SDK `v2.0.0`。归档 SHA-256 固定为 `e3d8ec2cd5a1167cc47919fd1507a3d28f6462a1bf8cb6e12de7d048720d55c9`，Go 模块摘要固定在 [go.sum](go.sum)。指定全新输出目录，从插件仓根运行。

```powershell
python -B -X utf8 agents/support/v2/verify.py --go C:/path/to/go.exe --sdk-zip deps/pluginsdk-v2.0.0.zip --out .data/logs/support-v2-fresh
```

独立作者可以拷贝当前目录，并用 `--sdk-zip` 指向收到的冻结归档。每轮在独立临时目录和 Go 缓存中编译，模块仅从本地文件代理取得。脚本核对 SDK CLI 的 `pack`、`inspect`、`validate` 和 `test`，还用 SDK 的 `Exchange` 检查编译后真实进程的应答、退出和标准输出边界。复建一致后，`pi`、`eino` 目录分别输出 ZIP、角色声明及各自的校验文件。加 `--profile pi` 或 `--profile eino` 可只构建一个版本。
