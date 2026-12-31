# ComfyUI 生成式工作流适配器 (`aboard.workflow.adapter.comfyui`)

连接本地或反向代理部署的 ComfyUI 服务，将 API 格式的 ComfyUI 节点图模板与远端节点定义内省结合，在空间内提供标准化的参数表单、任务队列提交、状态查询、中断取消、脱敏媒体产出清单以及离线隔离式队列与作品画廊面板。

## 能力声明与边界

| 属性 | 值 |
| --- | --- |
| 插件标识 | `aboard.workflow.adapter.comfyui` |
| 当前版本 | `1.0.0` |
| 开源许可 | `Apache-2.0` |
| 网络访问声明 | `true`（仅向校验通过的 ComfyUI 服务地址发起受控出站请求） |
| 托管存储权限 | 无（反代访问令牌由宿主加密保管并按次注入） |
| 隔离界面入口 | `ui/index.html`（≤ 64 KiB，零外部依赖，实时展示队列与生成媒体产出） |

## 连接配置

- **`baseUrl`**（必填）：ComfyUI 服务地址，例如本地服务 `http://127.0.0.1:8188` 或 HTTPS 反代地址 `https://comfy.example.com`。
- **`allowLoopbackHttp`**（可选，默认关闭）：连接本机 `127.0.0.1` 或 `::1` 明文 HTTP 实例时必须显式开启。
- **`workflowTemplatesJson`**（必填）：声明命名 ComfyUI API 格式工作流模板及可调参数绑定的 JSON 数组。离线校验将严格检查节点图结构、连线引用完整性及参数绑定目标，防止畸形节点图或越界注入。
- **`authToken`**（密钥，可选）：若 ComfyUI 部署在需要 Bearer 鉴权的反向代理之后，可由宿主安全注入此令牌。

## 支持的操作

- **离线配置与节点图校验**：离线验证服务地址安全策略、模板 JSON 结构、节点引用关系及绑定字段合法性。
- **动态参数表单内省**：结合模板暴露参数与 `GET /object_info` 节点定义，自动生成提示词文本框、随机种子与步数整数控件、宽高参数以及采样器与基础模型下拉选项。
- **队列提交、状态查询与任务取消**：
  - 将校验后的用户输入注入节点图副本并提交 `POST /prompt`，支持异步入队与有界同步轮询。
  - 查询 `GET /history/{prompt_id}` 与 `GET /queue` 归一化任务状态，将生成的图像、视频与音频输出规范为不含本机文件系统路径或凭据的 `media_ref` 媒体产出。
  - 合并 `GET /queue` 与 `GET /history` 返回带不透明游标分页的运行历史。
  - 支持对排队任务执行 `POST /queue` 删除或对运行中任务执行 `POST /interrupt` 中断，派发结果不确定时保留为未知状态且不盲目重试。
- **隔离式队列与作品画廊界面**：监听主题同步与工作流运行事件，实时汇总队列计数、任务状态列表与媒体产出详情。

## 离线构建与校验

```bash
python -B tools/plugin_ctl.py build --plugin workflow/comfyui-adapter --platform windows-amd64 --out .data/logs/comfyui-adapter-check
```
