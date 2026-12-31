# 知识词项检索器 (`aboard.knowledge.retrieval.terms`)

在已发布且授权可见的知识索引快照上执行中日韩单字切分（配合短语精确区间匹配）与拉丁词项检索，返回 UTF-8 字节区间与细粒度引用定位。

## 能力声明与契约

| 属性 | 值 |
| --- | --- |
| 插件标识 | `aboard.knowledge.retrieval.terms` |
| 当前版本 | `1.0.1` |
| 包格式 | `aboard.plugin.v2` |
| 能力域 ID | `knowledge.retrieval` |
| 领域契约 | `aboard.knowledge-runtime/1` |
| 支持平台 | `windows-amd64`、`linux-amd64` |
| 开源许可 | `Apache-2.0` |

## 核心特性

- 支持中日韩（CJK）单字切分、短语精确区间匹配与拉丁字母数字词项联合打分排序，输出精确 UTF-8 `[start, end)` 字节切片
- 严格执行 `allowed` 可见源白名单过滤（已撤销或未授权的知识源零泄漏）
- 双重核验外层调用锁与内层已发布索引快照（`packageDigest` + `configDigest` + `generationId`）一致性

## 安全与配额边界

- **进程隔离**：插件仅作为受控子进程通过标准输入/输出（`stdin` / `stdout`）处理单次或托管契约帧，不直接读写 Host 数据库，也不决定自身准入或工作区权限。
- **限额约束**：仅在当次请求传入的已授权索引快照上执行内存检索，不跨请求留存任何索引或查询词。

## 离线可复现构建与校验

在仓库根目录执行统一构建工具，可在双隔离缓存且关闭公网代理（`GOPROXY=off`）下复建双平台安装包并执行进程握手校验：

```bash
python -B tools/plugin_ctl.py build --plugin knowledge/retrieval-terms --out .data/logs/build-knowledge-retrieval-terms
```
