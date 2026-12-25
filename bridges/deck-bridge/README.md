# Aboard Deck Bridge（Ulanzi Studio / Elgato Stream Deck / OpenDeck）

面向桌面物理控台的零第三方依赖、纯 Apache-2.0 共享薄桥接包。消费 Aboard Host 公开协议 [`aboard.deck-bridge/1`](../../../aboard-host/contracts/device-bridge-v1.json)，实现**「物理排布归宿主软件、动态键帽与业务动作归 Aboard 托管槽位（`Slot 1..N`）」**。

## 为什么采用薄桥接而非 USB HID 直连？

- 与 Ulanzi Studio / Stream Deck / OpenDeck 共存，不抢占 USB HID 独占句柄，完整保留用户原有的 OBS、音量与系统键位；
- 硬件迭代（如 Ulanzi D100 / D200 / D200X、Stream Deck MK.2 / XL / Plus）由厂商软件消化；
- 一套核心代码同时打包输出 3 套分发包：
  - `com.aboard.deckbridge.ulanziPlugin`（Ulanzi Studio，严格满足 4 段插件 UUID + 5 段 Action UUID 规范）
  - `com.aboard.deckbridge.sdPlugin`（Elgato Stream Deck SDK v2）
  - `com.aboard.deckbridge.opendeck`（开源 OpenDeck）

## 安全边界

- 仅连接本机回环 `ws://127.0.0.1:<port>/bridge/v1/ws`，不发送浏览器 `Origin` 请求头；
- 首次接入触发 `pair_request`，4 位核对码会直接渲染到物理键帽屏幕，用户在 Aboard 控制台「设备连接」确认后颁发独立 `deviceToken`；
- 每次按键触发均回传 `workspaceId`、`openEpoch`、`slotRevision` 与 32 位 `operationId`，切区瞬间由 Host 拦截防误触。

## 构建与离线验证

```powershell
node pack.mjs --out dist
node --test tests/deck-bridge.test.mjs
```
