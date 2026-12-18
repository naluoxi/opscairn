[CmdletBinding()]
param(
    [Parameter(Mandatory)]
    [ValidatePattern('^https?://')]
    [string]$Server,

    [Parameter(Mandatory)]
    [string]$Endpoint,

    [Parameter(Mandatory)]
    [string]$EnrollmentToken,

    [ValidatePattern('^[a-f0-9]{64}$')]
    [string]$PackageSha256 = '@SHA_AMD64@',

    [ValidatePattern('^[a-f0-9]{64}$')]
    [string]$Arm64PackageSha256 = '@SHA_ARM64@',

    [ValidatePattern('^[a-f0-9]{64}$')]
    [string]$CaSha256,

    [string]$Proxy,
    [string]$GHProxy,

    [switch]$DisableRemoteUpdate,
    [switch]$EnableRemoteUpdate,

    [ValidatePattern('^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$')]
    [string]$ReplaceAgentId
)

# @INSTALL_OUTPUT@
# @PACKAGE_DOWNLOAD@
$ProgressPreference = 'SilentlyContinue'
$ErrorActionPreference = 'Stop'
if ($DisableRemoteUpdate -and $EnableRemoteUpdate) {
    throw (Get-InstallText '只能选择一种远程更新策略' 'Choose only one remote update policy.')
}

if ($PSVersionTable.PSEdition -ne 'Desktop' -or $PSVersionTable.PSVersion -lt [Version]'5.1' -or -not [Environment]::Is64BitOperatingSystem) {
    throw (Get-InstallText '请在 x64 或 ARM64 Windows 上使用 Windows PowerShell 5.1 运行此命令。' 'Run this command in Windows PowerShell 5.1 on x64 or ARM64 Windows.')
}
if ($Server -like 'http://*' -and -not $CaSha256) {
    throw (Get-InstallText '通过 HTTP 下载时必须提供 Agent CA 的 SHA-256 指纹。' 'HTTP downloads require the expected Agent CA SHA-256.')
}

$base = $Server.TrimEnd('/')
# Read the platform processor architecture even when PowerShell is running under emulation.
$processor = Get-CimInstance -ClassName Win32_Processor | Select-Object -First 1
switch ($processor.Architecture) {
    9 { $asset = '@AGENT_AMD64@'; $expectedPackageSha256 = $PackageSha256 }
    12 { $asset = '@AGENT_ARM64@'; $expectedPackageSha256 = $Arm64PackageSha256 }
    default { throw (Get-InstallText '当前 Windows 处理器架构不受支持。' 'This Windows processor architecture is not supported.') }
}
if (-not $asset -or -not $expectedPackageSha256) {
    throw (Get-InstallText '当前 Windows 架构缺少可校验的 Agent 安装包，请在 Panel 重新生成安装命令。' 'No verified Agent package is available for this Windows architecture. Generate a new installation command in Panel.')
}
$arch = if ($processor.Architecture -eq 9) { 'amd64' } else { 'arm64' }
$release = '@AGENT_VERSION@'
Show-AgentBanner $release $arch
$folder = Join-Path ([IO.Path]::GetTempPath()) ('opscairn-' + [Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $folder | Out-Null
try {
    $archive = Join-Path $folder 'agent.zip'
    $ca = Join-Path $folder 'controlplane-ca.pem'
    Stop-InstallStep
    Write-Host (Get-InstallText ' 下载 Agent 安装包' ' Download Agent package')
    if (-not [Console]::IsOutputRedirected) { $ProgressPreference = 'Continue' }
    Get-AgentPackage -Asset $asset -OutFile $archive
    $ProgressPreference = 'SilentlyContinue'
    Start-InstallStep 1 (Get-InstallText '校验安装包' 'Verify package')
    if ((Get-FileHash -LiteralPath $archive -Algorithm SHA256).Hash -ine $expectedPackageSha256) {
        throw (Get-InstallText 'Agent 安装包 SHA-256 校验失败。' 'Agent package SHA-256 mismatch.')
    }
    Invoke-WebRequest -UseBasicParsing -MaximumRedirection 0 -Uri "$base/api/agent/ca.pem" -OutFile $ca
    if ($CaSha256 -and (Get-FileHash -LiteralPath $ca -Algorithm SHA256).Hash -ine $CaSha256) {
        throw (Get-InstallText 'Agent CA 的 SHA-256 校验失败。' 'Agent CA SHA-256 mismatch.')
    }
    Expand-Archive -LiteralPath $archive -DestinationPath $folder
    $token = ConvertTo-SecureString $EnrollmentToken -AsPlainText -Force
    try {
        $installArgs = @{Endpoint = $Endpoint; CAPath = $ca; EnrollmentToken = $token}
        $installer = Join-Path $folder 'install-agent.ps1'
        # Local development archives can contain older ZIP installers.
        if ($release -or (Get-Command -Name $installer).Parameters.ContainsKey('SkipBanner')) {
            $installArgs.SkipBanner = $true
        }
        if ($DisableRemoteUpdate) { $installArgs.DisableRemoteUpdate = $true }
        if ($EnableRemoteUpdate) { $installArgs.EnableRemoteUpdate = $true }
        if ($ReplaceAgentId) {
            $installArgs.ReplaceAgentId = $ReplaceAgentId
        }
        if (-not $installArgs.SkipBanner) { Stop-InstallStep }
        & $installer @installArgs
    } finally {
        $token.Dispose()
    }
} finally {
    Stop-InstallStep -Failed
    Remove-Item -LiteralPath $folder -Recurse -Force
}
