# 安全与信任边界

## 执行与准入模型

Aboard 插件包（`aboard.plugin.v2`）包含规范化 `manifest.json` 与本机静态编译可执行程序（`worker.exe` / `worker`）。可执行程序运行于宿主操作系统受控子进程中，因此必须遵守以下安全铁律：

1. **整包字节 SHA-256 准入**：`market.json` 与 GitHub Release 页面仅用于目录展示与字节分发，不授予安装信任。Aboard Host 按独立锁定的 `(id, version, platform)` 字节大小与整包 SHA-256 核验归档，摘要不匹配立即拒绝。
2. **安装与工作区启用分离**：安装插件到本机控制台资源库不会自动执行任何代码，也不会自动向任何工作区授予能力；必须由工作区管理员按具体用途显式预览并确认绑定（`Bind`）。
3. **零宿主秘密与零数据库直连**：插件不读取宿主数据库、不持有云端模型 API Key、不把秘密或测试凭证写入源码、测试向量或日志。所有诊断输出留在本机 `.data/logs/`（已列入 `.gitignore`）。
4. **双缓存离线可复现构建**：每次发布前通过 `python -B tools/plugin_ctl.py build` 在两个完全隔离的 `GOMODCACHE` / `GOCACHE` 且关闭网络代理（`GOPROXY=off`）下独立编译打包，确保产出字节 100% 确定可复核。
