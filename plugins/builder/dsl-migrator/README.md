# 确定性 DSL 与 Schema 迁移构建引擎 (`aboard.builder.dsl-migrator`)

完全离线、零 Token 消耗的控制台级空间构建引擎插件（`aboard.workspace-builder/1`），面向 `migrate`（迁移）与 `decompose`（拆解）场景，通过纯规则解析外部工作流与结构定义并直接生成可审阅的证据规格与候选空间蓝图。

## 核心能力 (`v1.1.0`)

与 `aboard.workflow.converter.dsl` 共享 `pluginsdk/workflowprovider/dsl` 基础库（YAML/JSON 子集解析、递归凭据与 URL 鉴权剥离、`workflow/2` 草稿类型与静态拓扑校验），确保跨插件解析与脱敏行为单一事实一致：

- **多格式确定性解析（`study`）**：
  - **Dify 工作流（YAML / JSON）**：提取输入变量、检索/模型/分支/迭代/工具/人工审批节点与流转步骤，识别不支持的高危代码节点并按需阻断。
  - **n8n 工作流（JSON）**：提取触发器、执行步骤、等待/审批节点与高危命令节点，递归剥离 `credentials` / `apiKey` / `token` 等敏感凭据字段。
  - **OpenAPI / Swagger（JSON / YAML）**：提取对象 Schema 作为业务实体、接口资源路径作为业务操作页面与流程，并将认证方案标注为由 Aboard 底座能力替代。
  - **SQL DDL**：解析 `CREATE TABLE` 表结构、字段类型、枚举/状态约束及外键关系，将认证与会话类基础表标注为由 Aboard 底座替代。
  - **证据完整性保证**：产出的每条实体、页面、流程与能力均附带至少一条 `tier: "seen"` 的实测证据引用。
- **候选蓝图合成（`synthesize`）**：
  - 结合宿主只读目录快照，将 `ReverseSpecIR/1` 映射为 `blueprint/1` 候选蓝图。Dify 和 n8n 的步骤摘要不含完整连线与条件，仅作为待核对项。需要迁移流程时，请使用[工作流转换器](../../workflow/dsl-converter/README.md)处理完整导出文件。
- **覆盖率核验（`verify`）**：
  - 对照 `ReverseSpecIR/1` 确定性核验蓝图对每个实体、界面、流程与能力的覆盖度，输出 `builder-verify/1` 核验报告与具体补充建议。

## 安全与边界

- **零外网、零模型密钥**：声明 `permissions.network = false` 与 `modelBroker = "none"`，仅通过宿主受控 `source.list` / `source.read` 句柄读取已脱敏来源。
- **凭据自动剥离**：解析阶段自动剔除内嵌密钥与认证字段，不在 `ReverseSpecIR/1`、摘要或蓝图草稿中回显原始凭据。
