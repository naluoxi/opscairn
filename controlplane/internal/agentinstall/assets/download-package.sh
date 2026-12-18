# Keep GitHub transport options scoped to the package, never the Panel CA.
package_proxy= ghproxy=
download_package() {
  local base=$1 output=$work/agent.tar.gz
  if [ -z "$base" ]; then
    [[ ${OPSCAIRN_AGENT_DIR:-} = /* ]] ||
      fail '开发版请将 OPSCAIRN_AGENT_DIR 设为本地安装包目录的绝对路径' \
        'Development build: set OPSCAIRN_AGENT_DIR to the absolute path of the local package directory.'
    local source=${OPSCAIRN_AGENT_DIR%/}/$asset
    [ -f "$source" ] && cp "$source" "$output" ||
      fail '无法读取本地 Agent 安装包' 'Could not read the local Agent package.'
    return
  fi

  local host='([a-zA-Z0-9.-]+|\[[0-9a-fA-F:]+\])(:[0-9]+)?'
  local args=(--disable --fail --show-error --location --proto '=https' --proto-redir '=https' --tlsv1.2)
  if [ -n "$package_proxy" ]; then
    [[ "$package_proxy" =~ ^[hH][tT][tT][pP][sS]?://$host/?$ ]] ||
      fail '代理地址须为不含凭据的 HTTP 或 HTTPS 地址' 'Use an HTTP or HTTPS proxy without credentials.'
    args+=(--proxy "$package_proxy")
  fi
  if [ -n "$ghproxy" ]; then
    [[ "$ghproxy" =~ ^https://$host(/[a-zA-Z0-9._~/-]*)?$ ]] ||
      fail 'GHProxy 前缀须为不含凭据的 HTTPS 地址' 'Use an HTTPS GHProxy prefix without credentials.'
    base=${ghproxy%/}/$base
  fi
  download_step
  download_file "${args[@]}" --output "$output" "$base$asset" ||
    fail '下载 Agent 安装包失败，请检查 GitHub 连接和代理设置' \
      'Could not download the Agent package. Check GitHub connectivity and proxy settings.' "$?"
}
