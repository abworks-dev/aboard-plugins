# Aboard Plugins

**Aboard — The Open-Source, Composable AI Operating System.**
开源、可组合的 AI 操作系统。

我们希望人们把应用、知识和工具组合成不同的空间，从个人学习、生活规划到团队协作。这个仓库交付插件源码、可复用模板和独立作者示例。Host 负责空间中的数据、准入与执行授权，Workbench 提供交互界面。

## 从 AI Development Space 开始

将[空间模板](templates/workspaces/ai-development-space.v1.json)交给兼容的 Host 预览即可创建 AI 开发空间。模板不包含密钥、已有项目或预授权。内置复盘工作流依赖项目知识库，应用入口、只读 MCP、AI 配额、追踪和审批可分别裁剪。应用入口启用后可另行添加应用，导入不会自动写入记录。

## 当前交付范围

- [市场目录](market.json)登记 36 个插件和 6 个套装。五个平台合计 180 个安装包目标。正式分发前仍须核实每一份归档的版本、字节摘要、签名覆盖与 Host 准入。
- [SDK 锁](sdk/sdk-locks.json)固定各公开构建输入。官方 Worker 使用 `aboard.plugin.v2` 与标准输入输出协议。
- [空间目录](templates/workspaces/index.json)提供五份 v1 空间模板定义（AI 开发空间、CRM 客户与商机跟进空间、项目任务看板与周报空间、企业知识库运营与解析质检空间、外部工作流平台联动与治理中心空间）。导入模板不会自动安装或启用插件。
- 两个空间构建器通过 `aboard.workspace-builder/1` 产生待审查的蓝图。使用构建器、采纳蓝图和批准执行是独立操作。

第三方作者可复制[插件起步模板](templates/plugin-starter/README.md)，在自己的仓库开发与分发。详细约定见[作者指南](skills/aboard-plugin-author/SKILL.md)和[工程手册](docs/development.md)。

---

## 官方核心能力插件目录

根目录 [`market.json`](market.json)（`version: 2`）100% 由 [`tools/plugin_ctl.py`](tools/plugin_ctl.py) 从各插件的 `manifest.json`、`plugin.meta.json` 与 `CHANGELOG.md` 自动汇聚生成，并在 CI 中执行零漂移校验：

| 分类 | 插件标识 (`id`) | 版本 | 源码目录 | 能力域 / 契约 | 说明 |
| --- | --- | --- | --- | --- | --- |
| 智能体运行时 | `aboard.agent.runtime.eino-adk` | `1.2.1` | [`plugins/agent/eino-adk`](plugins/agent/eino-adk) | `agent.runtime` · `aboard.agent-runtime/1` | Eino ADK 多轮会话、模型增量流式输出、外部 MCP 工具动态挂载、Host 模型网关调用与受控取消运行时 |
| 空间构建器 | `aboard.builder.dsl-migrator` | `1.1.0` | [`plugins/builder/dsl-migrator`](plugins/builder/dsl-migrator) | `workspace.builder` · `aboard.workspace-builder/1` | 离线拆解 DSL 和结构定义，共享解析、凭据剥离与草稿校验库，生成可审查的迁移蓝图 |
| 空间构建器 | `aboard.builder.mcp-reverse` | `1.0.0` | [`plugins/builder/mcp-reverse`](plugins/builder/mcp-reverse) | `workspace.builder` · `aboard.workspace-builder/1` | 按明确范围使用只读 MCP 工具整理证据，生成候选空间蓝图 |
| 业务计算 | `aboard.compute.rollup` | `1.0.0` | [`plugins/business/compute-rollup`](plugins/business/compute-rollup) | `actions[]` · `aboard.tool/2` | 对关联明细表执行精确十进制汇总并通过乐观并发重试安全回写主表数值字段 |
| 知识解析与检索 | `aboard.knowledge.source.txt` | `1.0.1` | [`plugins/knowledge/source-txt`](plugins/knowledge/source-txt) | `knowledge.source` · `aboard.knowledge-runtime/1` | UTF-8 纯文本按空行分段解析与起止行号定位 |
| 知识解析与检索 | `aboard.knowledge.source.pdf` | `1.0.2` | [`plugins/knowledge/source-pdf`](plugins/knowledge/source-pdf) | `knowledge.source` · `aboard.knowledge-runtime/1` | 受控 PDF 分页纯文本、ToUnicode CJK 映射与页码标签提取，自动拦截加密及含 `/JS`/`/JavaScript`/`/OpenAction`/`/Launch`/`/AA` 的文件 |
| 知识解析与检索 | `aboard.knowledge.source.xlsx` | `1.0.1` | [`plugins/knowledge/source-xlsx`](plugins/knowledge/source-xlsx) | `knowledge.source` · `aboard.knowledge-runtime/1` | 受控 OOXML `.xlsx` 工作表、共享字符串、公式缓存值与单元格区间定位 |
| 知识解析与检索 | `aboard.knowledge.source.srt` | `1.0.1` | [`plugins/knowledge/source-srt`](plugins/knowledge/source-srt) | `knowledge.source` · `aboard.knowledge-runtime/1` | SubRip (`.srt`) 字幕时间轴校验与毫秒级字幕片段定位 |
| 知识解析与检索 | `aboard.knowledge.source.vtt` | `1.0.1` | [`plugins/knowledge/source-vtt`](plugins/knowledge/source-vtt) | `knowledge.source` · `aboard.knowledge-runtime/1` | WebVTT (`.vtt`) 字幕解析、样式块过滤与毫秒级 Cue 定位 |
| 知识解析与检索 | `aboard.knowledge.index.attachment` | `1.0.1` | [`plugins/knowledge/index-attachment`](plugins/knowledge/index-attachment) | `knowledge.index` · `aboard.knowledge-runtime/1` | 跨源知识单元可复现词项索引构建器（支持 `terms-v1` 与保留坐标的 `index-v1`） |
| 知识解析与检索 | `aboard.knowledge.retrieval.terms` | `1.0.1` | [`plugins/knowledge/retrieval-terms`](plugins/knowledge/retrieval-terms) | `knowledge.retrieval` · `aboard.knowledge-runtime/1` | 中日韩单字切分（配合短语精确区间匹配）与拉丁词项检索器，严格执行授权可见源过滤与快照摘要绑定 |
| 知识解析与检索 | `aboard.knowledge.embedding.gateway` | `1.0.1` | [`plugins/knowledge/embedding-gateway`](plugins/knowledge/embedding-gateway) | `knowledge.embedding` · `aboard.knowledge-runtime/1` | 模型驱动知识向量插件，配合 Host 外部真实 Embedding 模型执行分批打包、维度校验与混合检索评分（无直连外网/零密钥接触） |
| 知识解析与检索 | `aboard.knowledge.connector.external` | `1.0.1` | [`plugins/knowledge/external-connector`](plugins/knowledge/external-connector) | `actions[]` · `aboard.tool/2` | 适配 Host 只读请求的 Dify、RAGFlow 知识库结果，提供查询字段检查、来源版本核对与简化管道离线预览 |
| 知识解析与检索 | `aboard.knowledge.adapter.sag-wiki` | `1.0.0` | [`plugins/knowledge/sag-wiki-adapter`](plugins/knowledge/sag-wiki-adapter) | `actions[]` · `aboard.tool/2` | 为选中的资料生成 SAG 1.0.5 快速检索计划。原版服务和独立目录由 Host 管理 |
| 知识解析与检索 | `aboard.knowledge.provider.ragflow` | `1.0.0` | [`plugins/knowledge/provider-ragflow`](plugins/knowledge/provider-ragflow) | `knowledge.provider` · `aboard.knowledge-provider/1` (+ `uiApp`) | RAGFlow 标准知识库引擎提供方，支持 16 项目录/检索/受控写与 DSL 脱敏导出、PDF 视觉坐标溯源及隔离式解析视图 |
| 知识解析与检索 | `aboard.knowledge.provider.dify` | `1.0.0` | [`plugins/knowledge/provider-dify`](plugins/knowledge/provider-dify) | `knowledge.provider` · `aboard.knowledge-provider/1` + `workflow.provider` · `aboard.workflow-provider/1` | 单包双域 Dify 知识库与工作流提供方，支持空间内按域独立启停及密钥分槽隔离 |
| 知识解析与检索 | `aboard.knowledge.provider.maxkb` | `1.0.0` | [`plugins/knowledge/provider-maxkb`](plugins/knowledge/provider-maxkb) | `knowledge.provider` · `aboard.knowledge-provider/1` (+ `uiApp`) | 自托管 MaxKB 知识库引擎提供方，提供数据集目录浏览、文档与段落检索、混合命中测试及隔离式检索视图 |
| 知识解析与检索 | `aboard.knowledge.provider.qdrant-local` | `1.0.0` | [`plugins/knowledge/provider-qdrant-local`](plugins/knowledge/provider-qdrant-local) | `knowledge.provider` · `aboard.knowledge-provider/1` (`managed-runtime/1`) | 本地托管 Qdrant 向量知识库引擎提供方（127.0.0.1 回环令牌隔离），验证 Host 零引擎特化扩展能力 |
| 知识解析与检索 | `aboard.knowledge.provider.sag-wiki` | `1.0.0` | [`plugins/knowledge/provider-sag-wiki`](plugins/knowledge/provider-sag-wiki) | `knowledge.provider` · `aboard.knowledge-provider/1` (+ `uiApp`, `managed-runtime/1`) | 本地托管 SAG Wiki 检索服务提供方（127.0.0.1 回环令牌隔离），内置离线段落与大纲阅读视图 |
| 知识解析与检索 | `aboard.knowledge.chunker.semantic` | `1.0.0` | [`plugins/knowledge/chunker-semantic`](plugins/knowledge/chunker-semantic) | `knowledge.chunker` · `aboard.knowledge-runtime/1` | 纯离线知识分块插件，支持递归滑动窗口、Markdown 标题层级与父子分块策略并返回精确 UTF-8 字节区间 |
| 知识解析与检索 | `aboard.knowledge.rerank.gateway` | `1.0.0` | [`plugins/knowledge/rerank-gateway`](plugins/knowledge/rerank-gateway) | `knowledge.rerank` · `aboard.knowledge-runtime/1` | 本地 BM25+短语+标题混合重排与受控外部 Rerank API 网关（SSRF/零密钥回显保护，绝不改写源坐标） |
| 知识解析与检索 | `aboard.knowledge.index.wiki-tree` | `1.0.0` | [`plugins/knowledge/index-wiki-tree`](plugins/knowledge/index-wiki-tree) | `knowledge.index` · `aboard.knowledge-runtime/1` (+ `uiApp`) | 纯离线非分块派生索引插件，构建 `wiki-v1`/`tree-v1`/`graph-v1` 大纲视图与 `host_verified` 精确字节锚点 |
| 工作流集成 | `aboard.workflow.adapter.comfyui` | `1.0.0` | [`plugins/workflow/comfyui-adapter`](plugins/workflow/comfyui-adapter) | `workflow.provider` · `aboard.workflow-provider/1` (+ `uiApp`) | 连接 ComfyUI 服务，支持节点图模板校验、参数内省、队列提交/取消与队列画廊面板 |
| 工作流集成 | `aboard.workflow.adapter.coze` | `1.0.0` | [`plugins/workflow/coze-adapter`](plugins/workflow/coze-adapter) | `workflow.provider` · `aboard.workflow-provider/1` | 连接 Coze 开放平台或 Coze Studio，支持目录发现、参数表单转换、流式执行与人工中断恢复 |
| 工作流集成 | `aboard.workflow.adapter.dify` | `2.0.0` | [`plugins/workflow/dify-adapter`](plugins/workflow/dify-adapter) | `workflow.provider` · `aboard.workflow-provider/1` | 连接已发布的 Dify 工作流应用，支持表单自动转换、流式进度推送、历史查询与任务停止 |
| 工作流集成 | `aboard.workflow.adapter.n8n` | `2.0.0` | [`plugins/workflow/n8n-adapter`](plugins/workflow/n8n-adapter) | `workflow.provider` · `aboard.workflow-provider/1` | 浏览 n8n 工作流与执行历史，安全发起 Webhook 触发、查询脱敏结果并取消活动执行 |
| 工作流集成 | `aboard.workflow.converter.dsl` | `1.2.0` | [`plugins/workflow/dsl-converter`](plugins/workflow/dsl-converter) | `actions[]` · `aboard.tool/2` | 真实 Dify（JSON/YAML）与 n8n 导出工作流离线转换器（共享解析与草稿校验库、扇出并发折叠与凭据剥离）及空间模板三方合并 |
| 外发通知渠道 | `aboard.notify.webhook` | `1.0.1` | [`plugins/notification/webhook`](plugins/notification/webhook) | `notification.channel` · `aboard.notification-channel/1` (`both`) | 通用 HTTP/HTTPS JSON Webhook，支持自定义方法/请求头、HMAC-SHA256 签名、`Idempotency-Key` 与 C-07 `unknown` 语义 |
| 外发通知渠道 | `aboard.notify.wechat-clawbot` | `1.0.1` | [`plugins/notification/wechat-clawbot`](plugins/notification/wechat-clawbot) | `notification.channel` · `aboard.notification-channel/1` (`both`) | 微信官方 ClawBot（腾讯 iLink 协议），支持扫码绑定（`qr_init`/`qr_status`）、4000 字符安全分片/截断与 C-07 `unknown` 语义 |
| 外发通知渠道 | `aboard.notify.qqbot` | `1.0.1` | [`plugins/notification/qqbot`](plugins/notification/qqbot) | `notification.channel` · `aboard.notification-channel/1` (`both`) | QQ 机器人开放平台，支持 OAuth 令牌自动续期、QQ 群/C2C/频道外发、文本/Markdown 与配额限流映射 |
| 外发通知渠道 | `aboard.notify.feishu` | `1.0.1` | [`plugins/notification/feishu`](plugins/notification/feishu) | `notification.channel` · `aboard.notification-channel/1` (`both`) | 飞书 / Lark 通知渠道，同时支持自定义群机器人 Webhook（含 HMAC-SHA256 签名）与开放平台应用消息双模式 |
| 外发通知渠道 | `aboard.notify.email` | `1.0.1` | [`plugins/notification/email`](plugins/notification/email) | `notification.channel` · `aboard.notification-channel/1` (`both`) | 纯 Go 标准库 SMTP 邮件渠道（零 CGO/零外部依赖），支持 STARTTLS/隐式 TLS、PLAIN/LOGIN、MIME UTF-8 模板与防头注入 |
| 外发通知渠道 | `aboard.notify.dingtalk` | `1.0.0` | [`plugins/notification/dingtalk`](plugins/notification/dingtalk) | `notification.channel` · `aboard.notification-channel/1` (`both`) | 钉钉自定义群机器人渠道，支持访问令牌加密隔离、可选时间戳 HMAC-SHA256 加签、Markdown/纯文本模板与 SSRF 拦截 |
| 外发通知渠道 | `aboard.notify.wecom` | `1.0.0` | [`plugins/notification/wecom`](plugins/notification/wecom) | `notification.channel` · `aboard.notification-channel/1` (`both`) | 企业微信群机器人渠道，支持密钥加密隔离、带级别徽章 Markdown/纯文本模板、安全链接过滤与 SSRF 拦截 |
| 外发通知渠道 | `aboard.notify.telegram` | `1.0.0` | [`plugins/notification/telegram`](plugins/notification/telegram) | `notification.channel` · `aboard.notification-channel/1` (`both`) | Telegram 机器人渠道，支持 Bot Token 加密隔离与零令牌错误脱敏、会话/话题线程投递、安全 HTML 转义与自建 HTTPS 网关 |
| 外发通知渠道 | `aboard.notify.bark` | `1.0.0` | [`plugins/notification/bark`](plugins/notification/bark) | `notification.channel` · `aboard.notification-channel/1` (`both`) | Bark iOS 推送渠道，支持设备密钥加密隔离、官方/自建 HTTPS 服务器、分组/提示音配置与严重级别自动映射时效性通知 |

---

## 官方插件套装 (`packs/`)

`packs/*.pack.json` 采用纯清单声明模型（类似 VS Code `extensionPack` + Modrinth 可选项 + Debian 虚拟能力槽位），**绝不在 `market.json` 内嵌任何二进制字节**；套装汇总至根目录 [`market.json`](market.json) 的 `packs` 字段，安装后每个子插件仍保持 100% 独立的原子包生命周期与独立卸载边界：

| 套装标识 (`id`) | 名称 | 分类 | 能力槽位（推荐 / 可选） | 描述符 |
| --- | --- | --- | --- | --- |
| `aboard.pack.knowledge-local` | 本地文档知识库标准套装 | `knowledge-capability` | `source`（推荐多选：TXT/PDF/XLSX，可选：SRT/VTT）→ `index`（推荐）→ `retrieval`（推荐） | [`packs/knowledge-local.pack.json`](packs/knowledge-local.pack.json) |
| `aboard.pack.knowledge-providers` | 外部知识库引擎与双域联动套装 | `knowledge-capability` | `providers`（推荐多选：RAGFlow / Dify 双域 / MaxKB 提供方） | [`packs/knowledge-providers.pack.json`](packs/knowledge-providers.pack.json) |
| `aboard.pack.workflow-adapters` | 外部工作流平台适配器套装 | `workflow-integration` | `providers`（推荐多选：Dify / n8n / Coze / ComfyUI 外部工作流提供方） | [`packs/workflow-adapters.pack.json`](packs/workflow-adapters.pack.json) |
| `aboard.pack.workflow-ecosystem-starters` | 工作流生态联动起步套装 | `workflow-integration` | `providers`（推荐：n8n / Dify / Coze / ComfyUI）· `builder` / `knowledge` / `notification`（可选） | [`packs/workflow-ecosystem-starters.pack.json`](packs/workflow-ecosystem-starters.pack.json) |
| `aboard.pack.agent-workflow-suite` | 智能体核心运行时套装 | `agent-runtime` | `agent-runtime`（推荐，工作流编排内核已内置于 Host `workflow/2`） | [`packs/agent-workflow-suite.pack.json`](packs/agent-workflow-suite.pack.json) |
| `aboard.pack.notification-channels` | 官方外发通知渠道套装 | `notification-channel` | `general-channels`（推荐：Webhook/Email）· `im-channels`（可选：飞书/微信 ClawBot/QQ 机器人） | [`packs/notification-channels.pack.json`](packs/notification-channels.pack.json) |

---

## 仓库目录结构

```text
aboard-plugins/
├── LICENSE / NOTICE          # Apache-2.0 开源许可与上游 Apache-2.0 NOTICE 声明
├── THIRD_PARTY_NOTICES.txt   # 全部编译入包的第三方 Go 模块与 Go 标准库完整许可清单
├── TRADEMARKS.md             # Aboard 商标与官方 `aboard.*` 命名空间使用政策
├── market.json               # 自动生成的市场目录索引 (version: 2，含 items 与 packs)
├── packs/                    # 声明式纯清单官方插件套装描述符 (*.pack.json)
├── sdk/                      # 按 SHA-256 锁定的公开 Host SDK 导出包与 sdk-locks.json
├── plugins/                  # 唯一官方核心插件源码树 (plugins/<domain>/<slug>，共 36 个)
│   ├── agent/eino-adk/
│   ├── builder/{dsl-migrator,mcp-reverse}/
│   ├── business/compute-rollup/
│   ├── workflow/{comfyui-adapter,coze-adapter,dify-adapter,n8n-adapter,dsl-converter}/
│   ├── knowledge/{source-*,index-attachment,retrieval-terms,external-connector,sag-wiki-adapter,embedding-gateway,provider-ragflow,provider-dify,provider-maxkb}/
│   └── notification/{webhook,wechat-clawbot,qqbot,feishu,email,dingtalk,wecom,telegram,bark}/
├── release/                  # 不可变发布账本、Ed25519 分离签名与根公钥说明
│   ├── plugins.json          # (id, version, platform) -> releaseTag + SHA-256 (+ 可选 yanked 熔断)
│   ├── plugins.json.sig      # Ed25519 域分离签名（含单调 sequence 防回滚）
│   ├── root-keys.json        # 官方信任根公钥清单
│   └── KEYS.md               # 根公钥指纹、离线验签与轮换策略
├── templates/
│   ├── plugin-starter/       # 第三方独立插件作者起步模板
│   └── workspaces/           # AI 开发空间、CRM 与项目看板模板
├── skills/                   # AI Agent 辅助开发插件的标准化技能说明
└── tools/
    ├── plugin_ctl.py         # 统一静态守卫、许可/漏洞审计、增量 CI 检测、离线复建与索引同步 CLI
    └── ledgersign/           # 零外部依赖 Go 标准库 Ed25519 账本签名与验签工具
```

---

## 快速构建与验证

### 安装前离线检查

用 Python 3.11 或以上版本运行 [静态检查工具](tools/inspect_plugin_permissions.py)，传入待检查的 ZIP 和从独立可信渠道取得的完整小写 SHA-256。此工具不安装、不运行 Worker、不访问网络。

```sh
python -B tools/inspect_plugin_permissions.py <plugin.zip> --sha256 <expected-sha256>
```

输出按清单区分网络、存储、界面动作、宿主代理方法和潜在副作用。未知风险保留为 unknown 或 null。直接网络权限关闭时仍可能通过 Host 访问外部服务。退出码 0 只表示通过离线结构检查，不能作为签名、行为安全或执行授权的证明。错误码 2 表示输入被拒绝。安装时仍须由 Host 重新验证归档、来源和权限。

当前市场列出升版后的源码候选。签名验证只证明现有账本有效。新版本完成登记和签名之前，`check --require-ledger` 预期失败，不能据此分发新制品。发布还需逐个比对构建归档与签名条目的摘要和大小，禁止覆盖旧版。

五平台构建需要 **Go 1.27.5** 官方完整工具链（含源码，`CGO_ENABLED=0`）与 **Python 3.11+**。先准备好本机模块缓存，或用 `--module-proxy` 指定离线的 Go 下载缓存目录。

两个 macOS 目标均由 Go 链接器生成无身份的 ad hoc 开发签名。Intel 目标使用[临时链接器及代码页检查](docs/development.md#macos-adhoc)。本机验证涵盖结构和每个代码页的 SHA-256。Apple 信任、公证、原生运行和正式发行账本签名各自独立验收。

```bash
# 1. 运行静态、独立性、README 卫生、套装与市场零漂移守卫，以及 Ed25519 账本签名校验
#    - check：校验静态规范、market.json 零漂移，以及当前 release/plugins.json.sig 签名有效性
#    - check --require-ledger：额外强制要求 release/plugins.json 完整覆盖全部 31 个插件 × 5 平台（155 个活跃制品）且无活跃版本被 yanked
#    - verify-ledger：零网络独立验证 release/plugins.json 的 Ed25519 分离签名与防回滚 sequence
python -B tools/plugin_ctl.py check
python -B tools/plugin_ctl.py check --require-ledger
python -B tools/plugin_ctl.py verify-ledger

# 2. 运行第三方依赖许可防传染审计（阻断 GPL/AGPL/LGPL/SSPL/BSL）并生成 SPDX 2.3 SBOM
python -B tools/plugin_ctl.py audit-licenses --sbom-out .data/logs/sbom.spdx.json

# 3. 运行 govulncheck 可达符号漏洞扫描（需已安装 govulncheck）
python -B tools/plugin_ctl.py audit-vuln --all

# 4. 运行工具链自身单元测试、ledgersign 测试与第三方起步模板脱离仓库自检
python -B -m unittest tools.test_plugin_ctl tools.test_sdk_delivery tools.test_release_candidate tools.test_darwin_adhoc -v
python -B tools/plugin_ctl.py test-template

# 单缓存离线准备尚未登记的候选，目录名每次须唯一。随后核对实物与签名账本。
python -B tools/release_candidate.py prepare --dir .data/logs/first-candidate
python -B tools/release_candidate.py verify --dir .data/logs/first-candidate

# 5. 双隔离缓存离线可复现构建单个插件（产出 windows-amd64 / linux-amd64 / linux-arm64 / darwin-arm64 / darwin-amd64 五平台归档并执行本机真进程握手探针）
python -B tools/plugin_ctl.py build --plugin agent/eino-adk --out .data/logs/build-eino

# 6. 全量构建 31 个插件 × 五平台（155 个安装包）并运行 7 包知识链路端到端矩阵探针
python -B tools/plugin_ctl.py build --all --out .data/logs/release-5plat
python -B tools/release_candidate.py verify --dir .data/logs/release-5plat

# 7. 从 plugins/*/* 与 packs/*.pack.json 重新汇聚生成 market.json
python -B tools/plugin_ctl.py sync-market

# 8. 已经正式登记并签名的归档可按套装导出。未获覆盖的源码候选会被拒绝。
python -B tools/plugin_ctl.py export-offline-pack \
  --pack aboard.pack.knowledge-local \
  --platform windows-amd64 \
  --archives-dir .data/logs/release-5plat \
  --out .data/logs/offline-knowledge-local
```

---

## 版本演进与不可变发布原则

1. **`{id}@{version}` 不可变**：任何已写入 [`release/plugins.json`](release/plugins.json) 并发布到 GitHub Release 的 `(id, version, platform)` 严禁覆盖重打；修改代码或更新 SDK 后必须递增插件 `version` 并在插件 `CHANGELOG.md` 记录变更。
2. **插件版本独立于仓库 Tag**：基线首发使用 `v2.0.0`；后续单个插件升版只需以 `<plugin-id>-v<semver>`（例如 `aboard.knowledge.source.pdf-v1.0.1`）独立打 Tag 发布该插件的五平台归档，未改动的其余插件无需重新打包上传；如需批量补齐跨平台或新版本制品，可在 GitHub Actions 触发 [`sign-and-release.yml`](.github/workflows/sign-and-release.yml) 的 `sync-all-5-platforms` 模式一键复建、增量追加账本、Ed25519 签名并上传缺失制品。
3. **端到端摘要准入**：GitHub Release 仅作为不可变字节分发通道，Aboard Host 安装前按独立的 `(id, version, platform)` 固定字节长度与整包 SHA-256 严格核验，且安装到本机后必须经目标空间显式绑定启用方可生效。

---

## 开源许可与商标

- 本仓库源码与官方插件安装包基于 [Apache License 2.0](LICENSE) 许可发布；
- 必需的上游归属声明与全部编译期第三方 Go 模块许可清单见 [NOTICE](NOTICE) 与 [THIRD_PARTY_NOTICES.txt](THIRD_PARTY_NOTICES.txt)，正式 Release 发行时随 `.zip` 与 `SHA256SUMS` 一并附带分发；
- 品牌名称与官方 `aboard.*` 命名空间边界见 [TRADEMARKS.md](TRADEMARKS.md)；第三方独立插件通过公开 `pluginsdk/v2` 与跨进程协议接入，可自由选择任意开源或闭源商业许可。
