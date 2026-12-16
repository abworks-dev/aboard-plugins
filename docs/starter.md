# Aboard 检索插件起步工程

这是从已验证的列表行首检索示例提取的本机工程，附带 SDK v0.1.0 的模块 ZIP 和版本锁。适用 Windows amd64、Go 1.27.3、Python 3.11。使用前先审阅来源与代码。无需检出 Host 或 Workbench。

```powershell
python -B scripts/build.py
python -B scripts/verify_clean.py
```

构建会在临时目录验证 SDK、测试、两次制包、启动刚编译的本机程序，并检查握手、原文位置与空命中。第二条命令验证干净目录复建和拒绝异常依赖。安装制品位于 `dist`。再次构建请换用 `--out` 指定全新目录。

## 创建自己的实现

1. 在 `examples/outline` 修改模块名，更新入口和测试中的自身导入。保留 `github.com/abworks-dev/aboard-host/pluginsdk` 及其锁定版本。
2. 在 `retrieval.go` 选取新包名、提供方、版本和来源信息，声明自己的许可。按查询和文档副本返回索引、得分、标题或正文的 UTF-8 字节位置，定期检查取消。示例仅把单文件算法用作来源摘要，实际运行由 Host 核准完整 ZIP。
3. 更新 TestKit 用例与 `scripts/check_package.py` 的输入和断言。换用多文件实现时同时更新来源摘要覆盖范围。不要写宿主数据库、访问密钥或另起后台服务。
4. 将包和独立核准的 SHA-256 交给受信管理员。请参阅[安全说明](../SECURITY.md)。管理员使用 `aboard-plugin inspect` 和 `install` 将包导入新私有目录，配置受信启动输入。工作区成员明确预览和选用后才能运行。此包未获线上发行许可。
