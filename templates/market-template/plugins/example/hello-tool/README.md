# 示例问候工具插件 (`example.hello.tool`)

本插件是自定义市场模板仓内置的最小洁净室 `aboard.tool/2` 示例，演示非官方命名空间（`publisher: "example"`、`id: "example.hello.tool"`）、闭合输入输出 Schema、零外网权限与无 CGO 跨平台构建规范。

## 支持动作

- `hello.greet`：接收非空 `name` 字符串，返回标准化问候文案 `greeting` 与 Unicode 字符计数 `runeCount`。
