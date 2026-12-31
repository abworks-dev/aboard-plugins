# Distributable Workspace Template Pack (`templates/workspaces/`)

Aboard — The Open-Source, Composable AI Operating System. This catalog contains portable workspace definitions. The catalog grants no permissions and embeds no packages, credentials or workspace data.

## Flagship Templates (`index.json`)

| Template Key | Title | Core Capabilities | File |
| --- | --- | --- | --- |
| `ai-development-space.v1` | AI Development Space（AI 开发空间） | 项目知识库、复盘工作流与应用入口，可选只读 MCP、用量配额、执行追踪和审批 | [`ai-development-space.v1.json`](ai-development-space.v1.json) |
| `crm-sales-pipeline.v1` | CRM 客户与商机跟进空间 | 客户与商机台账声明式应用、大单折扣与合同审批工作流、销售顾问角色、AI 配额与追踪 | [`crm-sales-pipeline.v1.json`](crm-sales-pipeline.v1.json) |
| `project-kanban-ops.v1` | 项目任务看板与周报空间 | 项目与任务看板声明式应用、项目周报汇总编排工作流、项目管理助手角色、AI 配额与追踪 | [`project-kanban-ops.v1.json`](project-kanban-ops.v1.json) |
| `enterprise-rag-ops.v1` | 企业知识库运营与解析质检空间 | 外部知识库提供方、知识运维与质检台账应用、解析后质检与审批编排、AI 配额与追踪 | [`enterprise-rag-ops.v1.json`](enterprise-rag-ops.v1.json) |
| `external-workflow-hub.v1` | 跨平台外部工作流协同与审批空间 | 内置编排内核与可选外部工作流提供方槽位、调度台账应用、人工审批、AI 配额与追踪 | [`external-workflow-hub.v1.json`](external-workflow-hub.v1.json) |

## Files

- `index.json`: Catalog manifest (`aboard.workspace-templates.v1`) recording frozen canonical SHA-256 digests (`contentDigest`), presentation `purpose`, and `entryLabels` for all flagship templates.
- `catalog.go` / `catalog_test.go`: Pure-Go strict schema, DAG dependency, and canonical `contentDigest` validator embedding `*.json`.

## Frozen `contentDigest` Invariant

Each template's `contentDigest` is the lowercase hex SHA-256 of compact UTF-8 JSON serialized in exact struct field order (`key,id,version,title,entries` and `id,label,provider,contract,requires`, omitting empty optional fields). Presentation metadata (`purpose`) lives exclusively in `index.json` so template digests stay byte-identical to Host genesis records.

## Verification

Run the standalone pure-Go validation suite from this directory:

```bash
go test -count=1 ./...
```
