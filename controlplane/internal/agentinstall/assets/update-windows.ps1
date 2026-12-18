[CmdletBinding()]
param(
    [Parameter(Mandatory)]
    [ValidatePattern('^https?://')]
    [string]$Server,

    [Parameter(Mandatory)]
    [Guid]$ExpectedAgentId,

    [Parameter(Mandatory)]
    [string]$FromVersion,

    [Parameter(Mandatory)]
    [ValidateSet('amd64', 'arm64')]
    [string]$Architecture,

    [ValidatePattern('^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$')]
    [string]$ServiceName = 'OpsCairnAgent',

    [switch]$DisableRemoteUpdate,
    [switch]$EnableRemoteUpdate,

    [switch]$Force
)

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

function Test-ReleaseUpdate([string]$Target, [string]$Current, [bool]$AllowForce) {
    $pattern = '\Av(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-rc\.(0|[1-9][0-9]*))?\z'
    $to = [regex]::Match($Target, $pattern)
    $from = [regex]::Match($Current, $pattern)
    if (-not $to.Success -or -not $from.Success) { return $false }
    if ($AllowForce) { return $true }
    for ($i = 1; $i -le 4; $i++) {
        $a = $to.Groups[$i].Value
        $b = $from.Groups[$i].Value
        if ($a -ceq $b) { continue }
        if ($a.Length -eq 0) { return $true }
        if ($b.Length -eq 0) { return $false }
        if ($a.Length -ne $b.Length) { return $a.Length -gt $b.Length }
        return [string]::CompareOrdinal($a, $b) -gt 0
    }
    return $false
}

# @INSTALL_OUTPUT@
$ProgressPreference = 'SilentlyContinue'
$ErrorActionPreference = 'Stop'
if ($DisableRemoteUpdate -and $EnableRemoteUpdate) {
    throw (Get-InstallText '只能选择一种远程更新策略' 'Choose only one remote update policy.')
}

if ($PSVersionTable.PSEdition -ne 'Desktop' -or $PSVersionTable.PSVersion -lt [Version]'5.1' -or -not [Environment]::Is64BitProcess) {
    throw (Get-InstallText '请使用原生 64 位 Windows PowerShell 5.1' 'Run this command in native 64-bit Windows PowerShell 5.1.')
}
$operatorIdentity = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = [Security.Principal.WindowsPrincipal]::new($operatorIdentity)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    throw (Get-InstallText '请以管理员身份运行 Windows PowerShell' 'Open an elevated Windows PowerShell window to update the OpsCairn Agent.')
}
$ToVersion = '@AGENT_VERSION@'
if ($Architecture -eq 'amd64') {
    $asset = '@AGENT_AMD64@'
    $PackageSha256 = '@SHA_AMD64@'
} else {
    $asset = '@AGENT_ARM64@'
    $PackageSha256 = '@SHA_ARM64@'
}
$PackageUri = $Server.TrimEnd('/') + '/api/agent/artifacts/' + $asset
if ($ExpectedAgentId -eq [Guid]::Empty -or -not (Test-ReleaseUpdate $ToVersion $FromVersion $Force.IsPresent)) {
    throw (Get-InstallText 'Agent ID 或版本与更新命令不符' 'The Agent ID or release does not match this update command.')
}
$processor = Get-CimInstance -ClassName Win32_Processor | Select-Object -First 1
if (($Architecture -eq 'amd64' -and $processor.Architecture -ne 9) -or
    ($Architecture -eq 'arm64' -and $processor.Architecture -ne 12)) {
    throw (Get-InstallText '更新包架构与本机不符' 'The update architecture does not match this Windows host.')
}

function Get-PlainItem([string]$Path, [bool]$Directory) {
    $item = Get-Item -LiteralPath $Path -Force
    if ($item.PSIsContainer -ne $Directory -or ($item.Attributes -band [IO.FileAttributes]::ReparsePoint)) {
        throw (Get-InstallText "文件类型不符，或存在重解析点。  $Path" "Unexpected file type or reparse point at $Path.")
    }
    return $item
}

function Assert-ProtectedProgramPath([string]$Path, [switch]$ServiceFiles) {
    $acl = Get-Acl -LiteralPath $Path
    $trusted = @('S-1-5-18', 'S-1-5-32-544')
    $owner = $acl.GetOwner([Security.Principal.SecurityIdentifier]).Value
    # Older installers let Windows use the installing administrator as owner.
    # Only that same elevated administrator may update such a legacy layout.
    if ($owner -notin $trusted -and $owner -ne $operatorIdentity.User.Value) {
        throw (Get-InstallText "程序路径所有者不符。  $Path" "The program path is not owned by Administrators, SYSTEM, or the current administrator: $Path.")
    }
    if ($ServiceFiles) {
        $trusted += [Security.Principal.NTAccount]::new("NT SERVICE\$ServiceName").Translate([Security.Principal.SecurityIdentifier]).Value
    }
    $write = [Security.AccessControl.FileSystemRights]'Write,Delete,DeleteSubdirectoriesAndFiles,ChangePermissions,TakeOwnership'
    foreach ($rule in $acl.GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier])) {
        if ($rule.AccessControlType -eq 'Allow' -and $rule.IdentityReference.Value -notin $trusted -and
            ($rule.FileSystemRights -band $write)) {
            throw (Get-InstallText "程序路径存在额外写入权限。  $Path" "The program path grants write access outside Administrators and SYSTEM: $Path.")
        }
    }
}

function Get-ExpectedService {
    $entry = Get-CimInstance -ClassName Win32_Service -Filter "Name='$ServiceName'"
    if (-not $entry -or $entry.StartName -ine 'NT AUTHORITY\LocalService' -or $entry.ServiceType -ne 'Own Process') {
        throw (Get-InstallText '未找到标准 LocalService 安装，请使用原部署方式更新' 'The expected LocalService installation was not found. Use the original deployment method for custom installations.')
    }
    $endpointPattern = '(?:[a-zA-Z0-9._-]+|\[[0-9a-fA-F:.%]+\]):[0-9]{1,5}'
    $pattern = '^"' + [Regex]::Escape($agent) + '" -windows-service ' + [Regex]::Escape($ServiceName) +
        ' -endpoint "' + $endpointPattern + '" -state "' + [Regex]::Escape($state) + '"( --disable-remote-update)?$'
    if ($entry.PathName -inotmatch $pattern) {
        throw (Get-InstallText '服务命令或安装目录与标准安装不符' 'The service command line or installation directory differs from the standard layout.')
    }
    return $entry
}

function Assert-LocalIdentity {
    [void](Get-PlainItem $stateDirectory $true)
    foreach ($name in @('agent-state.json', 'agent-state-client-cert.pem', 'agent-state-client-key.pem', 'agent-state-ca.pem')) {
        $item = Get-PlainItem (Join-Path $stateDirectory $name) $false
        if ($item.Length -lt 1 -or $item.Length -gt 1MB) {
            throw (Get-InstallText '本地 Agent 身份不完整或无效' 'The local Agent identity is incomplete or invalid.')
        }
    }
    try {
        $identity = [IO.File]::ReadAllText($state) | ConvertFrom-Json -ErrorAction Stop
    } catch {
        throw (Get-InstallText '无法读取本地 Agent 身份' 'Could not read the local Agent identity.')
    }
    if ($identity.agent_id -cne $ExpectedAgentId.ToString() -or -not $identity.credential) {
        throw (Get-InstallText '本地身份与 Panel 所选 Agent 不符' 'The local identity does not match the Agent selected in Panel.')
    }
}

function Assert-AgentVersion([string]$Path, [string]$Expected) {
    Push-Location -LiteralPath $PSHOME
    try {
        $actual = & $Path '-version'
        if ($LASTEXITCODE -ne 0 -or @($actual).Count -ne 1 -or $actual -cne $Expected) {
            throw (Get-InstallText '本机 Agent 版本与 Panel 所选版本不符' 'The Agent executable version differs from the version selected in Panel.')
        }
    } finally {
        Pop-Location
    }
}

function Start-CheckedService {
    $service.Refresh()
    if ($service.Status -ne 'Running') {
        Start-Service -InputObject $service
        $service.WaitForStatus('Running', [TimeSpan]::FromSeconds(20))
    }
    $processId = (Get-ExpectedService).ProcessId
    Start-Sleep -Seconds 2
    $entry = Get-ExpectedService
    if (-not $processId -or $entry.ProcessId -ne $processId -or $entry.State -ne 'Running') {
        throw (Get-InstallText 'Agent 服务启动后退出' 'The Agent service did not remain running after startup.')
    }
}

Show-AgentBanner "$FromVersion -> $ToVersion" $Architecture
$programFiles = [Environment]::GetFolderPath([Environment+SpecialFolder]::ProgramFiles)
$directory = Join-Path $programFiles $ServiceName
$bin = Join-Path $directory 'bin'
$legacy = Join-Path $directory 'opscairn-agent.exe'
$managed = Join-Path $bin 'opscairn-agent.exe'
$agent = $legacy
$originalEntry = Get-CimInstance -ClassName Win32_Service -Filter "Name='$ServiceName'"
if ($originalEntry -and $originalEntry.PathName.StartsWith(('"' + $managed + '" '), [StringComparison]::OrdinalIgnoreCase)) {
    [void](Get-PlainItem $bin $true)
    Assert-ProtectedProgramPath $bin -ServiceFiles
    $agent = $managed
}
$originalAgent = $agent
$stateDirectory = Join-Path $directory 'state'
$state = Join-Path $stateDirectory 'agent-state.json'
[void](Get-PlainItem $programFiles $true)
[void](Get-PlainItem $directory $true)
[void](Get-PlainItem $agent $false)
Assert-ProtectedProgramPath $directory
if ($agent -eq $legacy) { Assert-ProtectedProgramPath $agent }
$oldEntry = Get-ExpectedService
if ($oldEntry.State -ne 'Running') {
    throw (Get-InstallText '请先启动原 Agent 服务' 'The original Agent service must be running to update it.')
}

$lockPath = Join-Path $directory '.opscairn-update.lock'
# The empty lock file may outlive PowerShell. The exclusive handle, rather
# than creating or deleting the path, serializes updates and releases on exit.
if (Test-Path -LiteralPath $lockPath) {
    [void](Get-PlainItem $lockPath $false)
}
$lock = [IO.File]::Open($lockPath, 'OpenOrCreate', 'Write', 'None')
$suffix = [Guid]::NewGuid().ToString('N')
$stage = Join-Path $directory ("opscairn-update-" + $suffix + '.exe')
$backup = Join-Path $directory ("opscairn-backup-" + $suffix + '.exe')
$service = Get-Service -Name $ServiceName
$stopAttempted = $false
$committed = $false
try {
    Start-InstallStep 1 (Get-InstallText '核对身份和服务配置' 'Verify identity and service configuration')
    Assert-LocalIdentity
    $oldHash = (Get-FileHash -LiteralPath $agent -Algorithm SHA256).Hash
    if ($agent -eq $legacy) {
        Assert-AgentVersion $agent $FromVersion
    } else {
        # Never execute service-writable files as Administrator.
        $observation = Get-PlainItem (Join-Path $bin 'installed.txt') $false
        if ($observation.Length -gt 512 -or [IO.File]::ReadAllText($observation.FullName) -ine "$FromVersion $oldHash") {
            throw (Get-InstallText '当前 Agent 版本或摘要已变化' 'The active Agent version or digest changed.')
        }
        if (Test-Path -LiteralPath (Join-Path $bin 'update-state.json')) {
            throw (Get-InstallText '远程更新尚未完成，请先核实更新状态' 'A remote update is pending. Verify it before continuing.')
        }
    }

    Stop-InstallStep
    Write-Host (Get-InstallText ' 下载 Agent 安装包' ' Download Agent package')
    if (-not [Console]::IsOutputRedirected) { $ProgressPreference = 'Continue' }
    $response = Invoke-WebRequest -UseBasicParsing -MaximumRedirection 0 -Uri $PackageUri
    $ProgressPreference = 'SilentlyContinue'
    Start-InstallStep 2 (Get-InstallText '校验安装包' 'Verify package')
    $archiveStream = $response.RawContentStream
    $archiveStream.Position = 0
    $sha = [Security.Cryptography.SHA256]::Create()
    try {
        $digest = [BitConverter]::ToString($sha.ComputeHash($archiveStream)).Replace('-', '')
    } finally {
        $sha.Dispose()
    }
    if ($digest -ine $PackageSha256) {
        throw (Get-InstallText '更新包 SHA-256 校验失败' 'Agent update package SHA-256 mismatch.')
    }

    Add-Type -AssemblyName System.IO.Compression
    $archiveStream.Position = 0
    $archive = [IO.Compression.ZipArchive]::new($archiveStream, 'Read')
    try {
        $entries = @($archive.Entries | Where-Object { $_.FullName -ceq 'opscairn-agent.exe' })
        if ($entries.Count -ne 1 -or $entries[0].Length -lt 1 -or $entries[0].Length -gt 128MB) {
            throw (Get-InstallText '更新包应只包含一个受支持的 Agent 程序' 'The verified ZIP does not contain exactly one supported Agent executable.')
        }
        $inputStream = $entries[0].Open()
        try {
            $outputStream = [IO.File]::Open($stage, 'CreateNew', 'Write', 'None')
            try {
                $inputStream.CopyTo($outputStream)
                $outputStream.Flush($true)
            } finally {
                $outputStream.Dispose()
            }
        } finally {
            $inputStream.Dispose()
        }
    } finally {
        $archive.Dispose()
    }
    Assert-AgentVersion $stage $ToVersion
    $revision = $null
    try { $revision = & $stage '--service-template-version' 2>$null } catch {}
    $newLayout = ($revision -ceq '2')
    $disabled = $DisableRemoteUpdate -or (-not $EnableRemoteUpdate -and
        ($oldEntry.PathName.EndsWith(' --disable-remote-update') -or (Test-Path -LiteralPath (Join-Path $directory 'disable-remote-update'))))
    $target = if ($newLayout) { $managed } else { $legacy }
    $newCommand = $oldEntry.PathName.Replace($agent, $target) -replace ' --disable-remote-update$', ''
    if ($newLayout -and $disabled) { $newCommand += ' --disable-remote-update' }

    $entry = Get-ExpectedService
    if ($entry.State -ne 'Running' -or $entry.ProcessId -ne $oldEntry.ProcessId -or $entry.PathName -cne $oldEntry.PathName -or
        (Get-FileHash -LiteralPath $agent -Algorithm SHA256).Hash -ne $oldHash) {
        throw (Get-InstallText '校验期间原 Agent 服务已变化' 'The original Agent service changed during validation.')
    }
    Assert-LocalIdentity
    Start-InstallStep 3 (Get-InstallText '替换程序并重启服务' 'Replace executable and restart service')
    $stopAttempted = $true
    Stop-Service -InputObject $service
    $service.WaitForStatus('Stopped', [TimeSpan]::FromSeconds(30))
    if ($target -eq $agent) {
        [IO.File]::Replace($stage, $agent, $backup)
    } else {
        if ($newLayout -and -not (Test-Path -LiteralPath $bin)) {
            [IO.Directory]::CreateDirectory($bin) | Out-Null
            foreach ($tool in @('smartctl.exe', 'drivedb.h')) {
                $source = Join-Path $directory $tool
                if (Test-Path -LiteralPath $source) { Copy-Item -LiteralPath $source -Destination $bin }
            }
        }
        if ($newLayout) {
            [void](Get-PlainItem $bin $true)
            Assert-ProtectedProgramPath $bin -ServiceFiles
        }
        if (Test-Path -LiteralPath $target) { throw (Get-InstallText '新服务路径下已存在其他文件' 'Found an unexpected file at the new service path.') }
        [IO.File]::Move($stage, $target)
        $agent = $target
        if ($newLayout) { Enable-UpdateService }
    }
    if ($newCommand -cne $oldEntry.PathName) {
        $result = Invoke-CimMethod -InputObject $oldEntry -MethodName Change -Arguments @{ PathName = $newCommand }
        if ($result.ReturnValue) { throw (Get-InstallText '无法更新服务配置' 'Could not update the service configuration.') }
    }
    Start-CheckedService
    $policyFile = Join-Path $directory 'disable-remote-update'
    if ($disabled) { [IO.File]::WriteAllBytes($policyFile, [byte[]]@()) }
    elseif (Test-Path -LiteralPath $policyFile) { Remove-Item -LiteralPath $policyFile }
    if ($agent -ne $originalAgent) { Remove-Item -LiteralPath $originalAgent -ErrorAction Continue }
    $committed = $true
    Stop-InstallStep
    Write-Output (Get-InstallText "[完成] Agent 已更新至 $ToVersion，服务已启动" "[OK] Agent updated to $ToVersion and running")
} catch {
    Stop-InstallStep -Failed
    if ($stopAttempted) {
        try {
            $service.Refresh()
            if ($service.Status -ne 'Stopped') {
                Stop-Service -InputObject $service
                $service.WaitForStatus('Stopped', [TimeSpan]::FromSeconds(30))
            }
            $result = Invoke-CimMethod -InputObject $oldEntry -MethodName Change -Arguments @{ PathName = $oldEntry.PathName }
            if ($result.ReturnValue) { throw (Get-InstallText '无法恢复服务配置' 'Could not restore the service configuration.') }
            if ($agent -ne $originalAgent) {
                Remove-Item -LiteralPath $agent
                $agent = $originalAgent
            }
            if (Test-Path -LiteralPath $backup -PathType Leaf) {
                if (Test-Path -LiteralPath $agent -PathType Leaf) {
                    [IO.File]::Replace($backup, $agent, [NullString]::Value)
                } else {
                    [IO.File]::Move($backup, $agent)
                }
            }
            if ((Get-FileHash -LiteralPath $agent -Algorithm SHA256).Hash -ne $oldHash) {
                throw (Get-InstallText '无法确认旧版程序' 'The old executable could not be confirmed.')
            }
            Start-CheckedService
            Write-Host (Get-InstallText '[回滚] 已恢复原服务' '[Rollback] Previous service restored')
        } catch {
            throw (Get-InstallText "更新失败，无法确认回滚，请检查服务和目录 $directory" "Agent update failed and rollback could not be confirmed. Inspect the service and protected directory: $directory.")
        }
    }
    throw
} finally {
    Stop-InstallStep -Failed
    try {
        if ($committed -and (Test-Path -LiteralPath $backup)) {
            Remove-Item -LiteralPath $backup -Force -ErrorAction Continue
        }
        if (Test-Path -LiteralPath $stage) {
            Remove-Item -LiteralPath $stage -Force -ErrorAction Continue
        }
    } finally {
        $lock.Dispose()
    }
}
