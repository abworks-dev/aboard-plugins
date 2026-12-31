# Changelog

## [1.0.0] - 2026-12-30

- 首发单包双域 Dify 提供方，同时声明 `knowledge.provider`（`aboard.knowledge-provider/1`）与 `workflow.provider`（`aboard.workflow-provider/1`）并按首个握手帧协议字段安全分派。
- 实现 Dify Knowledge API 全部 16 项标准动作与 Dify Workflow API 同步/流式运行、表单转换、历史查询和任务停止。
- 强制分离 `datasetApiKey` 与 `workflowApiKey` 密钥槽位，全面接入共享 SSRF/回环出网围栏、密钥回显阻断与不确定结果保护。
