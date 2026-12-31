# SAG Wiki 本地托管知识引擎提供方

通过标准 `aboard.knowledge-provider/1` 契约与通用 `aboard.managed-runtime/1` 托管本地运行时接入 SAG Wiki 本地检索服务，替代既有硬编码集成。本插件为 Apache-2.0 纯 Go 标准库与锁定公开 SDK 实现，不包含任何外部上游二进制或闭源依赖。

## 托管运行时与安全边界

- **拓扑模式**：`managed_local`（`plugin.meta.json#managedRuntime` 声明 `runtimeId: "sag-wiki"`、五平台固定 SHA-256 制品、`0700` 隔离目录、环境变量清空、仅 `127.0.0.1` 回环绑定、`X-Aboard-Runtime-Token` 每轮令牌、健康探针与停机快照备份规范）。
- **严格回环隔离**：Worker 仅允许访问字面回环地址（`127.0.0.1` 或 `::1`），拒绝所有公网、私网、云元数据与非字面域名目标。
- **零凭据回显**：所有响应与错误摘要均经 `pluginsdk/knowledgeprovider/egress` Route-A 脱敏守卫过滤 `runtimeToken`。
- **隔离阅读视图**：内置纯离线 `ui/index.html` 段落与大纲阅读视图（`aboard.isolated-app/1`）。
