# 离线词项与外部重排网关插件 (`aboard.knowledge.rerank.gateway`)

面向 `aboard.knowledge-runtime/1` 的 `knowledge.rerank` 原生知识槽重排插件（Apache-2.0 洁净室实现，仅依赖 Go 标准库与锁定 `pluginsdk/knowledge`、`pluginsdk/knowledgeprovider/egress`）。

## 能力特性

- **默认零联网离线重排**：未配置外部网关时，零网络调用执行确定性 BM25（`k1=1.2, b=0.75`）+ CJK/拉丁词元 + 精确短语匹配 + 标题路径加权 + 初始分融合重排。
- **可选外部 Rerank API 网关**：按需通过 `ABOARD_RERANK_ENDPOINT`（可选 `ABOARD_RERANK_API_KEY`、`ABOARD_RERANK_MODEL`、`ABOARD_RERANK_ALLOW_LOOPBACK`）调用兼容 Cohere/Jina/vLLM 格式的外部重排服务。
- **强安全守卫**：外部调用统一经锁定 `pluginsdk/knowledgeprovider/egress` 执行 HTTPS/显式回环校验、DNS 解析 IP 固定防重绑定、私网与云元数据地址阻断、禁用重定向、有界响应读取与 Route-A 密钥零回显清洗。
- **严格不变量**：仅返回唯一、未越界且有限分数的 `(candidateIndex, score, rationale)`，绝不改写候选文本、来源坐标或版本。

## 协议与构建

- 能力域：`knowledge.rerank`（契约 `aboard.knowledge-runtime/1`，操作 `operation: "rerank"`）。
- 构建要求：`CGO_ENABLED=0`、`GOPROXY=off`，仅使用 `sdk/sdk-locks.json` 锁定的 `knowledge` 与 `knowledge-provider` SDK。
