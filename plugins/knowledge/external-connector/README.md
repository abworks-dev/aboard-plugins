# 外部知识库检索与迁移预览 (`aboard.knowledge.connector.external`)

> **弃用提示（ADR-0011 Phase 4）**：旧在线检索标准化动作 `external.knowledge.dify.retrieve` 与 `external.knowledge.ragflow.retrieve` 已进入退役过渡期（Host 已将旧版 `knowledge_remote.go` / `remote_retrieval.go` 归档）。请迁移至基于 `aboard.knowledge-provider/1` 契约的标准知识库提供方插件：`aboard.knowledge.provider.ragflow`、`aboard.knowledge.provider.dify` 与 `aboard.knowledge.provider.maxkb`。本插件中的离线辅助动作（`prepare-query`、`verify-result`、`convert-dsl`）暂予保留以兼容既有离线工具链。

在当前空间中，通过 Host 查询已授权的原版知识库。Host 保管凭据并发起只读 HTTPS 调用，插件只解析响应。结果按原服务的顺序和分数显示。文档维护、分段、模型和索引配置仍在原服务中完成。

## 支持的服务

| 服务 | Host 调用 | Worker 动作与来源核对 |
| --- | --- | --- |
| [Dify 经典知识库](https://docs.dify.ai/en/api-reference/knowledge-bases/retrieve-chunks-from-a-knowledge-base-test-retrieval) | `POST /v1/datasets/{dataset}/retrieve` | `external.knowledge.dify.retrieve` 读取 `records[].segment` 和分数。以 Host 已授权的请求路径为准，响应若附带数据集标识必须一致。Dify 再转接的外部库若只返回无分段标识的内容，则无法核对来源，予以拒绝。 |
| [RAGFlow 检索](https://ragflow.io/docs/http_api_reference) | `POST /api/v1/retrieval` | `external.knowledge.ragflow.retrieve` 要求成功码为 0，逐项核对 `data.chunks[].dataset_id`，从文档标识、片段标识、文档名、内容和相似度生成结果。 |

两个动作只接收 `datasetId`、`limit`（1 至 10）和 `responseJson`（最多 100000 个 UTF-8 字节且最多 65536 个 Unicode 码点）。输出包括 `datasetId` 和 `hitsJson`。每条结果含 `documentId`、`chunkId`、`title`、`snippet`、`score`。标题和片段分别最多展示 256 与 2048 个码点。没有上游版本证明的片段仅作检索线索，请回到原文核实。

服务明确返回空数组时才展示空结果。数据集冲突、重复片段、缺少标识、错误响应或分数超出 0 到 1 时拒绝整批结果。检查包括超出显示条数的返回项。插件不会将原始响应、上游错误详情或附加元数据写入诊断。

## 保留的离线工具

- **受控查询构建**：严格按已授权的字段白名单构建查询请求，自动拦截未声明字段、密钥字段及跨工作区参数，并生成请求内容摘要。
- **结果来源校验**：对照已绑定的实例、资源与预期版本校验返回结果；已锁定版本的命中标记为可核实引用，无版本标记的命中仅作为待核实线索，自动剔除已撤销来源。
- **知识管道离线预览**：选择 Dify 或 RAGFlow 后，传入包含 `name` 和 `steps` 的简化 JSON。插件输出逐步差异并剥离已识别的凭据字段，不直接导入原生导出文件。步骤默认必选。凡必选步骤需改写、依赖厂商专属能力或不受支持，预览与返回结果均标记 `publishBlocked=true`。显式可选步骤保留差异提示。

## 安全与边界

- **离线独立运行**：插件本身不发起外网请求、不保存凭据，所有外发请求与凭据保管均由本机服务统一受控执行。
