# 通用 MCP 逆向与洁净室复刻引擎 (`aboard.builder.mcp-reverse`)

控制台级通用逆向与洁净室复刻空间构建引擎（`aboard.workspace-builder/1`），面向 `reverse`、`decompose`、`migrate`、`refactor` 与 `replicate` 场景。插件本身声明 `permissions.network = false`，所有来源读取、只读 MCP 探测与模型调用均严格经由宿主受控 `host_call` 代理完成。

## 预设 Profile 与零代码扩展 (`v1.0.0`)

- **`rea-cleanroom`**：面向前端包与接口协议分析，按白名单调用只读探针（`inspect_bundle`、`trace_protocol`、`list_routes`、`extract_schema`），默认洁净室行为级拆解。
- **`craft-anything-cleanroom`**：面向网页与界面交互洁净室复刻，按白名单调用只读探针（`study_dom`、`inspect_layout`、`extract_flows`、`capture_tokens`），并在 `verify` 阶段支持可选 `check_parity` 覆盖核验。
- **`generic-mcp-probe`**：支持通过 `customProbeTools` 逗号列表声明未来任意 MCP 逆向服务的只读探针工具白名单，无需修改 Go 代码。

## 安全护栏

- **零直连外网、零原始密钥**：声明 `permissions.network = false`，永不持有模型 API Key 或 MCP 连接器凭据。
- **只读探针白名单与写工具拦截**：在参数校验、环境探测与运行期调用三处均严格拦截写入、删除、命令执行等非只读工具名。
- **洁净室默认与深度模式双门禁**：默认开启 `cleanRoomOnly = true`；启用 `allowDeepMode = true` 须显式关闭 `cleanRoomOnly` 且获得宿主 `deepModeAuthorized = true` 授权，否则失败关闭。
