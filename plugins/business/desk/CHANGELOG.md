# Changelog

## [1.0.0] - 2026-12-25

- 首次发布确定性业务工作台插件 `aboard.business.desk@1.0.0`（`plugins/business/desk`，许可证 `Apache-2.0`）。
- 完整外置读书会分桌（`guest.v1`）与闲鱼数码上架台（`xianyu.v1`、`xianyu.v2`）页面定义、严格字段校验、默认设置与确定性核算逻辑，提供 `business.desk.page` 与 `business.desk.evaluate` 两个 `aboard.tool/2` 工作区动作。
- 仅依赖 Go `1.27.2` 标准库与锁定 `pluginsdk/v2@v2.4.0`（零第三方依赖、零直接网络），支持 `windows-amd64` 与 `linux-amd64` 离线可复现构建。
