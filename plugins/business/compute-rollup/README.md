# 跨表汇总与回写引擎 (`aboard.compute.rollup`)

通用领域无关的跨表关联汇总与回写插件。可在任意声明式数据表的父子关系上（含同应用与跨应用关联）分页扫描子表记录、按精确十进制有理数完成聚合计算，并通过乐观并发版本校验安全回写主表数值字段。

## 动作清单 (`v1.0.0`)

### 1. `rollup.recompute`

对单条主记录重新计算汇总结果并回写至目标数值字段：

- **支持的聚合运算（`op`）**：`sum`（求和）、`avg`（均值）、`count`（计数）、`min`（最小值）、`max`（最大值）。
- **行内精确乘法（`multiplyField`）**：可选对每条命中子记录先计算 `sourceField * multiplyField`（例如数量乘单价），再执行聚合，全程使用精确十进制有理数，不引入浮点误差。
- **可选筛选与跨应用读取**：支持按 `filterField` 与 `filterValue` 执行等值筛选；支持通过 `sourceAppId` 指定子表所属应用（缺省与 `appId` 相同）。
- **目标字段类型与舍入规则（`targetKind` / `scale`）**：
  - `integer`：远离零半舍入为整数，范围 `[0, 999999999]`，超出范围或负值直接拒绝。
  - `money`：远离零半舍入为两位小数 `X.YY`，范围 `[0.00, 9999999999.99]`，超出范围或负值直接拒绝。
  - `decimal`（默认）：按 `scale`（`0..6`，默认 `6`）执行远离零半舍入并去除末尾多余小数零，规范化 `-0` 为 `"0"`，范围 `[-999999999999.999999, 999999999999.999999]`。
- **空集默认值（`emptyValue`）**：
  - 未显式指定时：`integer` 与 `decimal` 默认为 `"0"`，`money` 默认为 `"0.00"`。
  - 可显式传入合法数值字符串或空字符串 `""`（用于清空非必填目标单元格）。
- **幂等跳过与并发重试（`maxRetries`）**：
  - 当主表当前值已与汇总值完全一致时，立即返回 `updated: false`，不产生任何写操作。
  - 写入时携带主记录版本号作为期望版本；遇到版本冲突后自动重新读取最新主记录与子表数据重试（默认最多 `5` 次，可配置 `1..8` 次），并为每次尝试附加独立重试后缀以保留请求幂等性。
  - 遇到权限拒绝、输入非法或主记录不存在时立即返回，不盲目重试。

### 2. `rollup.recompute-batch`

单次批量重算最多 `50` 条主记录：

- 支持显式传入 `parentKeys`（`1..50` 条），或省略 `parentKeys` 自动分页查询主表（`limit` 为 `1..50`，默认 `25`，支持 `offset` 翻页）。
- 内置总宿主调用预算保护（上限 `220` 次调用）与单主记录子表扫描页数上限（`20` 页、每页 `100` 条），超限时以配额超限错误干净中止。
- 对单条记录的数据缺失或并发冲突记录至逐条结果并继续处理其余记录；对权限拒绝或配额超限立即中止返回。

## 最小空间绑定授权配置

本插件不请求网络、键值或文件权限，仅声明声明式数据读取与乐观并发回写能力。部署时请在空间绑定中配置最小范围的 `declarativeDataScope`，仅开放需要参与汇总的应用与数据表：

```json
{
  "declarativeDataScope": {
    "allowedApps": ["orders-app"],
    "allowedTables": ["orders", "order_items"],
    "allowRead": true,
    "allowWriteCas": true,
    "allowMediaRead": false
  }
}
```

当空间管理员尚未授予目标表读写范围时，插件会直接向调用方返回权限拒绝错误，不重试、不降级。

## 输入示例

```json
{
  "appId": "orders-app",
  "parentTable": "orders",
  "parentKey": "ORD-1001",
  "targetField": "total_amount",
  "childTable": "order_items",
  "relationField": "order_key",
  "op": "sum",
  "sourceField": "quantity",
  "multiplyField": "unit_price",
  "filterField": "status",
  "filterValue": "active",
  "targetKind": "money",
  "maxRetries": 5,
  "operationId": "ord-1001-rollup"
}
```
