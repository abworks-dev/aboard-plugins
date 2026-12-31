# MaxKB 知识库引擎提供方

通过标准 `aboard.knowledge-provider/1` 领域契约，以 Clean-Room 方式通过公开 HTTP REST API 连接自托管 [MaxKB](https://github.com/1Panel-dev/MaxKB) 知识库服务。本插件全部采用 Apache-2.0 许可的纯 Go 标准库与锁定公开 SDK 实现，零 GPL-3.0 代码复制或链接。

## 开始使用

1. 在空间「知识库提供方」中添加 MaxKB 连接，填写服务地址（例如 `https://maxkb.example.com` 或 `https://maxkb.example.com/api`）。
2. 在受保护密钥字段中填写 `MaxKB API Key`（由 Host 凭据保险箱加密保管，仅在运行期通过 `Authorization` 请求头发送；默认使用原生 `raw` 格式，如经反代网关可选 `bearer`）。
3. 本机自托管实例须显式开启 `allowLoopbackHttp`，默认仅允许公网 HTTPS 目标。

## 支持的能力

- 实现 `aboard.knowledge-provider/1` 完整只读与检索能力集：`describe`、`validate_connection`、`test_connection`、`list_datasets`、`get_dataset`、`list_documents`、`get_document`、`list_chunks`、`retrieve`。
- 支持 MaxKB `hit_test` 混合检索模式（`embedding` / `keywords` / `blend`）与最低相似度阈值配置。
- 内置纯离线隔离视图 `ui/index.html`（`aboard.isolated-app/1`）。

## 安全与结果边界

- **Clean-Room 许可证隔离**：仅通过外部 HTTP API 与用户自托管 MaxKB 实例通信，不打包、不复制、不静态链接上游 GPL-3.0 源码。
- **离线校验**：`describe` 与 `validate_connection` 严格零网络、零副作用。
- **出网与凭据边界**：复用 `pluginsdk/knowledgeprovider/egress` DNS 固定拨号防御 SSRF 与 DNS Rebinding；所有响应与错误摘要均经过 Route-A 凭据脱敏。
- **引用分级**：外部 MaxKB 检索命中永不自升为 `host_verified`，无完整版本与内容摘要证明的片段保持 `unverified_clue`。
