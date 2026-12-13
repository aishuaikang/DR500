Unicode true
RequestExecutionLevel user
ManifestDPIAware true
SetCompressor /SOLID lzma
AllowSkipFiles off
!include "MUI2.nsh"
!include "x64.nsh"
!include "Sections.nsh"
!include "Win\COM.nsh"

!define VERSION "1.0.0"
!define APP "DR500"
!define UNINSTALL_KEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\local.dr500.controller"
!define WEBVIEW_KEY "Software\Microsoft\EdgeUpdate\Clients\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}"

Name "${APP}"
OutFile "${WORK}\DR500_Setup.exe"
InstallDir "$LOCALAPPDATA\Programs\DR500"
InstallDirRegKey HKCU "${UNINSTALL_KEY}" "InstallLocation"
BrandingText "DR500    ${VERSION}"
VIProductVersion "${VERSION}.0"
VIAddVersionKey /LANG=2052 "ProductName" "DR500"
VIAddVersionKey /LANG=2052 "FileDescription" "DR500 安装程序"
VIAddVersionKey /LANG=2052 "FileVersion" "${VERSION}"
VIAddVersionKey /LANG=2052 "ProductVersion" "${VERSION}"
VIAddVersionKey /LANG=2052 "LegalCopyright" "© DR500"

!define MUI_ICON "..\icon.ico"
!define MUI_UNICON "..\icon.ico"
!define MUI_WELCOMEFINISHPAGE_BITMAP "wizard.bmp"
!define MUI_WELCOMEFINISHPAGE_BITMAP_STRETCH FitControl
!define MUI_UNWELCOMEFINISHPAGE_BITMAP "wizard.bmp"
!define MUI_UNWELCOMEFINISHPAGE_BITMAP_STRETCH FitControl
!define MUI_ABORTWARNING
!define MUI_WELCOMEPAGE_TITLE "欢迎安装 DR500"
!define MUI_WELCOMEPAGE_TEXT "功放与信号源控制上位机   ·   版本 ${VERSION}$\r$\n$\r$\n本程序仅为当前用户安装。$\r$\n升级前请先退出 DR500，原有设置和日志会保留。$\r$\n$\r$\nDR500 需要 Microsoft Edge WebView2 运行时。$\r$\n如果电脑上尚未安装，向导会联网下载并安装。"
!insertmacro MUI_PAGE_WELCOME
!define MUI_COMPONENTSPAGE_NODESC
!define MUI_COMPONENTSPAGE_TEXT_TOP "开始菜单会自动添加 DR500。你也可以选择在桌面创建快捷方式。"
!insertmacro MUI_PAGE_COMPONENTS
!define MUI_PAGE_CUSTOMFUNCTION_PRE DirectoryPre
!define MUI_DIRECTORYPAGE_TEXT_TOP "默认安装到当前用户的程序目录。要更改位置，请点击“浏览”并选择一个可写的文件夹。"
!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!define MUI_FINISHPAGE_TITLE "DR500 安装完成"
!define MUI_FINISHPAGE_TEXT "你可以勾选下方选项立即启动 DR500，也可以稍后从开始菜单打开。$\r$\n$\r$\n点击“完成”退出安装向导。"
!define MUI_FINISHPAGE_TEXT_LARGE
!define MUI_FINISHPAGE_RUN "$INSTDIR\DR500.exe"
!define MUI_FINISHPAGE_RUN_TEXT "启动 DR500"
!define MUI_FINISHPAGE_RUN_NOTCHECKED
!insertmacro MUI_PAGE_FINISH
!define MUI_UNCONFIRMPAGE_TEXT_TOP "将移除 DR500 和安装时创建的快捷方式。用户设置和导出的日志会保留。请先退出 DR500。"
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!define MUI_FINISHPAGE_TITLE "DR500 卸载完成"
!define MUI_FINISHPAGE_TEXT "用户设置和导出的日志已保留。"
!insertmacro MUI_UNPAGE_FINISH
!insertmacro MUI_LANGUAGE "SimpChinese"
SetFont /LANG=2052 "Microsoft YaHei UI" 9

Var PreviousDir
Var NewExe

!macro Fail message
    MessageBox MB_OK|MB_ICONSTOP "${message}" /SD IDOK
    SetErrorLevel 1
    Abort
!macroend

; A registered installation is always updated in its original directory.
Function DirectoryPre
    ${If} $PreviousDir != ""
        Abort
    ${EndIf}
FunctionEnd

; EdgeUpdate publishes the runtime version in the 32-bit registry view.
Function CheckWebView2
    SetRegView 32
    ReadRegStr $0 HKLM "${WEBVIEW_KEY}" "pv"
    ${If} $0 == ""
    ${OrIf} $0 == "0.0.0.0"
        ReadRegStr $0 HKCU "${WEBVIEW_KEY}" "pv"
    ${EndIf}
    ${If} $0 == "0.0.0.0"
        StrCpy $0 ""
    ${EndIf}
FunctionEnd

Function EnsureWebView2
    Call CheckWebView2
    ${If} $0 == ""
        DetailPrint "正在安装 Microsoft Edge WebView2 运行时…"
        InitPluginsDir
        File "/oname=$PLUGINSDIR\MicrosoftEdgeWebview2Setup.exe" "${WORK}\MicrosoftEdgeWebview2Setup.exe"
        ExecWait '"$PLUGINSDIR\MicrosoftEdgeWebview2Setup.exe" /silent /install' $1
        Call CheckWebView2
        ${If} $0 == ""
            !insertmacro Fail "未检测到 WebView2 运行时。请检查网络连接，或手动安装 Microsoft Edge WebView2 Evergreen 运行时后重试。"
        ${EndIf}
    ${EndIf}
FunctionEnd

; A same-named shortcut may belong to a portable copy. Never overwrite it.
!macro RemoveOwnedLink path
    ${If} ${FileExists} "${path}"
        !insertmacro ComHlpr_CreateInProcInstance ${CLSID_ShellLink} ${IID_IShellLink} r0 ""
        ${If} $0 P<> 0
            ${IUnknown::QueryInterface} $0 '("${IID_IPersistFile}",.r1)'
            ${If} $1 P<> 0
                ${IPersistFile::Load} $1 '("${path}",0).r2'
                ${If} $2 == 0
                    ${IShellLink::GetPath} $0 '(.r3,${NSIS_MAX_STRLEN},0,0).r2'
                    ${If} $2 == 0
                    ${AndIf} $3 == "$INSTDIR\DR500.exe"
                        Delete "${path}"
                    ${EndIf}
                ${EndIf}
                ${IUnknown::Release} $1 ""
            ${EndIf}
            ${IUnknown::Release} $0 ""
        ${EndIf}
    ${EndIf}
!macroend

Section "DR500 主程序和开始菜单快捷方式" Main
    SectionIn RO
    ${If} $PreviousDir == ""
        ${If} ${FileExists} "$INSTDIR\DR500.exe"
        ${OrIf} ${FileExists} "$INSTDIR\Uninstall-DR500.exe"
            !insertmacro Fail "所选目录已有同名文件。为避免覆盖，请另选安装目录。"
        ${EndIf}
    ${EndIf}
    Call EnsureWebView2

    ; Replace only after the new file is complete. Never stop a running controller.
    ClearErrors
    SetOutPath "$INSTDIR"
    GetTempFileName $NewExe "$INSTDIR"
    ${If} ${Errors}
        !insertmacro Fail "无法写入安装目录，请选择当前用户可写的文件夹。"
    ${EndIf}
    File "/oname=$NewExe" "..\..\bin\DR500.exe"
    System::Call 'kernel32::MoveFileExW(w "$NewExe", w "$INSTDIR\DR500.exe", i 1) i.r0'
    ${If} $0 == 0
        Delete "$NewExe"
        !insertmacro Fail "无法替换 DR500.exe。请退出正在运行的 DR500，检查目录权限后重试。"
    ${EndIf}

    ClearErrors
    WriteUninstaller "$INSTDIR\Uninstall-DR500.exe"
    WriteRegStr HKCU "${UNINSTALL_KEY}" "DisplayName" "DR500"
    WriteRegStr HKCU "${UNINSTALL_KEY}" "DisplayVersion" "${VERSION}"
    WriteRegStr HKCU "${UNINSTALL_KEY}" "DisplayIcon" '"$INSTDIR\DR500.exe",0'
    WriteRegStr HKCU "${UNINSTALL_KEY}" "InstallLocation" "$INSTDIR"
    WriteRegStr HKCU "${UNINSTALL_KEY}" "UninstallString" '"$INSTDIR\Uninstall-DR500.exe"'
    WriteRegStr HKCU "${UNINSTALL_KEY}" "QuietUninstallString" '"$INSTDIR\Uninstall-DR500.exe" /S'
    WriteRegDWORD HKCU "${UNINSTALL_KEY}" "NoModify" 1
    WriteRegDWORD HKCU "${UNINSTALL_KEY}" "NoRepair" 1
    ${IfNot} ${FileExists} "$SMPROGRAMS\DR500.lnk"
        CreateShortCut "$SMPROGRAMS\DR500.lnk" "$INSTDIR\DR500.exe"
    ${EndIf}
    ${If} ${Errors}
        !insertmacro Fail "未能完成卸载信息或开始菜单的注册，请检查权限后重新安装。"
    ${EndIf}
SectionEnd

Section "创建桌面快捷方式" DesktopLink
    ClearErrors
    ${IfNot} ${FileExists} "$DESKTOP\DR500.lnk"
        CreateShortCut "$DESKTOP\DR500.lnk" "$INSTDIR\DR500.exe"
    ${EndIf}
    ${If} ${Errors}
        !insertmacro Fail "无法创建桌面快捷方式。可从开始菜单启动 DR500。"
    ${EndIf}
SectionEnd

Section -Finish
    ${IfNot} ${SectionIsSelected} ${DesktopLink}
    ${AndIf} $PreviousDir != ""
        !insertmacro RemoveOwnedLink "$DESKTOP\DR500.lnk"
    ${EndIf}
SectionEnd

Function .onInit
    !if "${ARCH}" == "amd64"
        ${IfNot} ${RunningX64}
            !insertmacro Fail "此安装包需要 64 位 Windows。"
        ${EndIf}
    !else if "${ARCH}" == "arm64"
        ${IfNot} ${IsNativeARM64}
            !insertmacro Fail "此安装包需要 ARM64 版 Windows。"
        ${EndIf}
    !else if "${ARCH}" != "386"
        !error "Unsupported Windows architecture: ${ARCH}"
    !endif
    SetShellVarContext current
    ReadRegStr $PreviousDir HKCU "${UNINSTALL_KEY}" "InstallLocation"
    ${If} $PreviousDir != ""
        StrCpy $INSTDIR "$PreviousDir"
        ${IfNot} ${FileExists} "$DESKTOP\DR500.lnk"
            !insertmacro UnselectSection ${DesktopLink}
        ${EndIf}
    ${EndIf}
FunctionEnd

Section "Uninstall"
    SetShellVarContext current
    ReadRegStr $0 HKCU "${UNINSTALL_KEY}" "InstallLocation"
    ${If} $0 != "$INSTDIR"
        !insertmacro Fail "此目录与当前用户的安装记录不一致，请从 Windows 应用列表卸载 DR500。"
    ${EndIf}
    ClearErrors
    Delete "$INSTDIR\DR500.exe"
    ${If} ${Errors}
        !insertmacro Fail "请先退出 DR500，再重新卸载。"
    ${EndIf}
    !insertmacro RemoveOwnedLink "$DESKTOP\DR500.lnk"
    !insertmacro RemoveOwnedLink "$SMPROGRAMS\DR500.lnk"
    Delete "$INSTDIR\Uninstall-DR500.exe"
    DeleteRegKey HKCU "${UNINSTALL_KEY}"
    ; Leave exported logs, user preferences and the shared runtime intact.
    RMDir "$INSTDIR"
SectionEnd
