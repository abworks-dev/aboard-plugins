# 文档研报与知识库工作台 (`aboard.business.research-briefing`)

面向「文档研报与知识库自动化工作台」垂直场景的官方业务插件，展示嵌套结构化 Schema、宿主托管工作区键值存储（支持乐观锁版本控制）以及隔离式前端微应用面板（`ui/index.html`）。

## 能力声明与动作

| 属性 | 值 |
| --- | --- |
| 插件标识 | `aboard.business.research-briefing` |
| 当前版本 | `1.0.0` |
| 开源许可 | `Apache-2.0` |
| 最大帧容量 | `4 MiB` |
| 托管存储权限 | `kv`（工作区与插件双层隔离，无直接网络访问） |
| 隔离界面入口 | `ui/index.html`（≤ 256 KiB，零外部 CDN 依赖） |

提供的动作：

- `briefing.summarize`：对多章节、要点列表与出处引用执行确定性汇总，输出加权置信度、覆盖率评分、内容摘要指纹与 Markdown 渲染正文。
- `briefing.save`：校验并计算研报汇总后，通过宿主托管 KV 接口持久化快照（支持 `expectedVersion` 乐观并发检查）。
- `briefing.get`：按 `briefingId` 读取当前工作区已保存的研报快照与最新版本号。
- `briefing.list`：列出当前工作区已保存的研报快照目录与关键指标。

## 离线构建与校验

```bash
python -B tools/plugin_ctl.py build --plugin business/research-briefing --out .data/logs/build-research-briefing
```
