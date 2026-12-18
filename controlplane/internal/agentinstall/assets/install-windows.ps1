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

    [switch]$DisableRemoteUpdate,
    [switch]$EnableRemoteUpdate,

    [ValidatePattern('^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$')]
    [string]$ReplaceAgentId
)

$ErrorActionPreference = 'Stop'
if ($DisableRemoteUpdate -and $EnableRemoteUpdate) {
    throw 'Choose only one remote update policy.'
}

$release = '@AGENT_VERSION@'
Write-Host "`nOpsCairn Agent $release | Windows"
Write-Host '----------------------------------------'
Write-Host '检查运行环境 / Checking the host'
if ($PSVersionTable.PSEdition -ne 'Desktop' -or $PSVersionTable.PSVersion -lt [Version]'5.1' -or -not [Environment]::Is64BitOperatingSystem) {
    throw 'Run this command in Windows PowerShell 5.1 on x64 or ARM64 Windows. 请在 x64 或 ARM64 Windows 上使用 Windows PowerShell 5.1 运行此命令。'
}
if ($Server -like 'http://*' -and -not $CaSha256) {
    throw 'HTTP downloads require the expected Agent CA SHA-256. 通过 HTTP 下载时必须提供 Agent CA 的 SHA-256 指纹。'
}

$base = $Server.TrimEnd('/')
# Read the platform processor architecture even when PowerShell is running under emulation.
$processor = Get-CimInstance -ClassName Win32_Processor | Select-Object -First 1
switch ($processor.Architecture) {
    9 { $asset = '@AGENT_AMD64@'; $expectedPackageSha256 = $PackageSha256 }
    12 { $asset = '@AGENT_ARM64@'; $expectedPackageSha256 = $Arm64PackageSha256 }
    default { throw 'This Windows processor architecture is not supported. 当前 Windows 处理器架构不受支持。' }
}
if (-not $asset -or -not $expectedPackageSha256) {
    throw 'No verified Agent package is available for this Windows architecture. Generate a new installation command in Panel. 当前 Windows 架构缺少可校验的 Agent 安装包，请在 Panel 重新生成安装命令。'
}
$folder = Join-Path ([IO.Path]::GetTempPath()) ('opscairn-' + [Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $folder | Out-Null
try {
    Write-Host "`n下载并校验安装包 / Downloading and verifying the package"
    $archive = Join-Path $folder 'agent.zip'
    $ca = Join-Path $folder 'controlplane-ca.pem'
    Invoke-WebRequest -UseBasicParsing -MaximumRedirection 0 -Uri "$base/api/agent/artifacts/$asset" -OutFile $archive
    if ((Get-FileHash -LiteralPath $archive -Algorithm SHA256).Hash -ine $expectedPackageSha256) {
        throw 'Agent package SHA-256 mismatch. Agent 安装包 SHA-256 校验失败。'
    }
    Invoke-WebRequest -UseBasicParsing -MaximumRedirection 0 -Uri "$base/api/agent/ca.pem" -OutFile $ca
    if ($CaSha256 -and (Get-FileHash -LiteralPath $ca -Algorithm SHA256).Hash -ine $CaSha256) {
        throw 'Agent CA SHA-256 mismatch. Agent CA 的 SHA-256 校验失败。'
    }
    Expand-Archive -LiteralPath $archive -DestinationPath $folder
    $token = ConvertTo-SecureString $EnrollmentToken -AsPlainText -Force
    try {
        $installArgs = @{Endpoint = $Endpoint; CAPath = $ca; EnrollmentToken = $token}
        if ($DisableRemoteUpdate) { $installArgs.DisableRemoteUpdate = $true }
        if ($EnableRemoteUpdate) { $installArgs.EnableRemoteUpdate = $true }
        if ($ReplaceAgentId) {
            $installArgs.ReplaceAgentId = $ReplaceAgentId
        }
        & (Join-Path $folder 'install-agent.ps1') @installArgs
    } finally {
        $token.Dispose()
    }
} finally {
    Remove-Item -LiteralPath $folder -Recurse -Force
}
