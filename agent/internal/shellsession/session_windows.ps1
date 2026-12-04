# A single non-interactive PowerShell receives length-bounded UTF-8 commands
# from the Agent. Dot-source in the same scope so each call sees prior state.
$__opscairn_utf8 = [Text.UTF8Encoding]::new($false)
[Console]::InputEncoding = $__opscairn_utf8
[Console]::OutputEncoding = $__opscairn_utf8
$OutputEncoding = $__opscairn_utf8
$__opscairn_handle = [Microsoft.Win32.SafeHandles.SafeFileHandle]::new([IntPtr]$__opscairn_dispatchHandle, $true)
$__opscairn_pipe = [IO.FileStream]::new($__opscairn_handle, [IO.FileAccess]::Read)
$__opscairn_input = [IO.StreamReader]::new($__opscairn_pipe, $__opscairn_utf8)
$__opscairn_stdout = [Console]::OpenStandardOutput()
$__opscairn_stderr = [Console]::OpenStandardError()

# Windows PowerShell can reset $? at a dot-source boundary. Sample it
# immediately after the command's own last statement, inside that scope.
$__opscairn_capture = @'
if (-not $?) {
    $__opscairn_status = 1
    if ([object]::ReferenceEquals($__opscairn_previousError, $Error[0]) -and $LASTEXITCODE) {
        $__opscairn_status = [long]$LASTEXITCODE -band 0xffffffffL
    }
}
'@

while ($null -ne ($__opscairn_frame = $__opscairn_input.ReadLine())) {
    $__opscairn_split = $__opscairn_frame.IndexOf(' ')
    $__opscairn_marker = [string][char]0 + $__opscairn_frame.Substring(0, $__opscairn_split) + [char]0
    $__opscairn_source = $__opscairn_utf8.GetString([Convert]::FromBase64String(
        $__opscairn_frame.Substring($__opscairn_split + 1)
    ))
    $__opscairn_status = 0
    . {
        $__opscairn_previousError = $Error[0]
        try {
            # Parse the original first so a partial command cannot consume
            # instrumentation as its continuation.
            $__opscairn_block = [scriptblock]::Create($__opscairn_source)
            if ($null -eq $__opscairn_block.Ast.BeginBlock -and $null -eq $__opscairn_block.Ast.ProcessBlock -and $__opscairn_block.Ast.EndBlock.Unnamed) {
                $__opscairn_block = [scriptblock]::Create($__opscairn_source + "`n" + $__opscairn_capture)
            }
            . $__opscairn_block
        } catch {
            $__opscairn_status = 1
            [Console]::Error.WriteLine($_.ToString())
        }
    } | Microsoft.PowerShell.Core\Out-Default
    [Console]::Out.Flush()
    [Console]::Error.Flush()
    $__opscairn_bytes = $__opscairn_utf8.GetBytes($__opscairn_marker)
    $__opscairn_stderr.Write($__opscairn_bytes, 0, $__opscairn_bytes.Length)
    $__opscairn_stdout.Write($__opscairn_bytes, 0, $__opscairn_bytes.Length)
    $__opscairn_cwd = $ExecutionContext.SessionState.Path.CurrentFileSystemLocation.ProviderPath
    $__opscairn_metadata = $__opscairn_utf8.GetBytes([string]$__opscairn_status + [char]0 + $__opscairn_cwd + [char]0)
    $__opscairn_stdout.Write($__opscairn_metadata, 0, $__opscairn_metadata.Length)
}
