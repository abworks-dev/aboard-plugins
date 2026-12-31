# SAG Wiki 快速检索适配器

> **弃用与迁移提示（ADR-0011 / Priority B）**：本规划器插件（`aboard.knowledge.adapter.sag-wiki`）已进入历史兼容维护期。请迁移至基于通用 `aboard.managed-runtime/1` 托管本地运行时与标准 `aboard.knowledge-provider/1` 契约的新一代提供方插件 `aboard.knowledge.provider.sag-wiki`（支持回环令牌隔离、快照备份恢复、升级回滚及隔离式段落阅读视图）。为保证历史签名账本 `release/plugins.json` 的不可变完整性，本目录暂予保留。

在空间中选定资料后，使用本机托管的 SAG 1.0.5 检索这些资料。快速检索无需模型。此插件只生成调用计划，实际运行需要 Host 另行准备并核验原版服务。

## 调用边界

空间动作 `external.knowledge.sag.retrieve` 通过 `aboard.tool/2` 接收三个字段。查询 `query` 为 1 至 512 个 Unicode 码点，去除两端空白，不接受控制字符。结果上限 `limit` 为 1 至 10，选中资料数量 `sourceCount` 为 1 至 50。

例如，输入 `{"query":"操作指南","limit":3,"sourceCount":2}` 将生成以下计划。

```json
{"query":"操作指南","mode":"fast","limit":3,"sourceCount":2,"serviceVersion":"1.0.5"}
```

Host 再核对查询、上限、服务版本及选中资料，在独立数据目录内通过原版私有回环 RPC v2 执行快速检索。数量本身不授予资料访问权。Worker 不接收资料正文、文件路径、服务地址或密钥，不联网，不启动服务，不调用深度检索。

## 许可

适配器遵循仓库的 Apache-2.0 许可，仅依赖 Go 标准库和锁定的公开平台 SDK。安装包不包含 SAG 服务或其依赖。
