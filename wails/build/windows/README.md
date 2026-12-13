# DR500 Windows 安装包

在 Windows 的 PowerShell 中进入项目的 `wails` 目录，退出使用同一个输出文件的开发实例，执行以下命令。

```powershell
wails3 package
```

- `bin\DR500.exe` 是绿色版。单独执行 `wails3 build` 只生成该文件。
- `bin\DR500_Setup.exe` 是简体中文安装向导，已包含主程序，交付安装版时只需分发此文件。

## 构建依赖

使用项目指定的 Go 和 Wails 3。脚本优先使用 PATH 或默认安装目录中的 NSIS 3。若未安装，脚本通过 Windows 自带的 curl 下载 NSIS 3.13 便携版，校验 SHA-256 后缓存到 `%LOCALAPPDATA%\DR500-Build\Cache\nsis-3.13.zip`。无需修改系统 PATH。离线构建前可预置该文件或安装 NSIS 3，并准备好 Go 依赖。

安装向导的版本由 [installer.nsi](installer.nsi) 中的 `!define VERSION "1.0.0"` 指定，使用三段数字。发布新版前修改此值并重新执行打包命令。向导使用 [icon.ico](../icon.ico) 和 [wizard.bmp](wizard.bmp)。脚本未配置代码签名。

## 安装与升级

默认安装到 `%LOCALAPPDATA%\Programs\DR500`，仅对当前用户生效。首次安装可以更改目录。开始菜单默认添加快捷方式，桌面快捷方式可选。若已存在同名快捷方式，向导会保留它。

应用依赖 Microsoft Edge WebView2 Evergreen 运行时。安装包内含 Wails 提供的微软引导程序，缺少运行时时需要联网补装。离线电脑可先安装 [微软提供的 Evergreen 独立安装程序](https://developer.microsoft.com/microsoft-edge/webview2/)。

升级前退出 DR500，在同一 Windows 账户下运行新版安装包。向导会复用安装目录。绿色版用户请选择独立的安装目录，避免覆盖原文件。

在 Windows 的“设置 → 应用 → 已安装的应用”中选择 DR500 即可卸载。卸载保留 `%APPDATA%\DR500\log-filters.json`、用户导出的日志和共享 WebView2 运行时。
