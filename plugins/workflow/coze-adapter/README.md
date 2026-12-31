# Coze 工作流适配器 (`aboard.workflow.adapter.coze`)

连接 Coze 开放平台（`https://api.coze.cn` / `https://api.coze.com`）或自托管 Coze Studio 服务，在空间内统一浏览远端工作流、自动生成输入参数表单、发起同步/异步/流式执行、追踪运行历史并恢复人工确认中断。

## 能力声明与边界

| 属性 | 值 |
| --- | --- |
| 插件标识 | `aboard.workflow.adapter.coze` |
| 当前版本 | `1.0.0` |
| 开源许可 | `Apache-2.0` |
| 网络访问声明 | `true`（仅向校验通过的 Coze 服务地址发起受控出站请求） |
| 托管存储权限 | 无（所有访问令牌由宿主安全保管并按次注入） |

## 连接配置

在空间中配置 Coze 连接时，提供以下非敏感配置项与访问令牌：

- **`baseUrl`**（必填）：Coze API 或自托管 Coze Studio 地址，例如 `https://api.coze.cn` 或 `https://api.coze.com`。
- **`spaceId`**（可选）：Coze 空间 ID，用于通过远端接口拉取工作流列表。
- **`configuredWorkflowsJson`**（可选）：当个人访问令牌（PAT）未开通目录枚举权限时，可在此声明预设工作流清单（JSON 数组，包含 `workflowId`、`name`、`description` 与可选 `parameters`）作为回退目录。
- **`allowLoopbackHttp`**（可选，默认关闭）：仅在连接本机回环自托管 Coze Studio 时显式启用。
- **`apiToken`**（密钥，必填）：Coze 个人访问令牌（PAT），由宿主加密保管并仅用于 `Authorization: Bearer` 鉴权，绝不写入配置、错误摘要或事件流。

## 支持的操作

- **离线配置校验与连通测试**：离线检查地址合法性、内网拦截规则、预设清单结构与密钥存在性；在线只读探测工作流或空间列表接口验证令牌可用性。
- **工作流目录与参数内省**：读取远端工作流列表（支持游标分页与关键字筛选）及单个工作流详情，并将 Coze 输入参数定义转换为标准表单 Schema。
- **多模式执行与中断恢复**：
  - 同步执行（`sync`）：调用 `POST /v1/workflow/run`（`is_async: false`），解析输出、Token 用量与调试链接。
  - 异步执行（`async`）：调用 `POST /v1/workflow/run`（`is_async: true`），返回运行标识供后续回查。
  - 流式执行（`stream`）：调用 `POST /v1/workflow/stream_run`，逐帧解析 `Message`、`Interrupt`、`Error` 与 `Done` 事件；遇到人工交互节点时返回待输入状态与结构化确认表单。
  - 人工中断恢复：调用 `POST /v1/workflow/stream_resume` 提交 `event_id`、`resume_data` 与 `interrupt_type`，支持连续多轮中断恢复。
- **运行历史与状态查询**：按运行标识查询 `GET /v1/workflows/{workflow_id}/run_histories/{execute_id}` 并拉取规范化的运行历史列表。
- **安全与不确定状态保护**：出站请求禁止私网、内部域名、重定向与环境代理；对响应与错误递归脱敏；派发后遇到网络断流、超时、限流、5xx 或畸形响应时一律保留为未知状态且不自动重发。

## 离线构建与校验

```bash
python -B tools/plugin_ctl.py build --plugin workflow/coze-adapter --platform windows-amd64 --out .data/logs/coze-adapter-check
```
