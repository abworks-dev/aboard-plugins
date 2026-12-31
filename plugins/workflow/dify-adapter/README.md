# Dify 外部工作流适配器

使用已发布的 [Dify 工作流应用](https://docs.dify.ai/en/api-reference/guides/workflow) 在 Aboard 空间内完成连接校验、输入表单渲染、工作流执行、历史查询与任务停止。原流程的编辑、发布、凭据配置和暂停后的人工表单处理仍在 Dify 端完成。本插件不修改应用定义，也不导入工作流。

## 开始使用

在空间「外部工作流服务」中添加 Dify 连接：

1. 填写以 `/v1` 结尾的 Dify 应用 API 地址（云端默认为 `https://api.dify.ai/v1`）。
2. 在受保护的密钥字段中填写该应用的 API Key（仅由 Host 凭据保险箱保管，运行期按次注入）。
3. 先执行离线校验与连通性测试，确认目标应用的 `mode` 为 `workflow`。

## 支持的能力

- **服务描述与离线校验**：声明单应用拓扑模式、连接配置表单与受保护密钥字段；离线校验地址格式、`/v1` 路径后缀、安全地址边界与密钥完整性，不发起任何网络请求。
- **连通性测试与应用概览**：调用 `GET /info` 核验目标应用可达且模式为 `workflow`，拒绝非工作流模式应用。
- **输入表单自动转换**：调用 `GET /parameters` 读取 `user_input_form`，自动将 `text-input`、`paragraph`、`number`、`select` 等 Dify 表单项转换为标准输入表单与控件提示。
- **同步与流式运行**：调用 `POST /workflows/run`（指定版本时为 `POST /workflows/{versionPin}/run`），支持阻塞响应与 SSE 流式实时进度推送，返回标准化状态、结构化输出、节点事件摘要与步数/Token/耗时指标。
- **执行查询与历史分页**：调用 `GET /workflows/run/{runId}` 与 `GET /workflows/logs`，提供不透明游标分页、关键词与用户筛选，并将时间戳统一为 RFC3339 格式。
- **任务停止**：调用 `POST /workflows/tasks/{taskId}/stop` 请求停止活动任务，仅在 Dify 明确确认 `result: "success"` 时标记为已取消。

## 安全与结果边界

- **共享出网隔离**：默认仅允许指向可公网路由地址的 HTTPS 端点，通过 DNS 固定拨号拦截私网、本地链路、CGNAT、NAT64、保留网段及内部域名，禁用自动重定向、长连接复用与环境代理；本地自托管或合成测试须显式开启 `allowLoopbackHttp`。
- **凭据脱敏**：API Key 仅用于 `Authorization: Bearer` 请求头；响应正文、事件帧与错误摘要均经过递归脱敏与密钥回显阻断，不回传 `form_token` 或敏感字段。
- **不确定结果保护**：派发或停止请求发生网络超时、断流、重定向、限流、5xx、标识冲突或畸形结果时，严格返回 `unknown` 且不可盲目重试，保留已观测的运行标识、任务标识与调查线索供核查。
