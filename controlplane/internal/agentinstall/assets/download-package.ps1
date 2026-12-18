function Get-AgentPackage([string]$Asset, [string]$OutFile) {
    $baseURL = '@AGENT_BASE@'
    if (-not $baseURL) {
        if (-not $OutFile -or $env:OPSCAIRN_AGENT_DIR -notmatch '\A[A-Za-z]:[\\/]') {
            throw (Get-InstallText '开发版请将 OPSCAIRN_AGENT_DIR 设为本地安装包目录的绝对路径' 'Development build: set OPSCAIRN_AGENT_DIR to the absolute path of the local package directory.')
        }
        [IO.File]::Copy([IO.Path]::Combine($env:OPSCAIRN_AGENT_DIR, $Asset), $OutFile)
        return
    }

    # Only the GitHub package request follows redirects or uses the download proxy.
    $authority = '([a-z0-9.-]+|\[[0-9a-f:]+\])(:[0-9]+)?'
    if ($GHProxy) {
        if ($GHProxy -notmatch "\Ahttps://$authority(/[a-z0-9._~/-]*)?\z") {
            throw (Get-InstallText 'GHProxy 前缀须为不含凭据的 HTTPS 地址' 'Use an HTTPS GHProxy prefix without credentials.')
        }
        $baseURL = $GHProxy.TrimEnd('/') + '/' + $baseURL
    }
    $request = @{Uri = $baseURL + $Asset; UseBasicParsing = $true; MaximumRedirection = 5; TimeoutSec = 300}
    if ($Proxy) {
        if ($Proxy -notmatch "\Ahttps?://$authority/?\z") {
            throw (Get-InstallText '代理地址须为不含凭据的 HTTP 或 HTTPS 地址' 'Use an HTTP or HTTPS proxy without credentials.')
        }
        $request.Proxy = $Proxy
    }
    if ($OutFile) { $request.OutFile = $OutFile }
    Invoke-WebRequest @request
}
