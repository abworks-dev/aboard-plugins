# RAGFlow 知识库引擎提供方

通过标准 `aboard.knowledge-provider/1` 领域契约连接官方或自托管 [RAGFlow](https://ragflow.io/) 知识库服务，在 Aboard 空间内提供数据集浏览、文档管理、切片编辑、混合检索与 PDF 视觉坐标溯源、管道 DSL 脱敏导出，以及隔离式解析视觉面板（`uiApp`）。

## 开始使用

1. 在空间「知识库提供方」中添加 RAGFlow 连接，填写服务地址（例如 `https://ragflow.example.com` 或 `https://ragflow.example.com/api/v1`）。
2. 在受保护密钥字段中填写 `RAGFlow API Key`（由 Host 凭据保险箱加密保管，仅在运行期通过请求头注入）。
3. 本机自托管实例须显式开启 `allowLoopbackHttp`，默认仅允许公网 HTTPS 目标。

## 支持的能力

- 完整实现 16 项 `aboard.knowledge-provider/1` 动作：`describe`、`validate_connection`、`test_connection`、`retrieve`、`list_datasets`、`get_dataset`、`list_documents`、`get_document`、`list_chunks`、`get_ingest_job`、`create_dataset`、`ingest_document`、`trigger_parse`、`update_chunk`、`delete_document`、`export_pipeline_dsl`。
- 声明 `knowledge.hook.pre_ingest`、`knowledge.hook.post_parse` 与 `knowledge.hook.deep_qa` 三类 Host 中介工作流 Hook 槽位。
- 内置 `ui/index.html` 隔离式解析与 PDF 视觉边界框溯源视图（`aboard.isolated-app/1`）。

## 安全与结果边界

- **离线校验**：`describe` 与 `validate_connection` 严格零网络、零副作用。
- **共享出网隔离**：基于 `pluginsdk/knowledgeprovider/egress` DNS 固定拨号，默认拒绝回环、RFC1918 私网、链路本地、云元数据、NAT64 与内部域名，禁用自动重定向与环境代理。
- **引用分级与不确定结果保护**：外部检索命中永不自升为 `host_verified`；远端写操作在超时、断流、重定向、限流或 5xx 等不确定场景下严格返回 `status: "unknown"` 且 `retryable: false`，保留调查线索且不自动重发。
