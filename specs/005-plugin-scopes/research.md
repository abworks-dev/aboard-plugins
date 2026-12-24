# 现有插件制品盘点

<a id="t001-inventory"></a>
## T001 · 市场目录与工作流引擎

依据 [005 FR-001／SC-001](spec.md#plugin-scopes)，以 [市场目录](../../market.json) v1、各源码入口及本机独立 ZIP 为输入。索引 SHA-256 为 `0329b53239ac8726820b79c75931b326e893860a9437b69cbc1e7911787e0b28`。市场 8 项的身份、版本、许可、平台、程序摘要及整包摘要已核对。整包与 [GitHub 预发布](https://github.com/abworks-dev/aboard-plugins/releases/tag/plugin-bundle-602ab4a)（源码 `602ab4ab6c3df214361d0fd6a0f6ec262ce3caed`）的公开元数据及 `SHA256SUMS` 一致。盘点日期 2026-12-18，验证平台声明均为 `windows-amd64`。本轮仅静态读取，未解包运行、安装、信任或发布。

| 制品与源码 | SDK，现有贡献／使用前提 | 许可 | 整包 SHA-256 |
| --- | --- | --- | --- |
| `aboard.agent.support` 1.1.0 · [售后答疑](../../agents/support/support.go) | v0.10.0，Eino 角色适配、个人备忘，读取、知识检索与计算按能力另选，模型与工具权限独立 | `LicenseRef-Aboard-Internal`，仅本版已核获准预发布 | `4b0ebf4169a093e15b8c4209e0837040be94b45fb9ea75f232894154c85658f8` |
| `aboard.business.xianyu` 1.1.0 · [商品声明](../../versions/xianyu-1.1/catalog.go) | v0.8.0，业务页面、关系与库存动作，旧报告为 `knowledge` 槽，实际业务贡献由 `aboard.business.v1` 声明，无需专业检索或外部账号 | `LicenseRef-Aboard` | `ffac3890e9b03d43ce15070464022de157189eef166aef274150bbe7b6218656` |
| `aboard.examples.calc` 1.2.0 · [精确算术](../../examples/calc/plugin.go) | v0.2.0，纯计算，由消费方声明工具及流程位置，无 UI 贡献 | [MIT](../../examples/calc/LICENSE) | `1232dcfb8f07a19267badd2424204d9aa464fe90458e0fb88d7dbe521d626fc2` |
| `aboard.examples.glossary` 2.1.0 · [术语检索](../../versions/glossary-model/retrieval.go) | v0.6.0，行首检索、术语记录、知识设置与重置，术语记录不自动成为检索输入 | `LicenseRef-Aboard` | `5eefb629714a9a82eade65f24e06b890a664ff797eb467629fbfeee01c2f2de3` |
| `aboard.examples.outline` 2.0.0 · [列表检索](../../versions/outline-2/retrieval.go) | v0.1.0，列表行首检索、知识设置与重置，复用原 v1 构建模块 | `LicenseRef-Aboard` | `64dabce026db86dba79dfb2cbde77ad38d1a36cdee6f167ea0e464178c73a24a` |
| `aboard.knowledge.passages` 1.0.0 · [段落检索](../../knowledge/passages/retrieval.go) | v0.1.0，按本次输入段落检索、知识设置与重置 | `LicenseRef-Aboard` | `8a3de6540455f80ec7b41dad981e35a3d4e15e9ec2fa97f4c7d6a54829a429de` |
| `aboard.knowledge.sag-wiki` 1.1.0 · [知识库](../../versions/sag-wiki-1.1/wiki.go) | v0.4.0，`aboard.retrieval/2` 与独立 [frontend.json](../../versions/sag-wiki-1.1/cmd/pack/frontend.json)，工作区阅读、索引与设置。索引复用需 Host 明确授权 | `LicenseRef-Aboard` | `0d7ec4743f85c9f3ffd07eb964f3a5374b895939b75dd0575ee405d235ac8613` |
| `aboard.workflow.settlement` 1.1.0 · [订单结算](../../workflows/settlement/settlement.go) | v0.9.0，`compute` 槽、流程计算节点和金额备忘，由工作流或工具入口决定实际可用范围，无下单或付款 | `LicenseRef-Aboard-Internal`，仅本版已核获准预发布 | `38b82236e256e7c1b6bbd68fe785d19549453caabe9cd9701dc3f390972b54fa` |
| `aboard.engine.eino` 1.0.0 · [Eino 引擎](../../workflows/eino/engine.go) | v0.11.0，Go 1.27.3、Eino v0.9.22 与锁定依赖，`flow/1` 完整引擎，计算、检索和模型按流程需要独立配置 | `LicenseRef-Aboard-Internal`，仅本地制品 | `16027a643f7c0bfd20cd6dd981f3c4cea8eee6d215c09f567372d4f56114a9da` |
| `aboard.engine.finite` 1.0.0 · [有限图解释器](../../workflows/finite/engine.go) | v0.11.0，Go 1.27.3，标准库和公开 SDK，同一 `flow/1` 完整引擎，支持人工等待 | `LicenseRef-Aboard-Internal`，仅本地制品 | `ce326cf3ae1422399c536fb2b4f931fad3e1ad24b5b65fead043a11634dfa105` |
| `aboard.engine.finite.auto` 1.0.0 · [受限构建](../../workflows/finite/auto.mod) | v0.12.0，同一 IPC、不同能力契约。用于验证含人工复核流程精确拒绝 | `LicenseRef-Aboard-Internal`，仅本地受限样本 | `853abdb1e610e49d88d57cd46dce380cc3afd76b2386b0e1bc0c4c08d66cf91e` |

八个市场包的 `requires` 都为空，但消费时仍受工作区授权、角色、模型、引擎或资料引用约束。三份引擎样本没有市场记录。所有现有声明均无控制台贡献。兼容适配应按版本和实际声明读取，尤其不可由商品包的旧 `knowledge` 槽或结算包的旧 `compute` 槽直接推断整个模块。旧索引用于发现，目录结果、发布许可、安装核准与执行授权分别处理。遇到同身份同版异摘要，应报制品冲突。未知贡献和范围须留缺项，不按名称猜。新格式校验和接收留给 T002。

复核时在插件仓根目录运行 `python -B scripts/check_inventory.py <已取得的 SHA256SUMS 路径>`。该[只读检查器](../../scripts/check_inventory.py)固定本次预发布清单和三个内部引擎指纹，要求本地制品齐备，检查同名副本、模块声明、SDK 锁、执行映像和元数据。新发行版本须另行核定。[复核结果](../../.data/logs/t001-audited.jsonl)含 11 行。[逐包观察](../../.data/logs/t001-inventory.jsonl)固定来源、协议、SDK、ZIP 位置及哈希。[公开校验清单](../../.data/logs/t001-release-SHA256SUMS)的 SHA-256 为 `7859387c11358a7308f1f51363c38310786b2b59c149fb2233ca58cf98cc495d`。[十二份 SDK 锁检查](../../.data/logs/feedback/contract-d8yj3hro/contract.log)通过。上述日志与本地制品按已有交接规则另取，不随文档发布。