# PDF 文本知识源解析 (`aboard.knowledge.source.pdf`)

从受控 PDF 附件中提取分页纯文本、ToUnicode CJK 字符映射与页码标签定位，拒绝加密或含嵌入脚本文件。

## 能力声明与契约

| 属性 | 值 |
| --- | --- |
| 插件标识 | `aboard.knowledge.source.pdf` |
| 当前版本 | `1.0.0` |
| 包格式 | `aboard.plugin.v2` |
| 能力域 ID | `knowledge.source` |
| 领域契约 | `aboard.knowledge-runtime/1` |
| 支持平台 | `windows-amd64`、`linux-amd64` |
| 开源许可 | `Apache-2.0` |

## 核心特性

- 支持 PDF 内容流 `FlateDecode` 有界解压、`ToUnicode` CMap（`bfchar` / `bfrange`）中日韩字符还原与常见编码映射
- 解析 `/PageLabels` 罗马数字、字母前缀与起始页号，输出精确 `pdf-page`（`pageOrdinal` + `pageLabel`）坐标
- 内置安全防线：拒绝加密 PDF、嵌入 JavaScript/Launch 动作、越界解压缩炸弹与损坏交叉引用表

## 安全与配额边界

- **进程隔离**：插件仅作为受控子进程通过标准输入/输出（`stdin` / `stdout`）处理单次或托管契约帧，不直接读写 Host 数据库，也不决定自身准入或工作区权限。
- **限额约束**：纯文本提取（不含 OCR 图像识别），严格执行输入字节数、解压字节上限与页数配额；纯 Go 标准库实现。

## 离线可复现构建与校验

在仓库根目录执行统一构建工具，可在双隔离缓存且关闭公网代理（`GOPROXY=off`）下复建双平台安装包并执行进程握手校验：

```bash
python -B tools/plugin_ctl.py build --plugin knowledge/source-pdf --out .data/logs/build-knowledge-source-pdf
```
