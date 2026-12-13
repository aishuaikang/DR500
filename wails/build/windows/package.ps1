# Called by wails3 package from the Wails project root.
$ErrorActionPreference = 'Stop'
$bin = [IO.Path]::GetFullPath("$PSScriptRoot\..\..\bin")
$temp = [IO.Path]::GetFullPath([IO.Path]::GetTempPath()).TrimEnd('\')
$work = Join-Path $temp ("dr500-package-" + [guid]::NewGuid().ToString('N'))

function Get-NSISCompiler {
    $installed = Get-Command makensis.exe -CommandType Application -ErrorAction SilentlyContinue
    if ($installed) { return $installed.Source }
    foreach ($folder in @("${env:ProgramFiles(x86)}\NSIS", "$env:ProgramFiles\NSIS")) {
        if (Test-Path -LiteralPath "$folder\makensis.exe") { return "$folder\makensis.exe" }
    }

    # Cache the portable distribution without changing the machine's PATH.
    $cache = Join-Path $env:LOCALAPPDATA 'DR500-Build\Cache'
    $zip = Join-Path $cache 'nsis-3.13.zip'
    $sha256 = 'BA63DFFC4410EE89193E1CB5A41989991BD77C61068DA17E3156D136B7B0B3D8'
    if (!(Test-Path -LiteralPath $zip) -or (Get-FileHash -LiteralPath $zip).Hash -ne $sha256) {
        Write-Host 'Fetching portable NSIS 3.13...'
        $url = 'https://downloads.sourceforge.net/project/nsis/NSIS%203/3.13/nsis-3.13.zip'
        & curl.exe -fsSL --proto '=https' --proto-redir '=https' --retry 2 --max-time 120 -o "$work\nsis.zip" $url
        if ($LASTEXITCODE -ne 0) { throw "Install NSIS 3 or place nsis-3.13.zip at $zip." }
        if ((Get-FileHash -LiteralPath "$work\nsis.zip").Hash -ne $sha256) { throw 'NSIS checksum mismatch.' }
        [void][IO.Directory]::CreateDirectory($cache)
        Copy-Item -LiteralPath "$work\nsis.zip" -Destination $zip -Force
    }
    Add-Type -AssemblyName System.IO.Compression.FileSystem
    [IO.Compression.ZipFile]::ExtractToDirectory($zip, $work)
    return "$work\nsis-3.13\Bin\makensis.exe"
}

try {
    [void][IO.Directory]::CreateDirectory($work)
    $compiler = Get-NSISCompiler
    & wails3 generate webview2bootstrapper -dir $work
    if ($LASTEXITCODE -ne 0) { throw 'Wails could not extract the WebView2 bootstrapper.' }
    $signature = Get-AuthenticodeSignature -LiteralPath "$work\MicrosoftEdgeWebview2Setup.exe"
    if ($signature.Status -ne 'Valid' -or $signature.SignerCertificate.Subject -notmatch '(^|, )O=Microsoft Corporation(,|$)') {
        throw 'WebView2 bootstrapper does not have a valid Microsoft signature.'
    }

    & $compiler /V2 /WX /INPUTCHARSET UTF8 "/DARCH=$env:DR500_TARGET_ARCH" "/DWORK=$work" "$PSScriptRoot\installer.nsi"
    if ($LASTEXITCODE -ne 0) { throw 'NSIS compilation failed.' }
    Copy-Item -LiteralPath "$work\DR500_Setup.exe" -Destination "$bin\DR500_Setup.exe" -Force
    Write-Host "Built $bin\DR500.exe and $bin\DR500_Setup.exe"
} finally {
    if ([IO.Path]::GetDirectoryName([IO.Path]::GetFullPath($work)) -eq $temp -and
        [IO.Path]::GetFileName($work) -match '^dr500-package-[a-f0-9]{32}$' -and (Test-Path -LiteralPath $work)) {
        Remove-Item -LiteralPath $work -Recurse -Force
    }
}
