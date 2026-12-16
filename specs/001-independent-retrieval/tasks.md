# 独立检索交付

- [x] T001 [US1] 按版本与指纹接收 Host SDK，检查独立模块和依赖。负责人为父会话，依据 SC-001。
- [x] T002 [US1] 从无相邻仓输入离线构建、测试、验证制品及 CI 定义。依赖 T001，负责人为父会话，依据 SC-001。
- [x] T003 [US2] 交接独立包，核对固定宿主上的真实检索、工作流和拒绝分支。依赖 T002 和 Host 014，负责人为父会话，依据 SC-002。

- [x] T004 [US3] 交付相同身份的 2.0.0 并复核两版行为。依赖 T003，父会话按 SC-003 验证。

- [x] T005 [US4] 交付独立段落检索包，核对 SDK 依赖、离线复建、实际选用和旧版证据。依赖 T001 及 Host 014、Workbench 011 的管理入口，父会话按 SC-004 验证。

- [x] T006 [US5] 交付知识库应用包并核验锁定输入、独立复建、设置与命中、工作台选用及卸载。依赖 Host 014 的 SDK 与 Workbench 011 受信组件，父会话按 SC-005 验证。

- [x] T007 [US6] 交付独立布局及可交换的词项索引，验证离线复建、换词复用、升级、回退和冷开。依赖 T006 和 Host 014 的 SDK，父会话按 SC-006 验证。

- [x] T008 [US7] 用锁定 SDK 交付两版术语检索插件并做独立复建。依赖 Host 014 公开 SDK，父会话按 SC-007 验证。

- [x] T010 [US9] 交付独立的闲鱼商品管理插件及复建结果。依赖 Host SDK，父会话按 SC-009 验证。

- [x] T011 [US10] 复建并移交商品动作包 1.1.0。依赖锁定 SDK v0.8.0，父会话按 SC-010 验证。

<a id="business-automation"></a>
## T011 业务动作与库存联动

父会话在本机工作树核验[八版 SDK](../../.data/logs/feedback/contract-wei753z3/contract.log)。[自动化锁](../../automation.lock.json)对应 v0.8.0。按[独立复建记录](../../.data/logs/automation/build.log)，[商品包 1.1.0](../../delivery/xianyu/1.1.0/aboard.business.xianyu-1.1.0-windows-amd64.zip) SHA-256 为 `ffac3890e9b03d43ce15070464022de157189eef166aef274150bbe7b6218656`，库存、状态和概览声明用例通过，无相邻仓复建一致。[旧版复建](../../.data/logs/automation/reproduce.log)与原 1.0.0 一致。已按摘要交给 Host 的隔离试验，接收结论由其原任务记录。日志与制品仅本机可取，未发布。

<a id="plugin-business"></a>
无提交基线。按[业务锁](../../business.lock.json)接收公开 SDK v0.7.0。首次[运行探测](../../.data/logs/goods/build.log)缺失空标题，补齐规范输入后 `python -B scripts/build_business.py --verify-clean` [独立复建](../../.data/logs/goods/clean.log)及[七版锁与快速回归](../../.data/logs/goods/fast.log)通过。Windows amd64 产物 `delivery/xianyu/1.0.0/aboard.business.xianyu-1.0.0-windows-amd64.zip` SHA-256 为 `1f19bbd3f41f6e16a68eb1d73710c8c8d83db4a25c40b4c3d0119f45f47631b5`。本机产物和证据另行取回，接收与联测由对应仓记录，未发布。

- [x] T009 [US8] 交付两个可独立复建的多字段布局和迁移示例。依赖 T008 和 Host SDK，父会话按 SC-008 验证。

<a id="plugin-model"></a>
无提交基线，按[模型锁](../../models.lock.json)接收 v0.6.0。六份 SDK 锁检查及 `python -B scripts/build_models.py --initialize-sums --verify-clean` [独立复建](../../.data/logs/plugin-model/build.log)通过。`delivery/glossary-model` 的 2.0.0、2.1.0 包 SHA-256 依次为 `c81f581ff9d5751ecbc8f23ec9cb462e0a0544438998054d334d34ca71a27a67` 和 `5eefb629714a9a82eade65f24e06b890a664ff797eb467629fbfeee01c2f2de3`。Host 接收和联验由原职责记录，未发布。

<a id="plugin-space"></a>
无提交基线，按[锁](../../extensions.lock.json)接收 v0.5.0。在 Windows amd64 用 `python -B scripts/verify.py contract` 校验五版锁，`python -B scripts/build_glossary.py --initialize-sums --verify-clean` 通过[干净目录复建、协议拒绝及 UTF-8 范围验证](../../.data/logs/plugin-space/build.log)。复验不再指定初始化参数。`delivery/glossary` 下 1.0.0 和 1.1.0 的整包 SHA-256 分别为 `dd7d64939d59a902d8ba3a10fec58767e6e9ca7988e567a478d95d51bcbf8a6e` 和 `b6c09785c26e43df99b79267d4608f3298f310cdc1280f35a253d5e5ab7caf91`。本机交接，Host 接收与工作台联验分别记录。

## 验证记录

<a id="combination-91"></a>
**2026-12-16 · T006、T007 组合消费复核**

父会话按[第 91 批授权](../../docs/authorization.md#combination-91)核对 1.0.0、1.1.0 与[七包清单](../../delivery/combination-91/SHA256SUMS)。[原件比对](../../.data/logs/combo91/collect.log)和[SDK 锁检查](../../.data/logs/feedback/contract-195tuf3t/contract.log)通过。未重新打包。[9101 组合回执](../../../aboard-workbench/.data/logs/combo91/9101/warm.json)中，检索配置第 2 版使用原包，第 3 版换新版，第 4 版回退。三次核算引用同一任务资料第 1 版正文的「单价」。[冷查](../../../aboard-host/.data/logs/combo91/9101.log)核对两区原件与读取隔离。本机证据不代表发布。

<a id="knowledge-frontend-88"></a>
**2026-12-16 · T007 独立布局与任务索引，父会话实施**

- 按 [SC-006](spec.md#knowledge-frontend) 交付 Windows amd64 [SAG Wiki 知识库 1.1.0](../../delivery/sag-wiki-1.1.0/aboard.knowledge.sag-wiki-1.1.0-windows-amd64.zip) 和[校验文件](../../delivery/sag-wiki-1.1.0/aboard.knowledge.sag-wiki-1.1.0-windows-amd64.zip.sha256)。`aboard.knowledge.sag-wiki` 整包 SHA-256 `0d7ec4743f85c9f3ffd07eb964f3a5374b895939b75dd0575ee405d235ac8613`。除清单和检索程序外，包内另有[布局资源](../../versions/sag-wiki-1.1/cmd/pack/frontend.json)，选择检索首页、分栏和工具顺序。只能组合工作台已支持的组件。
- [版本锁](../../frontend.lock.json) 指向 Host `tools/export_plugin_sdk.py --frontend` 的 v0.4.0，SHA-256 `0d17faa0d876fc2c97281449806d379f00dd93fba24ad35a39db65570e392f24`。[六组检查](../../.data/logs/feedback/all-l8zbhjk7/results.jsonl)、[独立离线复建与进程验证](../../.data/logs/wiki88/build.log)通过，ZIP 及校验文件逐字节相同。[索引测试](../../versions/sag-wiki-1.1/index_test.go)对比三种匹配方式下的即时与复用结果，拒绝损坏和输入漂移。[旧版复建](../../.data/logs/wiki88/v1.log)保持 T006 原摘要。
- [Host 014 T017](../../../aboard-host/specs/014-unified-workspace/tasks.md#knowledge-frontend-88) 与 [Workbench 011 WB213](../../../aboard-workbench/specs/011-unified-workspace/tasks.md#knowledge-frontend-88) 在同一 dev.73 上核对升级、重建、冷开换词复用、清理及回退。索引由 Host 按任务加密保存，插件仅交换本次索引字节。包、校验文件和实测日志限本机取回，未对日用环境核准或发布。

<a id="knowledge-bundle-87"></a>
**2026-12-16 · T006 知识库整包，父会话实施**

- 按 [SC-005](spec.md#knowledge-bundle) 交付 Windows amd64 [SAG Wiki 知识库 1.0.0](../../delivery/sag-wiki-1.0.0/aboard.knowledge.sag-wiki-1.0.0-windows-amd64.zip)，包 `aboard.knowledge.sag-wiki`，提供方 `sag.wiki.v1`，整包 SHA-256 `9138609055f595b13b6dc8ab8d7a2600dee4babb7a21e1cf5731bf8f00a77b6c`。[校验文件](../../delivery/sag-wiki-1.0.0/aboard.knowledge.sag-wiki-1.0.0-windows-amd64.zip.sha256)和 ZIP 保存在本机忽略目录，交付时一同取回。核准依据为经审阅的源码、来源与整包指纹。
- [版本锁](../../knowledge.lock.json)对应 Host `tools/export_plugin_sdk.py --knowledge` 导出的 v0.3.0，SHA-256 `5ec9f6b87b40705ccd470ebd5067ec4a949ef018ca35422aabe890874b79d254`。[六组检查](../../.data/logs/feedback/all-9m8aoiuq/results.jsonl)和[独立复建](../../.data/logs/wiki87/build.log)通过。无相邻仓的临时目录产出相同 ZIP 与校验文件。验证三种匹配方式、检索范围、跨段差异、UTF-8 位置、取消、空命中和超限拒绝。
- [Host 014 实测](../../../aboard-host/.data/logs/wiki87/8702.log)与[工作台 011 回执](../../../aboard-workbench/.data/logs/wiki87/8702/warm.json)核对 dev.67 安装及按区启用，直接检索和研读使用同一包、同一原版。停用并卸载后[冷查](../../../aboard-workbench/.data/logs/wiki87/8702/cold-audit.json)无业务写入。此版本用同包声明选择受信组件，按请求建立临时索引。未在日用安装启用，未发布。

- 2026-12-16 T005，父会话核对第 85、86 批消费结果。沿用下列 1.0.0 原包及摘要，未重新构建。Host 014 与 Workbench 011 各自任务页的 `workspace-replacement-86` 记录 8604 独立安装。甲区从内置短语、词项排名换到段落检索，同一任务和发布版本核对原文位置、实际包与冷开记录。乙区保留原实现。此处只交接消费结果，停用、卸载仍见第 81 批。

- 2026-12-15 T005，原 A [只读候选](../../.data/logs/abc22-a.txt)由父会话复核并集成。[本仓及干净目录复建](../../.data/logs/passages81-compile.log)通过，SDK v0.1.0，8 项顶层用例，含协议拒绝与原词位置的进程验证另计。[段落检索包](../../delivery/passages-1.0.0/aboard.knowledge.passages-1.0.0-windows-amd64.zip) `aboard.knowledge.passages` 1.0.0，提供方 `sag.passage.v1`，整包 SHA-256 `8a3de6540455f80ec7b41dad981e35a3d4e15e9ec2fa97f4c7d6a54829a429de`。首次合成安装确认返回 409，保留失败，未补派。Host 修正临时副本收尾后，以同一制品在 `ui-t023-3437992910` 通过 SC-004。管理中心确认安装及本区启用，独立检索 `78fa18a5-afde-4040-accf-ff2e054c2406` 与第 4 版流程 `99570934-6495-482a-8373-d35719ad81f8` 均核对本包摘要及 DOCX 原版，停用并卸载后冷读原结果。三端证据分别由 Host 014、Workbench 011 第 81 批保管。此包按次处理授权输入，未提供持久索引或完整 SAG2，不涉及线上发布。

- 2026-12-15 T004，[第二版构建](../../.data/logs/lifecycle-build.log) 在临时副本运行原测试、数字列表及真实通信检查，两次制包一致。[2.0.0](../../dist-v2/aboard.examples.outline-2.0.0-windows-amd64.zip) 摘要 `64dabce026db86dba79dfb2cbde77ad38d1a36cdee6f167ea0e464178c73a24a`，下方 1.0.0 原件指纹不变。Host 014 T012 在相同数字列表输入上对照两个实际版本，工作台 011 WB208 记录操作。CI 增加第二版构建，未推送或触发远端流水线。

本机日志保存在本仓被忽略的诊断目录。以下为 2026-12-14 父会话在 Windows amd64 的工程验证。

- T001 由 Host `tools/export_plugin_sdk.py` 提供 SDK `v0.1.0`，模块及版本见[接收锁](../../sdk.lock.json)。[固定导出物](../../deps/pluginsdk-v0.1.0.zip) 的 SHA-256 为 `ea40c624af0166df949235958e16fefca40cf95d9402950bb181a798a0ad4da1`，与 Host 两次输出一致。
- T002 [独立构建](../../.data/logs/recheck.log) 和[干净副本验证](../../.data/logs/verified-clean.log)通过。Go 1.27.3，原文位置、标题、正文、空命中、错误协议、SDK 篡改与相邻路径替换均已检查。[制品](../../dist/aboard.examples.outline-1.0.0-windows-amd64.zip) 为 `aboard.examples.outline` 1.0.0，SHA-256 `1606148a113933c3d3f675b8feee8b594586ade6033961944ddfafd60988c869`。CI 定义已准备，本机执行相同测试与制包命令。远端私有空仓没有推送或触发 Actions。
- 起步工程经 [导出脚本](../../scripts/starter.py) 生成。[解压后重建](../../.data/logs/starter-final.log)与已交付包逐字节相同。[工程 ZIP](../../delivery/outline-starter-v0.1.0.zip) SHA-256 `c48df1d19937abf79f9ac7ad1bd6fcfb05aabafbbb177d4cfd4bcbdb761b8e49`，开发工具和模板可从本仓重建，日志与生成的包保留在本机。
- T003 对照 Host 014 T011 和 Workbench 011 WB207。`ui-t023-277529061` 通过独立接收、真实进程和冻结消费者联验，工作流原号 `27b01b6b-30b7-4f2f-92d8-44e172df1335`。原始联合日志归 Host 和 Workbench 各自保管。未核准线上发布、未迁移日用环境、未覆盖跨发行包升级。
