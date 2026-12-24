# 贡献与插件开发指南

## 仓库边界

- **`aboard-plugins` 仅承载官方维护的核心能力插件**（位于 `plugins/<domain>/<slug>/`）。
- **第三方扩展插件**：请直接复制 [`templates/plugin-starter/`](templates/plugin-starter/) 到你自己的独立 Git 仓库开发并发布 Release，用户可通过本地包上传或自定义 `market.json` 目录源接入 Aboard。

## 官方插件黄金目录规范

每个 `plugins/<domain>/<slug>/` 目录保持统一纯净结构：

1. `manifest.json`：运行态清单（`format: "aboard.plugin.v2"`、`publisher: "aboard"`、`license: "Apache-2.0"`、`source: "github.com/abworks-dev/aboard-plugins/plugins/<domain>/<slug>"`；省略空 `actions` 与目标 `platform`）。
2. `plugin.meta.json`：市场展示与构建声明（`title`、`summary`、`category`、`tags`、`platforms`、`build`、`compatibility`）。
3. `README.md` 与 `CHANGELOG.md`：功能边界说明（直接供 Aboard 工作台插件详情页只读渲染）与版本更新记录。
4. `go.mod` / `go.sum` / `*.go` / `*_test.go`：仅依赖 Go 标准库、`sdk/sdk-locks.json` 锁定的公开 Host SDK，以及经 `NOTICE` 登记许可的受控上游库。禁止任何 `replace`、`exclude`、符号链接或引用 `aboard-host` 内部包。

## 提交前必跑检查

```bash
python -B -m unittest tools/test_plugin_ctl.py -v
python -B tools/plugin_ctl.py sync-market
python -B tools/plugin_ctl.py check
python -B tools/plugin_ctl.py build --plugin <domain/slug> --out .data/logs/pr-verify
```
