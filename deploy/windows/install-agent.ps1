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

    [switch]$DisableRemoteUpdate,
    [switch]$EnableRemoteUpdate,

    [ValidatePattern('^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$')]
    [string]$ReplaceAgentId
)

$ErrorActionPreference = 'Stop'
if ($DisableRemoteUpdate -and $EnableRemoteUpdate) {
    throw 'Choose only one remote update policy.'
}

$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = [Security.Principal.WindowsPrincipal]::new($identity)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    throw 'Open an elevated PowerShell window to install the OpsCairn Agent. 请以管理员身份打开 PowerShell 并运行安装命令。'
}

$port = [int]($Endpoint.Substring($Endpoint.LastIndexOf(':') + 1))
if ($port -lt 1 -or $port -gt 65535) {
    throw 'The Agent endpoint must include a valid TCP port. Agent 接入地址必须包含有效的 TCP 端口。'
}
$programFiles = [Environment]::GetFolderPath([Environment+SpecialFolder]::ProgramFiles)
$directory = Join-Path $programFiles $ServiceName
if (-not $ReplaceAgentId -and ((Get-Service -Name $ServiceName -ErrorAction SilentlyContinue) -or
    (Test-Path -LiteralPath $directory))) {
    throw "The service or installation directory already exists for $ServiceName. Inspect the existing installation before continuing. 服务或安装目录已存在，请先核实原安装。"
}

$agentSource = Get-Item -LiteralPath $AgentPath
$caSource = Get-Item -LiteralPath $CAPath
if ($agentSource -isnot [IO.FileInfo] -or $caSource -isnot [IO.FileInfo]) {
    throw 'Select a trusted Agent executable and a trusted public CA file. 请选择可信的 Agent 可执行文件和公共 CA 文件。'
}
if ($SmartctlPath) {
    $smartctlSource = Get-Item -LiteralPath $SmartctlPath
    if ($smartctlSource -isnot [IO.FileInfo]) {
        throw 'Select the smartctl.exe file from a trusted smartmontools distribution. 请使用可信 smartmontools 发行包中的 smartctl.exe。'
    }
}
if ($ReplaceAgentId -and (-not $EnrollmentToken -or $SmartctlPath -or $PSBoundParameters.ContainsKey('StartupType'))) {
    throw 'Recovery requires a one-time token and preserves the original service configuration. 恢复需要一次性令牌，并沿用原服务配置。'
}
if (-not $EnrollmentToken) {
    $EnrollmentToken = Read-Host 'One-time Agent enrollment token / 一次性 Agent 注册令牌' -AsSecureString
}
if (-not $EnrollmentToken -or $EnrollmentToken.Length -eq 0) {
    throw 'The one-time enrollment token is required. 请输入一次性注册令牌。'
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
    if ($LASTEXITCODE) { throw 'Could not enable the service SID.' }
    $sid = [Security.Principal.NTAccount]::new("NT SERVICE\$ServiceName").Translate([Security.Principal.SecurityIdentifier])
    $sddl = (& "$env:SystemRoot\System32\sc.exe" sdshow $ServiceName | Out-String).Trim()
    if ($LASTEXITCODE -or -not $sddl.StartsWith('D:')) { throw 'Cannot read the service DACL.' }
    $descriptor = [Security.AccessControl.RawSecurityDescriptor]::new($sddl)
    $acl = $descriptor.DiscretionaryAcl
    # SERVICE_QUERY_CONFIG | SERVICE_QUERY_STATUS | SERVICE_START
    if (-not ($acl | Where-Object { $_.SecurityIdentifier -eq $sid -and $_.AccessMask -eq 0x15 -and $_.AceQualifier -eq 'AccessAllowed' })) {
        $acl.InsertAce($acl.Count, [Security.AccessControl.CommonAce]::new('None', 'AccessAllowed', 0x15, $sid, $false, $null))
        $updated = $descriptor.GetSddlForm([Security.AccessControl.AccessControlSections]::Access)
        & "$env:SystemRoot\System32\sc.exe" sdset $ServiceName $updated | Out-Null
        if ($LASTEXITCODE) { throw 'Could not grant the Agent permission to start its service.' }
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
    Write-Host "`n恢复 Agent 身份并检查原服务 / Recovering the Agent identity and checking the original service"
    function Assert-RecoveryPath([string]$Path, [bool]$IsDirectory, [bool]$IsState) {
        $item = Get-Item -LiteralPath $Path -Force
        if ($item.PSIsContainer -ne $IsDirectory -or ($item.Attributes -band [IO.FileAttributes]::ReparsePoint)) {
            throw "Unexpected file type or reparse point at $Path. 文件类型不符，或存在重解析点。"
        }
        $acl = Get-Acl -LiteralPath $Path
        $trusted = @('S-1-5-18', 'S-1-5-32-544')
        if ($isManaged -and $Path.StartsWith($bin, [StringComparison]::OrdinalIgnoreCase)) {
            $trusted += [Security.Principal.NTAccount]::new("NT SERVICE\$ServiceName").Translate([Security.Principal.SecurityIdentifier]).Value
            if (-not $IsDirectory) { $trusted += 'S-1-5-19' }
        }
        $owner = $acl.GetOwner([Security.Principal.SecurityIdentifier]).Value
        if ($owner -notin $trusted -and $owner -ne $identity.User.Value) {
            throw "Unexpected owner at $Path. 文件所有者与预期不符。"
        }
        $write = [Security.AccessControl.FileSystemRights]'Write,Delete,DeleteSubdirectoriesAndFiles,ChangePermissions,TakeOwnership'
        foreach ($rule in $acl.GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier])) {
            if ($rule.AccessControlType -eq 'Allow' -and $rule.IdentityReference.Value -notin $trusted -and
                (-not $IsState -or $rule.IdentityReference.Value -ne 'S-1-5-19') -and ($rule.FileSystemRights -band $write)) {
                throw "Unexpected write permission at $Path. 存在不应授予的写入权限。"
            }
        }
    }

    function Get-RecoveryService {
        $entry = Get-CimInstance -ClassName Win32_Service -Filter "Name='$ServiceName'"
        if (-not $entry -or $entry.StartName -ine 'NT AUTHORITY\LocalService' -or
            $entry.ServiceType -ne 'Own Process' -or $entry.PathName -cne $commandLine -or
            $entry.State -notin @('Running', 'Stopped')) {
            throw 'The original standard LocalService installation or its Panel endpoint could not be verified. 无法核实原 LocalService 安装或其 Panel 接入地址。'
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
                & $stage '-state' $state '-token' $tokenText '-check-replacement' $ReplaceAgentId
                if ($LASTEXITCODE -ne 0) {
                    throw 'The local recovery preflight failed. No registration was attempted. 恢复前的本地检查未通过，未尝试注册。'
                }
                $currentEntry = Get-RecoveryService
                if ($currentEntry.StartMode -ne $entry.StartMode -or $currentEntry.ProcessId -ne $entry.ProcessId) {
                    throw 'The original Agent service changed during validation. 原 Agent 服务在校验过程中发生了变化。'
                }
                if ($currentEntry.State -eq 'Running') {
                    Stop-Service -InputObject $service
                    $service.WaitForStatus('Stopped', [TimeSpan]::FromSeconds(30))
                }
                & $stage '-endpoint' $Endpoint '-ca' $caSource.FullName '-state' $state '-token' $tokenText '-replace-agent' $ReplaceAgentId '-enroll-only'
                if ($LASTEXITCODE -ne 0) {
                    throw 'Recovery was not confirmed. Check Panel and the local identity before issuing a new command. 恢复未确认，请先核实 Panel 和本地身份，再签发新命令。'
                }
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
            if ($result.ReturnValue) { throw 'Could not change the remote update policy.' }
            $policyFile = Join-Path $directory 'disable-remote-update'
            if ($DisableRemoteUpdate) { [IO.File]::WriteAllBytes($policyFile, [byte[]]@()) }
            elseif (Test-Path -LiteralPath $policyFile) { Remove-Item -LiteralPath $policyFile }
        }
        Start-Service -InputObject $service
        $service.WaitForStatus('Running', [TimeSpan]::FromSeconds(20))
        $processId = (Get-RecoveryService).ProcessId
        Start-Sleep -Seconds 2
        $currentEntry = Get-RecoveryService
        if (-not $processId -or $currentEntry.ProcessId -ne $processId -or $currentEntry.State -ne 'Running') {
            throw 'The new identity was saved but the original service did not stay running. Check the service and Panel. 新身份已保存，但原服务未能持续运行，请核实服务状态和 Panel。'
        }
        Write-Host "`n----------------------------------------"
        Write-Output "Restarted the original $ServiceName service. Verify the original asset is online in OpsCairn."
        Write-Host '已重新启动原服务，请在 Panel 核实原资产在线。'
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

Write-Host "`n注册 Agent 并配置 Windows 服务 / Enrolling the Agent and configuring the Windows service"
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
        & $stage '-endpoint' $Endpoint '-ca' $ca '-state' $state '-token' $tokenText '-enroll-only'
        if ($LASTEXITCODE -ne 0) {
            throw 'Agent enrollment failed. Check the Panel before issuing or trying another token. Agent 注册失败，请先核实 Panel，再签发或使用新令牌。'
        }
    } finally {
        $tokenText = $null
        [Runtime.InteropServices.Marshal]::ZeroFreeBSTR($secret)
    }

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
    Write-Host "`n----------------------------------------"
    Write-Output "Installed and started $ServiceName. Verify the Agent is online in OpsCairn."
    Write-Host '服务已安装并启动，请在 Panel 核实 Agent 在线。'
} catch {
    if (-not $registrationAttempted) {
        Remove-Item -LiteralPath $directory -Recurse -Force
    } else {
        Write-Warning "The protected installation directory was preserved at $directory. Verify the original registration and service state before retrying. 受保护的安装目录已保留，请先核实原注册和服务状态再重试。"
    }
    throw
}
