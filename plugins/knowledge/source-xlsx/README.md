# XLSX 表格知识源解析 (`aboard.knowledge.source.xlsx`)

在严格解压配额下解析 OOXML XLSX 工作表、共享字符串与公式缓存值，输出工作表与单元格区间定位。

## 能力声明与契约

| 属性 | 值 |
| --- | --- |
| 插件标识 | `aboard.knowledge.source.xlsx` |
| 当前版本 | `1.0.0` |
| 包格式 | `aboard.plugin.v2` |
| 能力域 ID | `knowledge.source` |
| 领域契约 | `aboard.knowledge-runtime/1` |
| 支持平台 | `windows-amd64`、`linux-amd64` |
| 开源许可 | `Apache-2.0` |

## 核心特性

- 解析 `workbook.xml`、`sharedStrings.xml`、内联字符串、数值及公式文本（同时保留公式表达式与缓存计算结果）
- 按非空数据行生成带精确 `xlsx-row`（`sheet`、`range`、`row`）坐标的知识单元
- 防御 ZIP 压缩炸弹、外部实体引用与超限单元格数量，不执行任何宏或动态公式求值

## 安全与配额边界

- **进程隔离**：插件仅作为受控子进程通过标准输入/输出（`stdin` / `stdout`）处理单次或托管契约帧，不直接读写 Host 数据库，也不决定自身准入或工作区权限。
- **限额约束**：仅支持标准 OOXML `.xlsx` 工作簿（不含旧版二进制 `.xls` 或 VBA 宏执行）；纯 Go 标准库实现。

## 离线可复现构建与校验

在仓库根目录执行统一构建工具，可在双隔离缓存且关闭公网代理（`GOPROXY=off`）下复建双平台安装包并执行进程握手校验：

```bash
python -B tools/plugin_ctl.py build --plugin knowledge/source-xlsx --out .data/logs/build-knowledge-source-xlsx
```
