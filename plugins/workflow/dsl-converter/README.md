# 工作流离线迁移与模板合并工具 (`aboard.workflow.converter.dsl`)

离线解析 **Dify（JSON / YAML）** 与 **n8n（JSON）** 工作流导出文件，生成 Aboard 工作流草稿或需要修复的迁移报告。工具不调用原服务，也不自动发布工作流。

## 动作清单 (`v1.2.0`)

本插件提供两项独立的离线能力（均基于 `pluginsdk/workflowprovider/dsl` 共享 YAML/JSON 解析、凭据剥离、`workflow/2` 静态校验与统一转换报告模型，与 `aboard.builder.dsl-migrator` 保持单一事实来源）：

### 1. 工作流离线转换（`dsl.convert-workflow`）

- **`sourceFormat: "dify"`**：解析真实 Dify 导出工作流（同时支持 JSON 与 YAML 中的 `workflow.graph.nodes` / `edges`），覆盖 `start`、`llm`、`knowledge-retrieval`、`if-else`（兼容 `conditions` 与 `cases`）、`question-classifier`、`iteration`、`http-request`、`tool`、`human-input`、`code` 与 `end`，映射至 Aboard 标准节点类型（`start`、`branch`、`call` [`agent.run` / `knowledge.retrieval` / `tool.v2` / `mcp.tool` / `notification.send`]、`parallel`、`foreach`、`approval`、`propose`、`end`）。
- **`sourceFormat: "n8n"`**：解析 n8n 导出 JSON 中的 `nodes[]` 与 `connections.main` 连接，识别能合并为 `parallel` 的独立并发调用。
- **严格校验与安全治理**：检测环路与悬空连边立即失败关闭；递归剥离内嵌 `credentials` / `secrets` / `apiKey` / `token` 及含鉴权信息的 URL 并输出 `strippedCredentialPaths`；对不受支持的高危节点（如 `code` / `executeCommand` / `ssh` / `readWriteFile`）输出带具体改造建议的 `unsupportedNodes[]` 与 `warnings[]` 并置 `publishBlocked = true`。

### 2. 可移植模板三方合并（`template.merge.preview`，向后兼容保留）

- 与工作流转换逻辑解耦，专用于对照基础版、本地修改与上游版本执行确定性三方对象合并，输出冲突明细并自动剥离凭据、授权、空间标识与运行态字段。该动作保留在本插件中以向后兼容现有空间模板更新入口。

## 迁移后如何判断能否发布

先检查 `summary.publishBlocked`，并按 `warnings[].sourceNodeId` 定位原节点。`unsupportedCount` 只统计不支持的节点，不能单独用来判断是否仍需绑定工具。

- Dify 的 IF/ELSE 和 n8n 的 IF/Switch 按原顺序判断每组条件，AND 遇假跳至下一组，OR 遇真进入当前组目标。请为每组及默认分支连接明确去向。仅直接接在 Webhook 后的 n8n 条件可将 `$json.field` 解释为 `input.payload.field`。
- Dify 知识检索的 `result` 在条件、迭代和结构化输出中映射到 `hits`。提示词等文本使用 `summary`，因为没有命中时仍有文字说明。
- n8n 的 Webhook 输出位于 `input.payload`。紧接 Webhook 的节点可以使用 `$json.field`，经过处理后需要显式指定上游节点及字段。系统无法确定当前数据来源时会报告 `UNSUPPORTED_EXPRESSION`。
- 比较条件引用未声明的输入、分支去向不全、分类器没有可验证的分类编号、并发路径无法保留或存在不可达节点时，转换器阻止发布并返回对应原节点的说明。`workflowJson` 与 `workflowDigest` 为空时，请先修复原流程再转换。
- `ACTION_BINDING_REQUIRED` 表示工具调用尚待核实。离线工具无法确认空间内已授权的 `tool.v2` 或 `mcp.tool` 实例。可继续编辑草稿，按提示中的调用位置和动作名（如 `tool.set`、`http.governed-request`）改绑实际可用的动作，核对参数和凭据，再由 Host 检查后发布。
- 开启 `options.strictUnsupported` 后，遇到上述阻断项会直接拒绝转换。未阻断的草稿仍需核对各分支的运行结果。

## 安全与边界

导入前先移除源文件中的真实凭据。转换器会剥离识别出的凭据字段、含鉴权信息的 URL、原始请求头及不应跨空间沿用的 `connectionRef`。请按 `strippedCredentialPaths` 核对移除的位置，再在目标空间中重新选择连接。

- **完全离线**：`permissions.network = false`，不访问外部网络，不修改原文件，单帧上限 4 MiB。
- **草稿校验**：生成草稿前检查拓扑、出度、可达性与祖先变量引用。最终准入和执行由 Host 决定。
