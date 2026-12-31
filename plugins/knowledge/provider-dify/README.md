# Dify 双域知识库与工作流提供方

单包同时声明 `knowledge.provider`（`aboard.knowledge-provider/1`）与 `workflow.provider`（`aboard.workflow-provider/1`）双能力域的官方标杆提供方，用于连接 [Dify](https://docs.dify.ai/) 知识库与工作流应用。两个能力域在空间内可独立启停，并强制使用互不互通的独立凭据槽位。

## 双域架构与凭据隔离

- **单进程按协议头分派**：进程启动时读取首个 `hello` 帧中的 `protocol` 字段，将 `aboard.knowledge-provider/1` 请求路由至 Dify Knowledge 提供方，将 `aboard.workflow-provider/1` 请求路由至 Dify Workflow 提供方，未知协议一律失败关闭。
- **能力域凭据分槽**：
  - `knowledge.provider` 仅读取 `datasetApiKey`（Dify Knowledge Dataset API Key），拒绝借用工作流密钥。
  - `workflow.provider` 仅读取 `workflowApiKey`（Dify Workflow App API Key），拒绝借用知识库密钥。

## 支持的能力

- **知识库域（16 项标准动作）**：支持离线校验、连通测试、数据集目录与创建、文档列表与文本入库、重索引触发与作业轮询、分段查询与编辑、文档删除、混合检索以及管道 DSL 脱敏导出，并声明 `pre_ingest`、`post_parse`、`deep_qa` 工作流 Hook 槽位。
- **工作流域（标准外部工作流动作）**：支持离线校验、连通测试、工作流概览、输入表单自动转换、同步与 SSE 流式进度执行、运行历史查询与任务停止。

## 安全与结果边界

- 默认仅允许公网 HTTPS 且路径以 `/v1` 结尾的 Dify 端点，本机自托管或合成测试须显式开启 `allowLoopbackHttp`。
- 远端写操作与工作流派发在 5xx、超时、断流、限流或畸形响应下严格返回 `status: "unknown"` 且 `retryable: false`，绝不盲目重发。
