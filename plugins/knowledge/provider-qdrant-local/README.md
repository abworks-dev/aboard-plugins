# Qdrant 本地托管向量知识引擎提供方

通过标准 `aboard.knowledge-provider/1` 契约与通用 `aboard.managed-runtime/1` 托管本地运行时接入开源 [Qdrant](https://github.com/qdrant/qdrant) 本地向量检索引擎。本插件采用 Apache-2.0 许可的纯 Go 标准库与锁定公开 SDK 实现，不包含上游引擎二进制，验证 Aboard Host 零引擎特化扩展能力。

## 托管运行时与安全边界

- **拓扑模式**：`managed_local`（`plugin.meta.json#managedRuntime` 声明 `runtimeId: "qdrant-local"`、五平台固定 SHA-256 制品、`0700` 私有隔离目录、环境变量清空、仅 `127.0.0.1` 回环绑定、`api-key` 每轮令牌、`QDRANT__TELEMETRY_DISABLED=true` 与停机快照备份规范）。
- **严格回环隔离**：Worker 仅允许访问字面回环地址（`127.0.0.1` 或 `::1`），拒绝公网、私网、云元数据与非字面域名。
- **零凭据回显**：所有响应与错误摘要均经 `pluginsdk/knowledgeprovider/egress` Route-A 脱敏过滤 `runtimeToken`。
