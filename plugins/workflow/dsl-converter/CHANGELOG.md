# Changelog

## [1.0.0] - 2026-12-25

- 首次发布工作流 DSL 离线转换与模板三方合并参考插件 `aboard.workflow.converter.dsl@1.0.0`（`plugins/workflow/dsl-converter`，许可证 `Apache-2.0`）。
- 实现 2 个 `aboard.tool/2` 工作区动作：`workflow.dsl.convert-preview`（Dify/Coze/n8n/Langflow 离线节点 `mapped`/`rewritten`/`unsupported` 分类、凭据与 Webhook 密钥剥离及必需不支持节点发布阻断）和 `template.merge.preview`（确定性 `base`/`local`/`upstream` 三方合并、冲突明示及凭据/授权/工作区标识/运行态字段剔除）。
- 仅依赖 Go `1.27.2` 标准库与锁定 `pluginsdk/v2@v2.4.0`（零第三方依赖、零直接网络），支持 `windows-amd64` 与 `linux-amd64` 离线可复现构建。
