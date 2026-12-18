function Get-InstallText([string]$Zh, [string]$En) {
    if ($PSUICulture -like 'zh*') { return $Zh }
    return $En
}

# Shared with the ZIP installer in the child script scope.
$installUI = @{ Active = $false; Label = ''; Spinner = $null }

function Show-AgentBanner([string]$Release, [string]$Arch) {
    if (-not $Release) { $Release = 'dev' }
    if ($Host.Name -ne 'ConsoleHost' -or [Console]::IsOutputRedirected -or
        $env:TERM -eq 'dumb' -or [Console]::WindowWidth -lt 52) {
        Write-Host "OpsCairn Agent  $Release  |  Windows / $Arch  |  SCM"
        return
    }
    $installUI.Active = $true
    $installUI.Color = $null -eq $env:NO_COLOR
    $installUI.Unicode = [Console]::OutputEncoding.CodePage -eq 65001
    Write-Host ''
    if ($installUI.Unicode) {
        foreach ($line in '╔═╗╔═╗╔═╗╔═╗╔═╗╦╦═╗╔╗╔','║ ║╠═╝╚═╗║  ╠═╣║╠╦╝║║║','╚═╝╩  ╚═╝╚═╝╩ ╩╩╩╚═╝╚╝') {
            if ($installUI.Color) {
                Write-Host (' ' + $line.Substring(0,9)) -ForegroundColor White -NoNewline
                Write-Host $line.Substring(9) -ForegroundColor Blue
            } else { Write-Host " $line" }
        }
        Write-Host ''
        $info = " Agent $Release · Windows $Arch · SCM"
        if ($installUI.Color) { Write-Host $info -ForegroundColor DarkGray } else { Write-Host $info }
    } else {
        Write-Host " OpsCairn Agent $Release | Windows $Arch | SCM"
    }
    Write-Host ''
}

function Stop-InstallStep([switch]$Failed) {
    if (-not $installUI.Label) { return }
    if ($installUI.Spinner) {
        $installUI.Spinner.Dispose()
        $installUI.Spinner = $null
    }
    $mark = if ($Failed) { 'x' } else { '+' }
    if ($installUI.Unicode) { $mark = if ($Failed) { '✗' } else { '✓' } }
    $style = @{}
    if ($installUI.Color) { $style.ForegroundColor = if ($Failed) { 'Red' } else { 'Green' } }
    Write-Host ("`r  " + $mark) -NoNewline @style
    Write-Host ('  ' + $installUI.Label)
    $installUI.Label = ''
}

function Start-InstallStep([int]$Number, [string]$Label) {
    if (-not $installUI.Active) {
        Write-Host "[$Number/3] $Label"
        return
    }
    Stop-InstallStep
    $installUI.Label = $Label
    Write-Host "     $Label" -NoNewline
    # Only the animation runs in a separate runspace, with no installer arguments.
    $frames = if ($installUI.Unicode) { '⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏' } else { '|/-\' }
    try {
        $installUI.Spinner = [PowerShell]::Create()
        [void]$installUI.Spinner.AddScript({
            param($frames, $color)
            while ($true) {
                foreach ($frame in $frames.ToCharArray()) {
                    $original = [Console]::ForegroundColor
                    try {
                        if ($color) { [Console]::ForegroundColor = 'Blue' }
                        [Console]::Write("`r  " + $frame)
                    } finally {
                        if ($color) { [Console]::ForegroundColor = $original }
                    }
                    Start-Sleep -Milliseconds 120
                }
            }
        }).AddArgument($frames).AddArgument($installUI.Color)
        [void]$installUI.Spinner.BeginInvoke()
    } catch {
        # A restricted host may not allow background runspaces.
        if ($installUI.Spinner) { $installUI.Spinner.Dispose(); $installUI.Spinner = $null }
    }
}
