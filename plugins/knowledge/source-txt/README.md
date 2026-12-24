# TXT 纯文本知识源解析 (`aboard.knowledge.source.txt`)

将 UTF-8 纯文本附件按空行分段切分为带精确起止行号的知识单元，供知识索引与检索消费。

## 能力声明与契约

| 属性 | 值 |
| --- | --- |
| 插件标识 | `aboard.knowledge.source.txt` |
| 当前版本 | `1.0.0` |
| 包格式 | `aboard.plugin.v2` |
| 能力域 ID | `knowledge.source` |
| 领域契约 | `aboard.knowledge-runtime/1` |
| 支持平台 | `windows-amd64`、`linux-amd64` |
| 开源许可 | `Apache-2.0` |

## 核心特性

- 自动识别并剥离 UTF-8 BOM，统一归一化 CRLF/LF 行尾
- 按自然空行段落切分知识单元并精确记录 `text-lines` 起止行号定位
- 严格校验输入 SHA-256、完整字节区间、字节预算与片段数量预算

## 安全与配额边界

- **进程隔离**：插件仅作为受控子进程通过标准输入/输出（`stdin` / `stdout`）处理单次或托管契约帧，不直接读写 Host 数据库，也不决定自身准入或工作区权限。
- **限额约束**：仅接受合法 UTF-8 纯文本（拒绝二进制与非法编码字节）；零外部第三方依赖（纯 Go 标准库实现）。

## 离线可复现构建与校验

在仓库根目录执行统一构建工具，可在双隔离缓存且关闭公网代理（`GOPROXY=off`）下复建双平台安装包并执行进程握手校验：

```bash
python -B tools/plugin_ctl.py build --plugin knowledge/source-txt --out .data/logs/build-knowledge-source-txt
```
