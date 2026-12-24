# Aboard 商标与官方命名空间政策（Trademark Policy）

本仓库源码基于 [Apache License 2.0](LICENSE) 发布。根据 Apache-2.0 第 6 条，开源代码许可**不授予**任何商标、商号、服务标识或官方品牌标志的使用权。

## 1. 受保护标识与保留命名空间

以下名称、标识与命名空间归 **ABWorks / Aboard** 项目权利人所有并保留：

- 品牌名称与标志：**Aboard**、**Aboard Host**、**Aboard Workbench**、**Aboard Plugins**、**ABWorks** 及官方图标、徽标；
- 官方插件发布者与包 ID 前缀：清单中 `publisher: "aboard"` 及 `id` 前缀 **`aboard.*`** 专用于官方维护并经官方渠道签发的插件制品。

## 2. 允许的合理使用

无需事先书面许可，第三方可在以下场景中进行如实、非误导性的指称：

- **兼容性说明**：在第三方独立插件的文档、标题或简介中注明“适用于 Aboard”、“for Aboard”或“Compatible with Aboard Plugin Platform v2”；
- **源码出处说明**：依照 `LICENSE` 与 `NOTICE` 条款保留原有版权与来源归属声明；
- **技术讨论与评测**：在博客、社区分享、学术研究或教程中如实提及 Aboard。

## 3. 禁止的使用方式

未经权利人事先书面许可，不得：

- 在第三方插件、二次修改版本或衍生产品中冒用 `publisher: "aboard"`、`aboard.*` 包 ID 前缀，或宣称为“Aboard 官方插件 / 官方认证版”；
- 将修改后的 Fork 或重新打包产物继续以 **Aboard** 名称或官方 Logo 对外分发、托管或进行商业推广（衍生发行版本必须更改产品名称与视觉标识）；
- 在域名、应用商店主体、社媒账号或广告中使用容易令用户误认为官方出品或官方背书的名称与图标。

## 4. 独立第三方插件命名建议

第三方作者开发开源或闭源商业插件时，请使用自有品牌或组织命名空间作为 `publisher` 与包 `id` 前缀（例如 `acme.text-metrics`、`myorg.erp-sync`），并在自有仓库与发行渠道中独立维护版本、校验摘要与许可条款。
