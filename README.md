# Aboard Plugins

[插件目录](market.json)按插件列出源码位置、展示版本、用途和许可标识。此仓库公开源码和离线 SDK 输入。目录提供查阅入口，安装需另行构建完整插件包并核验摘要。各目录保留原有许可，未声明开放许可的内容不因此获得再分发授权。

官方独立插件集合。第一项交付为 [列表行首检索](examples/outline/retrieval.go)，提供方 `outline.prefix.v1`。匹配时忽略缩进和 `- `、`* `、`• ` 三种列表前缀，返回原字段的 UTF-8 半开字节位置。通过现有设置面板选择标题和正文、仅标题或仅正文。

## Eino 通用工作流引擎

[引擎程序](workflows/eino/engine.go)使用 Eino v0.9.22 编译 `flow/1`，执行前向分支，等待委派或人工决定。插件标识为 `aboard.engine.eino`，版本为 `1.0.0`，许可标识为 `LicenseRef-Aboard-Internal`。Windows amd64 本机验证范围及依赖见[独立构建](docs/development.md#通用工作流引擎)。工作区启用引擎后可导入不同业务模板。引擎只负责编排，工作区另行配置检索、计算和智能体。停用前先处理等待中的运行，再次启用不会接管旧审批。

## 有限图解释器

[有限图解释器](workflows/finite/engine.go) `aboard.engine.finite` 1.0.0 与 Eino 工作流引擎使用同一完整协议。它按当前节点逐步解释前向图，只依赖 Go 标准库和公开 SDK。两者都能使用下方三份模板。切换前先完成仍需处理的人工复核和委派。确认停用当前引擎后再启用另一份，原发布版可直接发起新运行。历史按原编号和当前读权查看。

[构建和验证](docs/development.md#有限图解释器)还会生成 `aboard.engine.finite.auto` 1.0.0。这是用于验证缺少人工复核能力的受限样本。含复核节点的流程会在预览时被拒绝，即使本次输入不会经过该节点。两包均为 Windows amd64 本机原生程序，许可标识为 `LicenseRef-Aboard-Internal`。

## 业务模板

最小试用可导入[库存数量复核](definitions/2.1.0/quantity.flow.json)，选本区任务，输入 `9` 和 `10` 分别检查低库存和充足两个出口。若本区已选用检索服务，可导入[资料研读](definitions/2.1.0/reading.flow.json)检查命中和未命中。两份模板都只声明所需能力，见[文件摘要](definitions/2.1.0/SHA256SUMS)。

[订单金额核算](definitions/2.0.0/order.flow.json)和[售后复核员](definitions/2.0.0/support.role.json)各自可单独使用。先核对[文件摘要](definitions/2.0.0/SHA256SUMS)。从工作流的「流程模板」或智能体的「新建智能体」选择相应模板文件，核对步骤或指令后填入草稿，再编辑、保存和发布。无需安装下方示例程序。发布不会启动任务或开通工具。

订单流程输入为数量，报价资料的首个匹配行应依次写明单价和整单优惠。使用前核对计量单位、检索范围、计算、智能体及人工审批配置。运行依赖由目标工作区提供。执行 `python -B scripts/check_definitions.py` 可离线验证交付样例。

## 售后答疑智能体

[1.0.0 售后答疑员](agents/support/support.go)使用 Pi，适合先给简短答复，再根据买家补充的信息追问。[1.1.0 售后复核员](agents/support/support.go)使用 Eino，可按授权读取资料版本、检索知识和核算金额。回答供人工核对，插件不会直接联系买家或办理退款。

安装前由管理员核准来源和完整包摘要。两版可同时安装，同一工作区只能启用一版。先停用当前版本，再启用目标版本，新建角色并核对运行环境。工具、模型和发送范围均由用户确认，安装和再次启用不会代为授权。见[版本和验证记录](specs/003-definitions/tasks.md#agent-bundle-90)、[适配源码](agents/support/support.go)及[独立复建方法](docs/development.md#快速验证)。

## 订单结算工作流

[订单结算 2.0.0](workflows/settlement/v2/README.md)的工作区动作 `math.settlement` 供工作流使用。独立模板包含数量、扣款、服务费和分摊四步。以单价 17.50 元、3 件、整单减 2 元、服务费率 5%、平均分为 2 份为例，每份精确值为 `2121/80` 元，显示 `26.51` 元。每一步使用上一步的精确值。管理员分别核对 worker 包与模板摘要，由 Host 核准本区调用。[历史版本记录](specs/002-compute/tasks.md#workflow-bundle-89)

## 闲鱼商品管理 1.1.0

[新版清单](versions/xianyu-1.1/catalog.go)使用[动作 SDK](automation.lock.json)。沿用下方安装和录入步骤，新增「经营概览」。商品列表、详情与速览可选择符合条件的本地上架、下架或标为已售出。可售数量不高于 2 进入库存待办。保存为 0 时，如果关联商品在售，确认页会列出同步下架的商品。取消将同时放弃两项变更。补货后请主动上架。所有动作只对本区数据生效。新旧包分开存储，安装新包不会导入旧包数据。

## 闲鱼商品管理 1.0.0

[商品插件](business/xianyu/catalog.go)通过[锁定的业务 SDK](business.lock.json)声明三张关联表和五个页面，面向 Windows amd64。本地记录由工作区成员按权限共用。插件不会登录闲鱼、同步订单或自动上下架。标价合计按筛选后的商品逐条求和，未乘库存数量，也不代表成交额。

1. 安装管理员核准整个 ZIP 的 SHA-256 后，在支持业务应用的工作台「资源库」中选择「导入本地插件」，预览并确认安装。导入按钮不可用时，先核对当前环境是否启用本地包管理以及安装权限。
2. 打开目标工作区，在「配置 → 工作区构建 → 插件管理中心」选择「业务应用」，确认「启用业务应用」。在「业务 → 闲鱼商品管理」进入各页面。
3. 先在「商品分类」新增分类，再到「商品列表」填写编号、名称、分类、标价、状态和成色。日期、图片和备注可选。预览后确认保存。图片会缩放和压缩，请另行保管原图。
4. 在「库存管理」关联商品，录入数量和盘点日期。每个商品最多对应一条库存记录。删除商品前先处理关联库存，删除分类前先处理关联商品。
5. 商品列表可按字段筛选、排序并批量修改状态或删除。全选只覆盖本页。看板按状态分列，统计覆盖当前筛选范围的所有页。提交结果不明时，先重新读取并核对记录。

停用保留原数据，重新启用同一包后可恢复访问。不同版本的数据相互隔离。离线构建和独立复验见[开发指南](docs/development.md#快速验证)。

## 独立术语表

[术语行首检索](examples/glossary/retrieval.go)用 [SDK v0.5.0](extensions.lock.json) 声明个人及本区共用的术语表、设置面板和检索节点。运行 `python -B scripts/build_glossary.py --verify-clean` 独立复建 1.0.0 和 1.1.0。后者还匹配编号条目。各版本记录独立，重新选用同一包可恢复访问。工具和检索进程不会自动获得术语记录。已存在输出时加 `--out` 指定新目录。

## SAG Wiki 知识库

[知识库 1.1.0](versions/sag-wiki-1.1/wiki.go) 通过[锁定的 SDK](frontend.lock.json)分发独立[页面资源](versions/sag-wiki-1.1/cmd/pack/frontend.json)和检索程序。修改布局、视图顺序和索引工具后须重新制包、核准和选用。默认仅本次建立索引，选择跨启动复用后由 Host 加密保存。运行 `python -B scripts/build_knowledge.py --verify-clean` 在 `delivery/sag-wiki-1.1.0` 生成 Windows amd64 包及校验文件。复建[原版 1.0.0](knowledge/sag-wiki/wiki.go) 时加 `--v1`。已存在时用 `--out` 指向新的目录。安装管理员独立核准整包摘要后，在本机插件中心导入 ZIP，再到目标工作区启用。原生程序只适用于可信来源。停用或更换前核对关联流程，资料和历史按原权限保留。

「按段落」以非空行为单位，「整篇正文」允许不同段落的词一起命中。标题始终单列。汉字按字、其他字母数字按连续词匹配，精确短语按原文区分大小写。查询时只索引本次获准的资料，结束即释放。使用 SAG Wiki 所用的公开 BM25 公式，范围见[实施设计](specs/001-independent-retrieval/plan.md)。

## 精确算术与开发工具

[计算开发指南](docs/compute.md)提供通过公开 SDK v2 的依赖检查、试算、归档检查、复建和诊断命令。本地作者试算运行刚编译的受信源码。工作流节点与智能体工具的实际调用由 Host 在各工作区分别授权。[SDK 版本锁](pluginsdk-v2.lock.json) · [交付记录](specs/002-compute/tasks.md#plugin-compute-cutover-20261222)

## 独立验证

使用 Windows amd64、Go 1.27.3、Python 3.11，在本仓根目录运行。无须相邻仓或网络模块源。

```powershell
python -B scripts/build.py
python -B scripts/verify_clean.py
```

首次命令输出到全新 `dist`，已有交付时用 `--out` 指定新的目录。第二条用临时副本和全新缓存对照默认 `dist`，验证改动 SDK 或引入本地路径时构建失败。流程见 [CI](.github/workflows/check.yml)。SDK ZIP 是 [Host 导出工具](https://github.com/abworks-dev/aboard-host) 的固定输入，来源和指纹由[版本锁](sdk.lock.json)记录。不要编辑导出物。插件、测试和打包前端在本仓，运行协议和 TestKit 由 SDK 提供。

## 生命周期对照版本

`python -B scripts/build_v2.py` 使用同一 SDK、工作进程和制包工具，在临时工程替换[第二版算法](versions/outline-2/retrieval.go)。输出到新目录 `dist-v2`，不会覆盖 `dist` 的首版。2.0.0 与 1.0.0 共用 `outline.prefix.v1`，支持 `12. 借阅`、`2) 借阅` 等编号行。两版均独立核验摘要后，才可在插件管理中心分别导入。示例只用合成资料，不能自行将本目录的 SHA-256 注册为信任依据。

## 独立段落检索

[段落检索](knowledge/passages/retrieval.go)使用 `sag.passage.v1`。它在本次获准的文本中按标题与非空正文行计算相关性，每份资料返回至多一处原词位置。工作台负责从 DOCX 和 PDF 提取文字。插件收到的是已保存的资料版本，不保存跨请求索引。

```powershell
python -B scripts/build_passages.py --verify-clean
```

默认制品目录为 `delivery/passages-1.0.0`。如已有构建，用 `--out` 指向新目录。命令会在独立临时目录复建并比较字节。管理员核准完整 ZIP 后，在插件管理中心确认安装，选择「本区启用」并核对受影响的流程。切换或卸载前检查各区和运行中的引用。验证范围见[原任务](specs/001-independent-retrieval/tasks.md)。

## 采用工作流和角色定义

[资料研读流程](definitions/1.0.0/reading.workflow.json)与[复核员指令](definitions/1.0.0/reviewer.agent.json)可以分开交付。离线使用 `python -B scripts/check_definitions.py` 校验本版样例，接收时还需将[摘要](definitions/1.0.0/SHA256SUMS)与独立来源核对。文件不包含执行程序，不经插件管理中心安装。

在本区选用 SAG Wiki 词项排名和检索与摘录后，进入工作流的「导入研读流程」。核对文件后填入草稿，检查步骤和出口，再预览并确认应用。角色文件从新建智能体的「导入角色指令」载入。保存前审阅指令，运行环境、工具和发送范围由本区另行确认。[采用边界](specs/003-definitions/plan.md)和[验证记录](specs/003-definitions/tasks.md)分别说明限制与实际验证范围。

## 生成起步工程

执行 `python -B scripts/starter.py outline-starter.zip`，得到携带固定 SDK、样例、TestKit 用例和本地构建工具的独立工程。[起步说明](docs/starter.md)包含改名和验证步骤，模板不打入 Git 历史或本机日志。

## 交接

交付完整的 `aboard.examples.outline-1.0.0-windows-amd64.zip`。管理员先独立复核来源与摘要，通过 Host 的 `aboard-plugin inspect` 和 `install` 接收，再用受信启动配置启用该目录。设置与实际运行需由工作区成员单独确认。仅用于受信本地验证，禁止拿同一下载渠道附带的校验和代替信任决定。参见[安全范围](SECURITY.md)和[评审约定](CONTRIBUTING.md)。

[开发指南](docs/development.md) · [首包范围](specs/001-independent-retrieval/spec.md) · [实施与验证](specs/001-independent-retrieval/tasks.md)
