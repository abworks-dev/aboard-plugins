# PluginSpecIR/1 规格目录 (`specs/`)

本目录存放由 Aboard「插件工坊」生成或开发者手工编写的 `PluginSpecIR/1`（`schemaVersion: "plugin-spec/1"`）插件规格文件。

## 规范要求

- 所有规格文件须严格符合 `aboard-host/contracts/plugin-workshop-v1.json` 闭合 Schema。
- 自定义市场插件严禁使用官方保留命名空间 `aboard.*` 或 `publisher: "aboard"`。
- `compliance.upstreamCodeCopied` 必须为 `false`；如声明 `managedRuntime`，`loopbackOnly` 必须为 `true`。
- 参考样例：[example-spec.ir.json](example-spec.ir.json)。
