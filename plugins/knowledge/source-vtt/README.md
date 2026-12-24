# WebVTT 字幕知识源解析 (`aboard.knowledge.source.vtt`)

解析 UTF-8 WebVTT (.vtt) 字幕文件，过滤注释与样式块，提取毫秒时间轴与命名 Cue 定位信息。

## 能力声明与契约

| 属性 | 值 |
| --- | --- |
| 插件标识 | `aboard.knowledge.source.vtt` |
| 当前版本 | `1.0.0` |
| 包格式 | `aboard.plugin.v2` |
| 能力域 ID | `knowledge.source` |
| 领域契约 | `aboard.knowledge-runtime/1` |
| 支持平台 | `windows-amd64`、`linux-amd64` |
| 开源许可 | `Apache-2.0` |

## 核心特性

- 支持标准 `WEBVTT` 头部、`NOTE`/`STYLE`/`REGION` 块跳过、命名 Cue 标识与内联标签清理
- 输出与 SRT 同构的 `subtitle-cue` 毫秒时间轴定位，无缝接入统一附件索引与词项检索
- 严格校验输入摘要、字节配额与 Cue 数量配额

## 安全与配额边界

- **进程隔离**：插件仅作为受控子进程通过标准输入/输出（`stdin` / `stdout`）处理单次或托管契约帧，不直接读写 Host 数据库，也不决定自身准入或工作区权限。
- **限额约束**：要求标准 `WEBVTT` UTF-8 头部与合法时间轴；纯 Go 标准库实现。

## 离线可复现构建与校验

在仓库根目录执行统一构建工具，可在双隔离缓存且关闭公网代理（`GOPROXY=off`）下复建双平台安装包并执行进程握手校验：

```bash
python -B tools/plugin_ctl.py build --plugin knowledge/source-vtt --out .data/logs/build-knowledge-source-vtt
```
