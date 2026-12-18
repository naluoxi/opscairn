#requires -Version 5.1
#requires -PSEdition Desktop
# Run from an elevated Windows PowerShell session.
[CmdletBinding()]
param(
    [Parameter(Mandatory)]
    [ValidatePattern('^(?:[a-zA-Z0-9._-]+|\[[0-9a-fA-F:.%]+\]):[0-9]{1,5}$')]
    [string]$Endpoint,

    [Parameter(Mandatory)]
    [string]$CAPath,

    [string]$AgentPath = (Join-Path $PSScriptRoot 'opscairn-agent.exe'),
    [Security.SecureString]$EnrollmentToken,
    [string]$SmartctlPath,

    [ValidatePattern('^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$')]
    [string]$ServiceName = 'OpsCairnAgent',

    [ValidateSet('Automatic', 'Manual')]
    [string]$StartupType = 'Automatic',

    [switch]$SkipBanner,
    [switch]$DisableRemoteUpdate,
    [switch]$EnableRemoteUpdate,

    [ValidatePattern('^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$')]
    [string]$ReplaceAgentId
)

function Get-InstallText([string]$Zh, [string]$En) {
    if ($PSUICulture -like 'zh*') { return $Zh }
    return $En
}

$ErrorActionPreference = 'Stop'
if ($DisableRemoteUpdate -and $EnableRemoteUpdate) {
    throw (Get-InstallText '只能选择一种远程更新策略' 'Choose only one remote update policy.')
}

function Show-PackageStep([int]$Number, [string]$Label) {
    if ($SkipBanner) { Start-InstallStep $Number $Label }
    else { Write-Host "[$Number/3] $Label" }
}

if (-not $SkipBanner) {
    Write-Host 'OpsCairn Agent  |  Windows'
    Show-PackageStep 1 (Get-InstallText '检查本地安装文件' 'Check local installation files')
}
$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = [Security.Principal.WindowsPrincipal]::new($identity)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    throw (Get-InstallText '请以管理员身份打开 PowerShell 并运行安装命令。' 'Open an elevated PowerShell window to install the OpsCairn Agent.')
}

$port = [int]($Endpoint.Substring($Endpoint.LastIndexOf(':') + 1))
if ($port -lt 1 -or $port -gt 65535) {
    throw (Get-InstallText 'Agent 接入地址必须包含有效的 TCP 端口。' 'The Agent endpoint must include a valid TCP port.')
}
$programFiles = [Environment]::GetFolderPath([Environment+SpecialFolder]::ProgramFiles)
$directory = Join-Path $programFiles $ServiceName
if (-not $ReplaceAgentId -and ((Get-Service -Name $ServiceName -ErrorAction SilentlyContinue) -or
    (Test-Path -LiteralPath $directory))) {
    throw (Get-InstallText "服务或安装目录已存在，请先核实原安装。" "The service or installation directory already exists for $ServiceName. Inspect the existing installation before continuing.")
}

$agentSource = Get-Item -LiteralPath $AgentPath
$caSource = Get-Item -LiteralPath $CAPath
if ($agentSource -isnot [IO.FileInfo] -or $caSource -isnot [IO.FileInfo]) {
    throw (Get-InstallText '请选择可信的 Agent 可执行文件和公共 CA 文件。' 'Select a trusted Agent executable and a trusted public CA file.')
}
if ($SmartctlPath) {
    $smartctlSource = Get-Item -LiteralPath $SmartctlPath
    if ($smartctlSource -isnot [IO.FileInfo]) {
        throw (Get-InstallText '请使用可信 smartmontools 发行包中的 smartctl.exe。' 'Select the smartctl.exe file from a trusted smartmontools distribution.')
    }
}
if ($ReplaceAgentId -and (-not $EnrollmentToken -or $SmartctlPath -or $PSBoundParameters.ContainsKey('StartupType'))) {
    throw (Get-InstallText '恢复需要一次性令牌，并沿用原服务配置。' 'Recovery requires a one-time token and preserves the original service configuration.')
}
if (-not $EnrollmentToken) {
    $EnrollmentToken = Read-Host (Get-InstallText '一次性 Agent 注册令牌' 'One-time Agent enrollment token') -AsSecureString
}
if (-not $EnrollmentToken -or $EnrollmentToken.Length -eq 0) {
    throw (Get-InstallText '请输入一次性注册令牌。' 'The one-time enrollment token is required.')
}

# Windows PowerShell treats native stderr as errors, even on successful enrollment.
function Invoke-AgentEnrollment([string]$CaFile, [string]$Failure) {
    $extra = @()
    if ($ReplaceAgentId) { $extra = @('-replace-agent', $ReplaceAgentId) }
    $ErrorActionPreference = 'Continue'
    $log = & $stage '-endpoint' $Endpoint '-ca' $CaFile '-state' $state '-token' $tokenText @extra '-enroll-only' 2>&1
    if (-not $? -or $LASTEXITCODE -ne 0) {
        throw "$Failure $log"
    }
}

function New-AgentDirectoryAcl([Security.AccessControl.FileSystemRights]$LocalServiceRights) {
    $acl = [Security.AccessControl.DirectorySecurity]::new()
    $acl.SetAccessRuleProtection($true, $false)
    foreach ($account in @('S-1-5-18', 'S-1-5-32-544', 'S-1-5-19')) {
        $sid = [Security.Principal.SecurityIdentifier]::new($account)
        $rights = if ($account -eq 'S-1-5-19') { $LocalServiceRights } else { 'FullControl' }
        $rule = [Security.AccessControl.FileSystemAccessRule]::new(
            $sid, $rights, 'ContainerInherit,ObjectInherit', 'None', 'Allow'
        )
        $acl.AddAccessRule($rule)
    }
    return $acl
}

function Enable-UpdateService {
    & "$env:SystemRoot\System32\sc.exe" sidtype $ServiceName unrestricted | Out-Null
    if ($LASTEXITCODE) { throw (Get-InstallText '无法启用服务 SID' 'Could not enable the service SID.') }
    $sid = [Security.Principal.NTAccount]::new("NT SERVICE\$ServiceName").Translate([Security.Principal.SecurityIdentifier])
    $sddl = (& "$env:SystemRoot\System32\sc.exe" sdshow $ServiceName | Out-String).Trim()
    if ($LASTEXITCODE -or -not $sddl.StartsWith('D:')) { throw (Get-InstallText '无法读取服务 DACL' 'Cannot read the service DACL.') }
    $descriptor = [Security.AccessControl.RawSecurityDescriptor]::new($sddl)
    $acl = $descriptor.DiscretionaryAcl
    # SERVICE_QUERY_CONFIG | SERVICE_QUERY_STATUS | SERVICE_START
    if (-not ($acl | Where-Object { $_.SecurityIdentifier -eq $sid -and $_.AccessMask -eq 0x15 -and $_.AceQualifier -eq 'AccessAllowed' })) {
        $acl.InsertAce($acl.Count, [Security.AccessControl.CommonAce]::new('None', 'AccessAllowed', 0x15, $sid, $false, $null))
        $updated = $descriptor.GetSddlForm([Security.AccessControl.AccessControlSections]::Access)
        & "$env:SystemRoot\System32\sc.exe" sdset $ServiceName $updated | Out-Null
        if ($LASTEXITCODE) { throw (Get-InstallText '无法授予 Agent 启动服务的权限' 'Could not grant the Agent permission to start its service.') }
    }
    # Permit replacement of files, never replacement of the directory itself.
    $acl = Get-Acl -LiteralPath $bin
    $rights = 'ReadAndExecute,CreateFiles,DeleteSubdirectoriesAndFiles'
    $acl.AddAccessRule([Security.AccessControl.FileSystemAccessRule]::new($sid, $rights, 'Allow'))
    $acl.AddAccessRule([Security.AccessControl.FileSystemAccessRule]::new(
        $sid, 'Modify', 'ObjectInherit', 'InheritOnly', 'Allow'
    ))
    Set-Acl -LiteralPath $bin -AclObject $acl
}

if ($ReplaceAgentId) {
    Show-PackageStep 2 (Get-InstallText '重新接入 Panel' 'Re-enroll with Panel')
    function Assert-RecoveryPath([string]$Path, [bool]$IsDirectory, [bool]$IsState) {
        $item = Get-Item -LiteralPath $Path -Force
        if ($item.PSIsContainer -ne $IsDirectory -or ($item.Attributes -band [IO.FileAttributes]::ReparsePoint)) {
            throw (Get-InstallText "文件类型不符，或存在重解析点。  $Path" "Unexpected file type or reparse point at $Path.")
        }
        $acl = Get-Acl -LiteralPath $Path
        $trusted = @('S-1-5-18', 'S-1-5-32-544')
        if ($isManaged -and $Path.StartsWith($bin, [StringComparison]::OrdinalIgnoreCase)) {
            $trusted += [Security.Principal.NTAccount]::new("NT SERVICE\$ServiceName").Translate([Security.Principal.SecurityIdentifier]).Value
            if (-not $IsDirectory) { $trusted += 'S-1-5-19' }
        }
        $owner = $acl.GetOwner([Security.Principal.SecurityIdentifier]).Value
        if ($owner -notin $trusted -and $owner -ne $identity.User.Value) {
            throw (Get-InstallText "文件所有者与预期不符。  $Path" "Unexpected owner at $Path.")
        }
        $write = [Security.AccessControl.FileSystemRights]'Write,Delete,DeleteSubdirectoriesAndFiles,ChangePermissions,TakeOwnership'
        foreach ($rule in $acl.GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier])) {
            if ($rule.AccessControlType -eq 'Allow' -and $rule.IdentityReference.Value -notin $trusted -and
                (-not $IsState -or $rule.IdentityReference.Value -ne 'S-1-5-19') -and ($rule.FileSystemRights -band $write)) {
                throw (Get-InstallText "存在不应授予的写入权限。  $Path" "Unexpected write permission at $Path.")
            }
        }
    }

    function Get-RecoveryService {
        $entry = Get-CimInstance -ClassName Win32_Service -Filter "Name='$ServiceName'"
        if (-not $entry -or $entry.StartName -ine 'NT AUTHORITY\LocalService' -or
            $entry.ServiceType -ne 'Own Process' -or $entry.PathName -cne $commandLine -or
            $entry.State -notin @('Running', 'Stopped')) {
            throw (Get-InstallText '无法核实原 LocalService 安装或其 Panel 接入地址。' 'The original standard LocalService installation or its Panel endpoint could not be verified.')
        }
        return $entry
    }

    $agent = Join-Path $directory 'opscairn-agent.exe'
    $stateDirectory = Join-Path $directory 'state'
    $state = Join-Path $stateDirectory 'agent-state.json'
    $commandLine = '"{0}" -windows-service {1} -endpoint "{2}" -state "{3}"' -f $agent, $ServiceName, $Endpoint, $state
    $bin = Join-Path $directory 'bin'
    $current = Get-CimInstance -ClassName Win32_Service -Filter "Name='$ServiceName'"
    $isManaged = $current -and $current.PathName.StartsWith(('"' + $bin + '\'), [StringComparison]::OrdinalIgnoreCase)
    Assert-RecoveryPath $directory $true $false
    if ($isManaged) {
        Assert-RecoveryPath $bin $true $false
        $agent = Join-Path $bin 'opscairn-agent.exe'
        $commandLine = '"{0}" -windows-service {1} -endpoint "{2}" -state "{3}"' -f $agent, $ServiceName, $Endpoint, $state
        if ($current.PathName -ceq ($commandLine + ' --disable-remote-update')) {
            $commandLine += ' --disable-remote-update'
        }
    }
    Assert-RecoveryPath $agent $false $false
    Assert-RecoveryPath $stateDirectory $true $true
    $entry = Get-RecoveryService
    $service = Get-Service -Name $ServiceName

    # Share the updater's exclusive installation lock and stage only in the protected program directory.
    $lockPath = Join-Path $directory '.opscairn-update.lock'
    if (Test-Path -LiteralPath $lockPath) {
        Assert-RecoveryPath $lockPath $false $false
    }
    $lock = [IO.File]::Open($lockPath, 'OpenOrCreate', 'Write', 'None')
    $stage = Join-Path $directory ('opscairn-recovery-' + [Guid]::NewGuid().ToString('N') + '.exe')
    try {
        $sourceStream = [IO.File]::OpenRead($agentSource.FullName)
        try {
            $stageStream = [IO.File]::Open($stage, 'CreateNew', 'Write', 'None')
            try {
                $sourceStream.CopyTo($stageStream)
            } finally {
                $stageStream.Dispose()
            }
        } finally {
            $sourceStream.Dispose()
        }
        Push-Location -LiteralPath $PSHOME
        try {
            $secret = [Runtime.InteropServices.Marshal]::SecureStringToBSTR($EnrollmentToken)
            try {
                $tokenText = [Runtime.InteropServices.Marshal]::PtrToStringBSTR($secret)
                & $stage '-state' $state '-token' $tokenText '-check-replacement' $ReplaceAgentId | Out-Null
                if ($LASTEXITCODE -ne 0) {
                    throw (Get-InstallText '恢复前的本地检查未通过，未尝试注册。' 'The local recovery preflight failed. No registration was attempted.')
                }
                $currentEntry = Get-RecoveryService
                if ($currentEntry.StartMode -ne $entry.StartMode -or $currentEntry.ProcessId -ne $entry.ProcessId) {
                    throw (Get-InstallText '原 Agent 服务在校验过程中发生了变化。' 'The original Agent service changed during validation.')
                }
                if ($currentEntry.State -eq 'Running') {
                    Stop-Service -InputObject $service
                    $service.WaitForStatus('Stopped', [TimeSpan]::FromSeconds(30))
                }
                Invoke-AgentEnrollment $caSource.FullName (Get-InstallText '恢复未确认，请先核实 Panel 和本地身份，再签发新命令。' 'Recovery was not confirmed. Check Panel and the local identity before issuing a new command.')
            } finally {
                $tokenText = $null
                [Runtime.InteropServices.Marshal]::ZeroFreeBSTR($secret)
            }
        } finally {
            Pop-Location
        }
        if ($isManaged -and ($DisableRemoteUpdate -or $EnableRemoteUpdate)) {
            $commandLine = $commandLine -replace ' --disable-remote-update$', ''
            if ($DisableRemoteUpdate) { $commandLine += ' --disable-remote-update' }
            $result = Invoke-CimMethod -InputObject $entry -MethodName Change -Arguments @{ PathName = $commandLine }
            if ($result.ReturnValue) { throw (Get-InstallText '无法更改远程更新策略' 'Could not change the remote update policy.') }
            $policyFile = Join-Path $directory 'disable-remote-update'
            if ($DisableRemoteUpdate) { [IO.File]::WriteAllBytes($policyFile, [byte[]]@()) }
            elseif (Test-Path -LiteralPath $policyFile) { Remove-Item -LiteralPath $policyFile }
        }
        Show-PackageStep 3 (Get-InstallText '启动原服务' 'Start existing service')
        Start-Service -InputObject $service
        $service.WaitForStatus('Running', [TimeSpan]::FromSeconds(20))
        $processId = (Get-RecoveryService).ProcessId
        Start-Sleep -Seconds 2
        $currentEntry = Get-RecoveryService
        if (-not $processId -or $currentEntry.ProcessId -ne $processId -or $currentEntry.State -ne 'Running') {
            throw (Get-InstallText '新身份已保存，但原服务未能持续运行，请核实服务状态和 Panel。' 'The new identity was saved but the original service did not stay running. Check the service and Panel.')
        }
        if ($SkipBanner) { Stop-InstallStep }
        Write-Output (Get-InstallText '[完成] 已重新接入，服务已启动' '[OK] Agent re-enrolled and running')
    } finally {
        try {
            if (Test-Path -LiteralPath $stage) {
                Remove-Item -LiteralPath $stage -Force -ErrorAction Continue
            }
        } finally {
            $lock.Dispose()
        }
    }
    return
}

Show-PackageStep 2 (Get-InstallText '注册 Agent' 'Enroll Agent')
# Only the dedicated service SID gets access to modify program files, and
# only after enrollment finishes. Never execute the writable image elevated.
[IO.Directory]::CreateDirectory($directory, (New-AgentDirectoryAcl 'ReadAndExecute')) | Out-Null
$registrationAttempted = $false
try {
    $bin = Join-Path $directory 'bin'
    [IO.Directory]::CreateDirectory($bin) | Out-Null
    $agent = Join-Path $bin 'opscairn-agent.exe'
    $stage = Join-Path $directory 'opscairn-enroll.exe'
    [IO.File]::WriteAllBytes((Join-Path $directory '.opscairn-update.lock'), [byte[]]@())
    $ca = Join-Path $directory 'controlplane-ca.pem'
    $stateDirectory = Join-Path $directory 'state'
    [IO.Directory]::CreateDirectory($stateDirectory, (New-AgentDirectoryAcl 'Modify')) | Out-Null
    $state = Join-Path $stateDirectory 'agent-state.json'
    Copy-Item -LiteralPath $agentSource.FullName -Destination $stage
    Copy-Item -LiteralPath $caSource.FullName -Destination $ca
    if ($SmartctlPath) {
        Copy-Item -LiteralPath $smartctlSource.FullName -Destination (Join-Path $bin 'smartctl.exe')
        $driveDB = Join-Path $smartctlSource.DirectoryName 'drivedb.h'
        if (Test-Path -LiteralPath $driveDB -PathType Leaf) {
            Copy-Item -LiteralPath $driveDB -Destination (Join-Path $bin 'drivedb.h')
        }
    }

    $registrationAttempted = $true
    $secret = [Runtime.InteropServices.Marshal]::SecureStringToBSTR($EnrollmentToken)
    try {
        $tokenText = [Runtime.InteropServices.Marshal]::PtrToStringBSTR($secret)
        Invoke-AgentEnrollment $ca (Get-InstallText 'Agent 注册失败，请先核实 Panel，再签发或使用新令牌。' 'Agent enrollment failed. Check the Panel before issuing or trying another token.')
    } finally {
        $tokenText = $null
        [Runtime.InteropServices.Marshal]::ZeroFreeBSTR($secret)
    }

    Show-PackageStep 3 (Get-InstallText '配置并启动服务' 'Configure and start service')
    $commandLine = '"{0}" -windows-service {1} -endpoint "{2}" -state "{3}"' -f $agent, $ServiceName, $Endpoint, $state
    [IO.File]::Move($stage, $agent)
    if ($DisableRemoteUpdate) { $commandLine += ' --disable-remote-update' }
    $serviceCredential = [Management.Automation.PSCredential]::new(
        'NT AUTHORITY\LocalService', [Security.SecureString]::new()
    )
    New-Service -Name $ServiceName -DisplayName 'OpsCairn Agent' -Description 'OpsCairn host Agent' `
        -BinaryPathName $commandLine -StartupType $StartupType -Credential $serviceCredential | Out-Null
    Enable-UpdateService
    Start-Service -Name $ServiceName
    (Get-Service -Name $ServiceName).WaitForStatus('Running', [TimeSpan]::FromSeconds(20))
    if ($SkipBanner) { Stop-InstallStep }
    if ($SkipBanner -and $installUI.Active) {
        Write-Host ''
        Write-Output (Get-InstallText ' Agent 安装成功！' ' Agent installed successfully!')
    } else {
        Write-Output (Get-InstallText '[完成] Agent 服务已启动' '[OK] Agent service started')
    }
} catch {
    if ($SkipBanner) { Stop-InstallStep -Failed }
    if (-not $registrationAttempted) {
        Remove-Item -LiteralPath $directory -Recurse -Force
    } else {
        Write-Warning (Get-InstallText "受保护的安装目录已保留在 $directory，请先核实原注册和服务状态再重试。" "The protected installation directory was preserved at $directory. Verify the original registration and service state before retrying.")
    }
    throw
}
