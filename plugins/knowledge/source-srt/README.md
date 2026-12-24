# SRT 字幕知识源解析 (`aboard.knowledge.source.srt`)

解析 UTF-8 SubRip (.srt) 字幕文件，校验时间轴单调性与区间合法性并输出毫秒级字幕片段坐标。

## 能力声明与契约

| 属性 | 值 |
| --- | --- |
| 插件标识 | `aboard.knowledge.source.srt` |
| 当前版本 | `1.0.0` |
| 包格式 | `aboard.plugin.v2` |
| 能力域 ID | `knowledge.source` |
| 领域契约 | `aboard.knowledge-runtime/1` |
| 支持平台 | `windows-amd64`、`linux-amd64` |
| 开源许可 | `Apache-2.0` |

## 核心特性

- 解析 SubRip 序号、毫秒时间轴（`HH:MM:SS,mmm --> HH:MM:SS,mmm`）与多行字幕正文
- 输出带 `subtitle-cue`（`cueOccurrence`、`cueId`、`startMs`、`endMs`）毫秒定位的知识单元
- 拒绝起止时间倒置、非法 UTF-8 字节及超出帧大小预算的结果集

## 安全与配额边界

- **进程隔离**：插件仅作为受控子进程通过标准输入/输出（`stdin` / `stdout`）处理单次或托管契约帧，不直接读写 Host 数据库，也不决定自身准入或工作区权限。
- **限额约束**：要求合法 UTF-8 编码 `.srt` 输入；超出单帧响应预算时返回确定性错误而不输出残缺文档。

## 离线可复现构建与校验

在仓库根目录执行统一构建工具，可在双隔离缓存且关闭公网代理（`GOPROXY=off`）下复建双平台安装包并执行进程握手校验：

```bash
python -B tools/plugin_ctl.py build --plugin knowledge/source-srt --out .data/logs/build-knowledge-source-srt
```
