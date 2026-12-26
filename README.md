# Aboard Plugins (`aboard-plugins`)

`aboard-plugins` 是 **Aboard 官方维护的核心能力插件单仓**。所有插件均遵循 `aboard.plugin.v2` 受控进程外架构：Host 持有数据库正式事实、工作区边界、模型网关与安装准入，插件编译为无 CGO 静态原生 Worker（支持 `windows-amd64` 与 `linux-amd64`），仅通过标准输入/输出（`stdin` / `stdout`）按公开契约帧执行受控计算、图调度、文档解析、索引检索与智能体编排。

第三方开发者无需向本仓提交源码即可开发和分发自己的插件——请直接复制 [`templates/plugin-starter/`](templates/plugin-starter/) 在独立 Git 仓库起步，并参考 [`skills/aboard-plugin-author/SKILL.md`](skills/aboard-plugin-author/SKILL.md)。

---

## 官方核心能力插件目录

根目录 [`market.json`](market.json)（`version: 2`）100% 由 [`tools/plugin_ctl.py`](tools/plugin_ctl.py) 从各插件的 `manifest.json`、`plugin.meta.json` 与 `CHANGELOG.md` 自动汇聚生成，并在 CI 中执行零漂移校验：

| 分类 | 插件标识 (`id`) | 版本 | 源码目录 | 能力域 / 契约 | 说明 |
| --- | --- | --- | --- | --- | --- |
| 智能体运行时 | `aboard.agent.runtime.eino-adk` | `1.1.0` | [`plugins/agent/eino-adk`](plugins/agent/eino-adk) | `agent.runtime` · `aboard.agent-runtime/1` | Eino ADK 多轮会话、Host 模型网关调用、受控取消与工作区业务工具运行时 |
| 业务核算 | `aboard.business.desk` | `1.0.0` | [`plugins/business/desk`](plugins/business/desk) | `actions[]` · `aboard.tool/2` | 离线业务工作台页面定义、字段校验、默认参数与确定性费用/利润核算 |
| 知识解析与检索 | `aboard.knowledge.source.txt` | `1.0.0` | [`plugins/knowledge/source-txt`](plugins/knowledge/source-txt) | `knowledge.source` · `aboard.knowledge-runtime/1` | UTF-8 纯文本按空行分段解析与起止行号定位 |
| 知识解析与检索 | `aboard.knowledge.source.pdf` | `1.0.1` | [`plugins/knowledge/source-pdf`](plugins/knowledge/source-pdf) | `knowledge.source` · `aboard.knowledge-runtime/1` | 受控 PDF 分页纯文本、ToUnicode CJK 映射与页码标签提取，自动拦截加密及含 `/JS`/`/JavaScript`/`/OpenAction`/`/Launch`/`/AA` 的文件 |
| 知识解析与检索 | `aboard.knowledge.source.xlsx` | `1.0.0` | [`plugins/knowledge/source-xlsx`](plugins/knowledge/source-xlsx) | `knowledge.source` · `aboard.knowledge-runtime/1` | 受控 OOXML `.xlsx` 工作表、共享字符串、公式缓存值与单元格区间定位 |
| 知识解析与检索 | `aboard.knowledge.source.srt` | `1.0.0` | [`plugins/knowledge/source-srt`](plugins/knowledge/source-srt) | `knowledge.source` · `aboard.knowledge-runtime/1` | SubRip (`.srt`) 字幕时间轴校验与毫秒级字幕片段定位 |
| 知识解析与检索 | `aboard.knowledge.source.vtt` | `1.0.0` | [`plugins/knowledge/source-vtt`](plugins/knowledge/source-vtt) | `knowledge.source` · `aboard.knowledge-runtime/1` | WebVTT (`.vtt`) 字幕解析、样式块过滤与毫秒级 Cue 定位 |
| 知识解析与检索 | `aboard.knowledge.index.attachment` | `1.0.0` | [`plugins/knowledge/index-attachment`](plugins/knowledge/index-attachment) | `knowledge.index` · `aboard.knowledge-runtime/1` | 跨源知识单元可复现词项索引构建器（支持 `terms-v1` 与保留坐标的 `index-v1`） |
| 知识解析与检索 | `aboard.knowledge.retrieval.terms` | `1.0.0` | [`plugins/knowledge/retrieval-terms`](plugins/knowledge/retrieval-terms) | `knowledge.retrieval` · `aboard.knowledge-runtime/1` | 中日韩单字切分（配合短语精确区间匹配）与拉丁词项检索器，严格执行授权可见源过滤与快照摘要绑定 |
| 知识解析与检索 | `aboard.knowledge.index.semantic` | `1.0.0` | [`plugins/knowledge/semantic-index`](plugins/knowledge/semantic-index) | `knowledge.index` · `aboard.knowledge-runtime/1` | 轻量离线 128 维 FNV-64a 特征哈希与内置 9 类业务同义词近似向量索引构建器（零神经网络模型依赖） |
| 知识解析与检索 | `aboard.knowledge.retrieval.semantic` | `1.0.0` | [`plugins/knowledge/semantic-retrieval`](plugins/knowledge/semantic-retrieval) | `knowledge.retrieval` · `aboard.knowledge-runtime/1` | 轻量离线哈希向量与词项混合检索器（零神经网络模型依赖，同义词召回限于内置 9 类常见业务词簇） |
| 知识解析与检索 | `aboard.knowledge.embedding.gateway` | `1.0.0` | [`plugins/knowledge/embedding-gateway`](plugins/knowledge/embedding-gateway) | `knowledge.embedding` · `aboard.knowledge-runtime/1` | 模型驱动知识向量插件，配合 Host 外部真实 Embedding 模型执行分批打包、维度校验与混合检索评分（无直连外网/零密钥接触） |
| 知识解析与检索 | `aboard.knowledge.connector.external` | `1.0.0` | [`plugins/knowledge/external-connector`](plugins/knowledge/external-connector) | `actions[]` · `aboard.tool/2` | 外部知识库最小化查询、来源版本一致性校验、引用分级与 Dify / RAGFlow 离线迁移工具 |
| 工作流集成 | `aboard.workflow.adapter.n8n` | `1.0.0` | [`plugins/workflow/n8n-adapter`](plugins/workflow/n8n-adapter) | `actions[]` · `aboard.tool/2` | n8n 外部工作流受控适配、发布校验与只读执行状态查询 |
| 工作流集成 | `aboard.workflow.converter.dsl` | `1.0.0` | [`plugins/workflow/dsl-converter`](plugins/workflow/dsl-converter) | `actions[]` · `aboard.tool/2` | Dify / Coze / n8n / Langflow 外部工作流离线转换、凭据剥离与工作区模板三方合并 |
| 外发通知渠道 | `aboard.notify.webhook` | `1.0.0` | [`plugins/notification/webhook`](plugins/notification/webhook) | `notification.channel` · `aboard.notification-channel/1` (`both`) | 通用 HTTP/HTTPS JSON Webhook，支持自定义方法/请求头、HMAC-SHA256 签名、`Idempotency-Key` 与 C-07 `unknown` 语义 |
| 外发通知渠道 | `aboard.notify.wechat-clawbot` | `1.0.0` | [`plugins/notification/wechat-clawbot`](plugins/notification/wechat-clawbot) | `notification.channel` · `aboard.notification-channel/1` (`both`) | 微信官方 ClawBot（腾讯 iLink 协议），支持扫码绑定（`qr_init`/`qr_status`）、4000 字符安全分片/截断与 C-07 `unknown` 语义 |
| 外发通知渠道 | `aboard.notify.qqbot` | `1.0.0` | [`plugins/notification/qqbot`](plugins/notification/qqbot) | `notification.channel` · `aboard.notification-channel/1` (`both`) | QQ 机器人开放平台，支持 OAuth 令牌自动续期、QQ 群/C2C/频道外发、文本/Markdown 与配额限流映射 |
| 外发通知渠道 | `aboard.notify.feishu` | `1.0.0` | [`plugins/notification/feishu`](plugins/notification/feishu) | `notification.channel` · `aboard.notification-channel/1` (`both`) | 飞书 / Lark 通知渠道，同时支持自定义群机器人 Webhook（含 HMAC-SHA256 签名）与开放平台应用消息双模式 |
| 外发通知渠道 | `aboard.notify.email` | `1.0.0` | [`plugins/notification/email`](plugins/notification/email) | `notification.channel` · `aboard.notification-channel/1` (`both`) | 纯 Go 标准库 SMTP 邮件渠道（零 CGO/零外部依赖），支持 STARTTLS/隐式 TLS、PLAIN/LOGIN、MIME UTF-8 模板与防头注入 |

---

## 官方插件套装 (`packs/`)

`packs/*.pack.json` 采用纯清单声明模型（类似 VS Code `extensionPack` + Modrinth 可选项 + Debian 虚拟能力槽位），**绝不在 `market.json` 内嵌任何二进制字节**；套装汇总至根目录 [`market.json`](market.json) 的 `packs` 字段，安装后每个子插件仍保持 100% 独立的原子包生命周期与独立卸载边界：

| 套装标识 (`id`) | 名称 | 分类 | 能力槽位（推荐 / 可选） | 描述符 |
| --- | --- | --- | --- | --- |
| `aboard.pack.knowledge-local` | 本地文档知识库标准套装 | `knowledge-capability` | `source`（推荐多选：TXT/PDF/XLSX，可选：SRT/VTT）→ `index`（推荐）→ `retrieval`（推荐） | [`packs/knowledge-local.pack.json`](packs/knowledge-local.pack.json) |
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
├── plugins/                  # 唯一官方核心插件源码树 (plugins/<domain>/<slug>，共 20 个)
│   ├── agent/eino-adk/
│   ├── business/desk/
│   ├── workflow/{n8n-adapter,dsl-converter}/
│   ├── knowledge/{source-*,index-attachment,retrieval-terms,external-connector,embedding-gateway,semantic-*}/
│   └── notification/{webhook,wechat-clawbot,qqbot,feishu,email}/
├── release/                  # 不可变发布账本、Ed25519 分离签名与根公钥说明
│   ├── plugins.json          # (id, version, platform) -> releaseTag + SHA-256 (+ 可选 yanked 熔断)
│   ├── plugins.json.sig      # Ed25519 域分离签名（含单调 sequence 防回滚）
│   ├── root-keys.json        # 官方信任根公钥清单
│   └── KEYS.md               # 根公钥指纹、离线验签与轮换策略
├── templates/plugin-starter/ # 第三方独立插件作者起步模板
├── skills/                   # AI Agent 辅助开发插件的标准化技能说明
└── tools/
    ├── plugin_ctl.py         # 统一静态守卫、许可/漏洞审计、增量 CI 检测、离线复建与索引同步 CLI
    └── ledgersign/           # 零外部依赖 Go 标准库 Ed25519 账本签名与验签工具
```

---

## 快速构建与验证

环境要求：**Go 1.27+**（`CGO_ENABLED=0`）与 **Python 3.11+**。

```bash
# 1. 运行全部静态、README 卫生、许可、Ed25519 签名与零漂移守卫
python -B tools/plugin_ctl.py check --require-ledger
python -B tools/plugin_ctl.py verify-ledger

# 2. 运行第三方依赖许可防传染审计（阻断 GPL/AGPL/LGPL/SSPL/BSL）并生成 SPDX 2.3 SBOM
python -B tools/plugin_ctl.py audit-licenses --sbom-out .data/logs/sbom.spdx.json

# 3. 运行 govulncheck 可达符号漏洞扫描（需已安装 govulncheck）
python -B tools/plugin_ctl.py audit-vuln --all

# 4. 运行工具链自身单元测试、ledgersign 测试与第三方起步模板脱离仓库自检
python -B -m unittest tools/test_plugin_ctl.py -v
python -B tools/plugin_ctl.py test-template

# 5. 双隔离缓存离线可复现构建单个插件（同时产出 windows-amd64 与 linux-amd64 并执行真进程握手探针）
python -B tools/plugin_ctl.py build --plugin agent/eino-adk --out .data/logs/build-eino

# 6. 全量构建 20 个插件 × 双平台（40 个安装包）并运行 7 包知识链路端到端矩阵探针
python -B tools/plugin_ctl.py build --all --out .data/logs/release-v2

# 7. 从 plugins/*/* 与 packs/*.pack.json 重新汇聚生成 market.json
python -B tools/plugin_ctl.py sync-market

# 8. 零网络校验本地归档并导出可独立分发的离线插件套装目录（可选追加 --include-optional）
python -B tools/plugin_ctl.py export-offline-pack \
  --pack aboard.pack.knowledge-local \
  --platform windows-amd64 \
  --archives-dir .data/logs/release-v2 \
  --out .data/logs/offline-knowledge-local
```

---

## 版本演进与不可变发布原则

1. **`{id}@{version}` 不可变**：任何已写入 [`release/plugins.json`](release/plugins.json) 并发布到 GitHub Release 的 `(id, version, platform)` 严禁覆盖重打；修改代码或更新 SDK 后必须递增插件 `version` 并在插件 `CHANGELOG.md` 记录变更。
2. **插件版本独立于仓库 Tag**：基线首发使用 `v2.0.0`；后续单个插件升版只需以 `<plugin-id>-v<semver>`（例如 `aboard.knowledge.source.pdf-v1.0.1`）独立打 Tag 发布该插件的双平台归档，未改动的其余插件无需重新打包上传。
3. **端到端摘要准入**：GitHub Release 仅作为不可变字节分发通道，Aboard Host 安装前按独立的 `(id, version, platform)` 固定字节长度与整包 SHA-256 严格核验，且安装到本机后必须经目标工作区显式绑定启用方可生效。

---

## 开源许可与商标

- 本仓库源码与官方插件安装包基于 [Apache License 2.0](LICENSE) 许可发布；
- 必需的上游归属声明与全部编译期第三方 Go 模块许可清单见 [NOTICE](NOTICE) 与 [THIRD_PARTY_NOTICES.txt](THIRD_PARTY_NOTICES.txt)，正式 Release 发行时随 `.zip` 与 `SHA256SUMS` 一并附带分发；
- 品牌名称与官方 `aboard.*` 命名空间边界见 [TRADEMARKS.md](TRADEMARKS.md)；第三方独立插件通过公开 `pluginsdk/v2` 与跨进程协议接入，可自由选择任意开源或闭源商业许可。
