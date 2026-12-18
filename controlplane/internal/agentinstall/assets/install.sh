#!/bin/bash

# Bash parses the entire function before any installation side effect. A
# truncated streamed function body is never partially executed.
install_agent() {
  set -euo pipefail
  umask 077

# @INSTALL_OUTPUT@

  [ "$(id -u)" = 0 ] || fail '请以 root 权限运行安装命令' 'Run the installation command as root.'
  [ "$(uname -s)" = Linux ] || fail '仅支持 Linux Agent 安装' 'Run this installer on Linux.'

# @LINUX_SERVICES@
# @SERVICE_MIGRATION@
# @LINUX_PACKAGES@
# @LINUX_DEPENDENCIES@
  configure_linux_service

  preserve_unit=false
  remote_disabled=false
  remote_option=keep
  lock_installation() {
    command -v flock >/dev/null 2>&1 || fail '缺少 flock，无法独占 Agent 安装操作' \
        'Install flock so the installer can lock the Agent installation.'
    exec 9>"$install_lock"
    flock -n 9 || fail '已有 Agent 安装或更新操作在运行' 'Another Agent installation or update is in progress.'
    [ ! -L "$state_dir" ] || fail '身份目录不能是符号链接' 'The identity directory must not be a symbolic link.'
    state=$state_dir/agent-state.json
    migration=$state_dir/.service-update
    disable_file=$state_dir/disable-remote-update
    template_hash=$state_dir/service-template.sha256
    local file
    for file in "$disable_file" "$template_hash" "$state_dir/update-state.json"; do
      [ ! -L "$file" ] && { [ ! -e "$file" ] || [ -f "$file" ]; } ||
        fail '本机升级状态文件无效' 'Invalid local update state file.'
    done
    if [ -f "$disable_file" ]; then
      remote_disabled=true
    fi
    if [ -e "$unit" ]; then
      inspect_linux_unit || fail '已有服务不是标准模板，请使用原部署方式维护' \
          'Existing service configuration is nonstandard. Use the original deployment method.'
    fi
    if [ -e "$migration.new" ] || [ -L "$migration.new" ]; then
      remove_service_backup || fail '未能清理迁移工作目录' 'Failed to clean up the migration staging directory.'
    fi
    if [ "${1:-}" != recover ] && { [ -e "$migration" ] || [ -L "$migration" ]; }; then
      fail '上次手动升级中断，请先运行安装脚本并仅传入 --recover-service-update' \
          'A manual update was interrupted. Run the installer with --recover-service-update alone first.'
    fi
  }

  if [ "$#" -eq 1 ] && [ "$1" = --recover-service-update ]; then
    lock_installation recover
    [ -f "$unit" ] && recover_service_update ||
      fail '无法确认原安装或恢复服务，请核实本机文件和服务状态' 'Cannot confirm or restore the previous installation. Check local files and service status.'
    message '[完成] 已恢复原服务' '[OK] Previous service restored'
    return
  fi
  if [[ ${1:-} == --uninstall && ( $# == 1 || ( $# == 2 && $2 == true ) ) ]]; then
    lock_installation
    uninstall_linux_service
    return
  fi

  panel_url= endpoint= ca_base64= ca_sha256= token= replace_agent= allow_http=false
  local current_version= update_agent= update_from= update_arch= update_mode=false force=false systemd_only=false
  while [ "$#" -gt 0 ]; do
    if [ "$1" = --disable-remote-update ] || [ "$1" = --enable-remote-update ]; then
      [ "$remote_option" = keep ] || fail '远程升级选项重复' 'Specify only one remote update option.'
      remote_option=${1#--}
      remote_option=${remote_option%-remote-update}
      shift
      continue
    fi
    if [ "$1" = --force ]; then
      force=true
      update_mode=true
      shift
      continue
    fi
    [ "$#" -ge 2 ] || fail '安装参数缺少值' 'An installer argument is missing its value.'
    case "$1" in
      --server) panel_url=$2 ;;
      --endpoint) endpoint=$2 ;;
      --ca-base64) ca_base64=$2 ;;
      --ca-sha256)
        [[ "$2" =~ ^[0-9a-f]{64}$ ]] || fail 'CA 指纹必须是 64 位小写十六进制 SHA-256' \
            'The CA fingerprint must contain 64 lowercase hexadecimal digits (SHA-256).'
        ca_sha256=$2 ;;
      --token) token=$2 ;;
      --replace-agent) replace_agent=$2 ;;
      --update-agent) update_mode=true; update_agent=$2 ;;
      --update-from) update_mode=true; update_from=$2 ;;
      --update-arch) update_mode=true; update_arch=$2 ;;
      --update-mode)
        update_mode=true
        systemd_only=true
        [ "$2" = linux-systemd ] && [ "$init_kind" = systemd ] ||
          fail '该更新命令仅适用于标准 systemd 服务' 'This update requires a standard systemd service.'
        ;;
      --allow-http) [ "$2" = true ] || fail '无效的 HTTP 下载选项' 'Invalid HTTP download option.'; allow_http=true ;;
      *) fail '未知安装参数' 'Unknown installer argument.' ;;
    esac
    shift 2
  done
  if [ "$systemd_only" = true ] && [ "$force" = true ]; then
    fail '兼容升级不支持 --force' 'The systemd compatibility upgrade does not support --force.'
  fi
  if [ "$update_mode" = true ]; then
    [ -n "$update_agent" ] && [ -z "$endpoint$ca_base64$ca_sha256$token$replace_agent" ] ||
      fail '更新参数无效，不能与注册或重新接入参数混用' 'Invalid update arguments. Keep update and enrollment or recovery arguments separate.'
    # Old commands bind both values. Forced reinstall/downgrade must still do so.
    if [ "$force" = true ] || [ -n "$update_arch$update_from" ]; then
      [ -n "$update_arch" ] && [ -n "$update_from" ] ||
        fail '请同时指定来源版本与架构' 'Supply both --update-from and --update-arch.'
    fi
  fi
  local download_protocols='=https'
  case "$panel_url" in
    https://*) ;;
    http://*)
      [ "$allow_http" = true ] || fail 'HTTP 下载需使用 Panel 生成的带 --allow-http true 的命令' \
          'For HTTP downloads, use the Panel command with --allow-http true.'
      [ -n "$update_agent$ca_sha256$ca_base64" ] || fail 'HTTP 下载 Agent CA 缺少 --ca-sha256，请重新生成安装命令' \
          'Downloading the Agent CA over HTTP requires --ca-sha256. Generate a new installation command in Panel.'
      download_protocols='=http,https' ;;
    *) fail '安装下载源必须使用 HTTP 或 HTTPS' 'The download URL must use HTTP or HTTPS.' ;;
  esac
  if [ -z "$update_agent" ]; then
    printf '%s\n' "$endpoint" | LC_ALL=C grep -Eq '^(\[[0-9A-Fa-f:]+\]|[A-Za-z0-9.-]+):[0-9]+$' || fail 'Agent 接入地址无效' \
        'Invalid Agent endpoint.'
    port=${endpoint##*:}
    [ "$port" -gt 0 ] && [ "$port" -le 65535 ] || fail 'Agent 接入端口无效' \
        'The Agent endpoint must specify a port between 1 and 65535.'
    if [ -n "$ca_base64" ] && [ -n "$ca_sha256" ]; then
      fail '不能同时指定 --ca-base64 和 --ca-sha256' 'Specify only one of --ca-base64 and --ca-sha256.'
    fi
  fi

  case "$(uname -m)" in
# @AGENT_TARGETS@
    *) fail '当前架构未提供 Agent 安装包' 'No Agent package is available for this architecture.' ;;
  esac
  version=# @AGENT_VERSION@
# @RELEASE_UPDATE@
  if [ -n "$update_from" ]; then
    [ "$package_arch" = "$update_arch" ] && allows_release_update "$version" "$update_from" "$force" ||
      fail '架构或版本不符合此更新命令' 'The architecture or release does not match this update command.'
  fi

  local manager index_ready=
  manager=$(package_manager)
  if [ -n "$manager" ] && [ "$manager" = "${OPSCAIRN_BOOTSTRAP_INDEX:-}" ]; then index_ready=yes; fi
  unset OPSCAIRN_BOOTSTRAP_INDEX
  ensure_linux_tools
  lock_installation
  if [ "$preserve_unit" = true ] && { [ -z "$update_agent" ] || [ "$remote_option" = enable ]; }; then
    fail '服务含 systemd 覆盖配置，未改写服务' 'The service has systemd overrides. It was left unchanged.'
  fi
  previous_disabled=$remote_disabled
  case "$remote_option" in
    disable) remote_disabled=true ;;
    enable) remote_disabled=false ;;
  esac
  parts=0
  for file in "$state" "$state_dir/agent-state-client-cert.pem" "$state_dir/agent-state-client-key.pem" "$state_dir/agent-state-ca.pem"; do
    [ ! -L "$file" ] || fail '身份文件不能是符号链接，请人工检查' 'An identity file is a symbolic link. Inspect it before continuing.'
    if [ -e "$file" ]; then
      [ -s "$file" ] || fail '已有身份文件为空；未覆盖或重新注册' \
          'An existing identity file is empty. No identity was overwritten or re-enrolled.'
      parts=$((parts + 1))
    fi
  done
  [ "$parts" = 0 ] || [ "$parts" = 4 ] || fail '已有身份不完整，请恢复原身份；未重新注册' \
      'The existing identity is incomplete. Restore the original identity. No re-enrollment was attempted.'
  if [ -n "$update_agent" ]; then
    [ "$parts" = 4 ] || fail '更新要求已有完整的 Agent 身份' 'An update requires a complete existing Agent identity.'
    local update_process
    [ -f "$unit" ] && update_process=$(verified_service_process) ||
      fail '无法确认运行中的标准 Agent 服务、身份路径和启动参数，未停止服务' \
          'Cannot verify the running Agent service, identity path and arguments. The service was not stopped.'
    current_version=$("$installed_path" --version) &&
      { [ -z "$update_from" ] || [ "$current_version" = "$update_from" ]; } &&
      allows_release_update "$version" "$current_version" "$force" ||
      fail '本机版本不符合升级条件，请刷新 Panel' 'The installed version is not eligible for this update. Refresh Panel.'
  elif [ "$parts" = 0 ]; then
    [ -n "$token" ] || fail '首次接入需要一次性注册 token' 'First-time enrollment requires a one-time enrollment token.'
  fi
  if [ -n "$replace_agent" ]; then
    [ -n "$token" ] || fail '重新接入需要新签发的一次性注册 token' 'Recovery requires a newly issued one-time enrollment token.'
  fi

  # The EXIT trap can run after install_agent returns.
  work= work_path=
  local work_identity
  local work_hint='请切换到可写且允许执行的目录，或传入指向此类目录的 TMPDIR，再运行原命令。'
  local work_hint_en='Use a writable directory that permits execution, or set TMPDIR to one, then rerun the command.'
  command -v stat >/dev/null 2>&1 || fail '缺少 stat，无法校验安装工作目录' 'Install stat so the installer can verify its working directory.'
  if ! CDPATH= cd -P -- "${TMPDIR:-.}" 2>/dev/null; then
    fail "无法进入安装工作目录；$work_hint" "Cannot enter the installer working directory. $work_hint_en"
  fi
  work_path=$(mktemp -d -- "${PWD%/}/.opscairn-agent.XXXXXXXX" 2>/dev/null) ||
    fail "无法在安装工作目录创建临时目录；$work_hint" "Cannot create a temporary directory in the installer working directory. $work_hint_en"
  committed=false
  binary_installed=false
  unit_installed=false
  enable_attempted=false
  was_active=false
  was_enabled=false
  service_stopped=false
  unit_tmp=
  binary_tmp=
  binary=/usr/local/lib/opscairn-agent/$version/opscairn-agent
  cleanup() {
    local exit_status=$?
    trap - EXIT HUP INT TERM
    finish_step failed
    set +e
    if [ "$committed" = false ] && [ -d "$migration" ]; then
      if recover_service_update; then
        message '[回滚] 已恢复原服务' '[Rollback] Previous service restored' >&2
      else
        message '[错误] 回滚未完成，请检查服务后使用 --recover-service-update' \
          '[Error] Rollback incomplete. Check the service before using --recover-service-update.' >&2
      fi
    elif [ "$committed" = false ]; then
      if [ "$service_stopped" = true ]; then
        service_command stop >/dev/null 2>&1
      fi
      if [ "$service_stopped" = true ] && [ -d "$state_dir" ]; then
        restore_service_metadata "$work"
      fi
      if [ "$enable_attempted" = true ] && [ "$was_enabled" = false ]; then
        if [ -f "$work/previous.service" ]; then
          service_disable >/dev/null 2>&1
        else
          service_disable remove >/dev/null 2>&1
        fi
      fi
      if [ "$unit_installed" = true ]; then
        if [ -f "$work/previous.service" ]; then
          restore_managed_file "$work/previous.service" "$unit"
        else
          rm -f "$unit"
        fi
        service_reload
      fi
      if [ "$binary_installed" = true ]; then
        if [ -f "$work/previous-agent" ]; then
          restore_managed_file "$work/previous-agent" "$binary" ||
            message '恢复旧 Agent 二进制失败，请核实服务状态' 'Could not restore the previous Agent binary. Check the service status.' >&2
        else
          rm -f "$binary"
        fi
      fi
      if [ "$service_stopped" = true ] && [ -z "$replace_agent" ] && [ "$was_active" = true ]; then
        service_command start || message '恢复旧服务失败，请核实服务状态；身份未删除' 'Could not restart the previous service. Check its status. The identity was retained.' >&2
      fi
      if [ "$service_stopped" = true ] && [ -n "$replace_agent" ]; then
        message '重新接入未完成，服务保持停止。旧身份已退役，不会恢复为有效身份；请先核实 Panel、新身份及私密备份/尝试记录。' 'Recovery did not complete. The service remains stopped and the old identity is retired. Check Panel, the new identity, the private backup and the attempt record.' >&2
      fi
    fi
    [ -z "$unit_tmp" ] || rm -f "$unit_tmp"
    [ -z "$binary_tmp" ] || rm -f "$binary_tmp"
    if [ -n "$work" ]; then
      rm -f -- "$work/.exec-probe" "$work/agent.tar.gz" "$work/opscairn-agent" \
        "$work/previous.service" "$work/previous-agent" "$work/previous.sha256" "$work/update-state.json" \
        "$work/controlplane-ca.pem" "$work/opscairn-agent.service"
      if [[ ! -L "$work_path" && . -ef "$work_path" ]]; then
        rmdir -- "$work_path"
      fi
    fi
    exit "$exit_status"
  }
  trap cleanup EXIT
  trap 'exit 129' HUP
  trap 'exit 130' INT
  trap 'exit 143' TERM

  # Pin the private directory as cwd. A writable parent can rename its entry;
  # subsequent downloads, execution and file cleanup must stay in this inode.
  work_identity=$(stat -c '%d:%i:%a' -- "$work_path") || fail "无法校验安装临时目录；$work_hint" "Cannot verify the temporary installation directory. $work_hint_en"
  if [[ ! -L "$work_path" && ( $work_identity == *:700 || $work_identity == *:2700 ) ]] &&
    cd -- "$work_path" && [[ -O . && $(stat -c '%d:%i:%a' .) == "$work_identity" ]]; then
    work=.
  else
    fail "无法校验安装临时目录；$work_hint" "Cannot verify the temporary installation directory. $work_hint_en"
  fi
  if [[ $work_identity == *:2700 ]]; then
    # A setgid parent can make mktemp inherit setgid even with umask 077.
    chmod g-s . && [ "$(stat -c '%d:%i:%a' .)" = "${work_identity%:*}:700" ] ||
      fail "无法校验安装临时目录；$work_hint" "Cannot verify the temporary installation directory. $work_hint_en"
    work_identity=${work_identity%:*}:700
  fi
  if ! printf '#!/bin/sh\nexit 0\n' > "$work/.exec-probe" || ! chmod 700 "$work/.exec-probe"; then
    fail "无法写入安装工作目录；$work_hint" "Cannot write to the installer working directory. $work_hint_en"
  fi
  "$work/.exec-probe" >/dev/null 2>&1 || fail "无法在安装工作目录执行文件；$work_hint" "Cannot execute files in the installer working directory. $work_hint_en"

  banner "${current_version:+$current_version -> }$version" "Linux / $package_arch" "$init_kind"
  ensure_smartctl
  if [ "$parts" = 0 ] || [ -n "$replace_agent" ]; then
    if [ -n "$ca_base64" ]; then
      printf '%s' "$ca_base64" | base64 -d > "$work/controlplane-ca.pem" || fail '可信 CA 材料无效' 'The supplied CA data is invalid.'
    else
      local ca_status
      ca_status=$(curl --disable --fail --silent --show-error --proto "$download_protocols" --tlsv1.2 \
        --max-time 20 --max-filesize 65536 --write-out '%{http_code}' \
        --output "$work/controlplane-ca.pem" "${panel_url%/}/api/agent/ca.pem") || fail '下载 Agent 公共 CA 失败' \
            'Could not download the Agent public CA.'
      [ "$ca_status" = 200 ] || fail 'Agent 公共 CA 下载未返回 HTTP 200；拒绝重定向' \
          'The Agent CA download must return HTTP 200. Redirects are not accepted.'
      [ -s "$work/controlplane-ca.pem" ] && [ "$(stat -c '%s' "$work/controlplane-ca.pem")" -le 65536 ] || fail 'Agent 公共 CA 文件为空或超出大小限制' \
          'The Agent public CA file is empty or exceeds the size limit.'
      if [ -n "$ca_sha256" ]; then
        [ "$(service_digest "$work/controlplane-ca.pem")" = "$ca_sha256" ] ||
          fail 'Agent 公共 CA SHA-256 校验失败；请核实 Panel 或重新生成安装命令' \
              'The Agent CA SHA-256 did not match. Verify the Panel or generate a new installation command.'
      fi
    fi
  fi

  [ ! -L "$unit" ] && [ ! -L "$binary" ] || fail '安装路径不能是符号链接' 'The installation path must not be a symbolic link.'
  if [ -z "$update_agent" ]; then
    save_service_metadata "$work"
    if [ -f "$unit" ]; then
      cp -p "$unit" "$work/previous.service"
    fi
    if [ -f "$binary" ]; then
      cp -p "$binary" "$work/previous-agent"
    fi
  fi
  if service_active; then
    was_active=true
  fi
  if service_enabled; then
    was_enabled=true
  fi
  download_step
  download_file --disable --fail --show-error --location --proto "$download_protocols" --proto-redir '=https' --tlsv1.2 \
    --output "$work/agent.tar.gz" "${panel_url%/}/api/agent/artifacts/$asset" ||
    fail 'Agent 安装包下载失败，请检查 Panel 连接' 'Could not download the Agent package. Check the connection to Panel.' "$?"
  verify_step
  [ "$(service_digest "$work/agent.tar.gz")" = "$expected" ] || fail 'Agent 安装包校验失败，未执行' \
      'Agent package verification failed. The package was not run.'
  tar -xzf "$work/agent.tar.gz" -C "$work" --no-same-owner --no-same-permissions opscairn-agent
  [ -f "$work/opscairn-agent" ] && [ ! -L "$work/opscairn-agent" ] || fail 'Agent 包内容无效' \
      'The Agent package contents are invalid.'
  chmod 700 "$work/opscairn-agent"
  [ "$("$work/opscairn-agent" --version)" = "$version" ] || fail 'Agent 版本不匹配，未执行' \
      'The Agent version does not match the manifest. Installation stopped.'

  if [ -n "$update_agent" ]; then
    step 2 '核对身份并备份当前版本' 'Verify identity and back up current version'
    [ "$(verified_service_process)" = "$update_process" ] ||
      fail '下载期间 Agent 服务发生变化，未停止服务' 'The Agent service changed during download. The service was not stopped.'
    binary=$installed_path
    endpoint=$installed_endpoint
    prepare_linux_unit
    [ "$("$binary" --version)" = "$current_version" ] || fail '已安装版本发生变化，请刷新 Panel 后重新获取命令' \
        'The installed version has changed. Refresh Panel and generate a new command.'
    quiet "$work/opscairn-agent" --check-update-agent "$update_agent" --state "$state" ||
      fail '更新前身份检查未通过；服务和身份保持原状' 'The identity check failed before the update. The service and identity were preserved.'

    binary_tmp=$(mktemp "${binary%/*}/.opscairn-agent.XXXXXXXX")
    install -m 755 "$work/opscairn-agent" "$binary_tmp"
    begin_service_update
    step 3 '替换程序并重启服务' 'Replace executable and restart service'
    service_command stop
    service_active && fail '旧服务仍在运行，未替换二进制' 'The old service is still running. Its binary was not replaced.'
    if [ -f "$state_dir/update-state.json" ]; then
      mv "$state_dir/update-state.json" "$migration/update-state.json"
    fi
    mv -f "$binary_tmp" "$binary"
    binary_tmp=
    apply_linux_unit
    sync
    service_command start || fail '新版本启动失败，正在恢复旧版本' 'The new version failed to start. Restoring the previous version.'
    local tries
    for tries in 1 2 3 4 5; do
      if verified_service_process >/dev/null; then
        [ "$("$binary" --version)" = "$version" ] &&
          quiet "$binary" --check-update-agent "$update_agent" --state "$state" ||
          fail '升级后版本或身份不符，正在恢复旧版本' 'Version or identity mismatch after update. Restoring the previous version.'
        finish_service_update
        committed=true
        install_result "Agent 已更新至 $version，服务已启动" "Agent updated to $version and running"
        return
      fi
      sleep 1
    done
    fail '新 Agent 服务未运行，正在恢复旧版本' 'The new Agent service is not running. Restoring the previous version.'
  fi

  if [ -n "$replace_agent" ]; then
    step 2 '重新接入 Panel' 'Re-enroll with Panel'
  elif [ "$parts" = 0 ]; then
    step 2 '注册 Agent' 'Enroll Agent'
  else
    step 2 '验证已有身份' 'Verify existing identity'
  fi
  if [ -n "$replace_agent" ]; then
    quiet "$work/opscairn-agent" --check-replacement "$replace_agent" --token "$token" --state "$state" || fail '重新接入本地检查未通过；未停止服务或修改身份' \
        'The local recovery check failed. The service and identity were left in place.'
  else
    quiet "$work/opscairn-agent" --check-identity --state "$state" || fail '本地身份检查未通过；未停止服务或修改身份' \
        'The local identity check failed. The service and identity were left in place.'
  fi

  prepare_linux_unit
  install -d -m 700 "$state_dir"
  install -d -m 755 "/usr/local/lib/opscairn-agent/$version"
  service_stopped=true
  if [ "$was_active" = true ] || [ -f "$work/previous.service" ]; then
    service_command stop
  fi
  service_active && fail '旧服务仍在运行，未移动或替换身份' 'The old service is still running. Its identity was not moved or replaced.'
  if [ -f "$state_dir/update-state.json" ]; then
    mv "$state_dir/update-state.json" "$work/update-state.json"
  fi
  binary_tmp=$(mktemp "/usr/local/lib/opscairn-agent/$version/.opscairn-agent.XXXXXXXX")
  install -m 755 "$work/opscairn-agent" "$binary_tmp"
  binary_installed=true
  mv -f "$binary_tmp" "$binary"
  binary_tmp=
  if [ "$parts" = 0 ] || [ -n "$replace_agent" ]; then
    if [ -n "$replace_agent" ]; then
      if ! quiet "$binary" --enroll-only --replace-agent "$replace_agent" --endpoint "$endpoint" --state "$state" --ca "$work/controlplane-ca.pem" --token "$token"; then
        fail '重新接入未完成，令牌可能已使用。请先核对本地身份、备份和尝试记录' \
            'Recovery did not complete. The token may have been used. Check the retained identity, private backup and attempt record before issuing a new command.'
      fi
    elif ! quiet "$binary" --enroll-only --endpoint "$endpoint" --state "$state" --ca "$work/controlplane-ca.pem" --token "$token"; then
      fail '注册未完成，令牌可能已使用。请先核对 Panel 和本地身份' \
          'Enrollment did not complete. The token may have been used. Check Panel and the retained identity files before trying again.'
    fi
  else
    quiet "$binary" --enroll-only --endpoint "$endpoint" --state "$state" || fail '已有身份校验失败；未覆盖或重新注册' \
        'The existing identity failed validation. It was not overwritten or re-enrolled.'
  fi
  unset token

  step 3 '配置并启动服务' 'Configure and start service'
  apply_linux_unit
  enable_attempted=true
  quiet service_enable || fail '无法启用 Agent 服务；身份已保留，请检查本机服务状态后再安装' \
      'Could not enable the Agent service. The identity was retained. Check the local service before reinstalling.'
  sync
  service_command start || fail '无法启动 Agent 服务；身份已保留，请检查本机服务状态后再安装' \
      'Could not start the Agent service. The identity was retained. Check the local service before reinstalling.'
  service_wait_active || fail 'Agent 服务未运行；身份已保留，请检查服务状态后再安装' \
      'The Agent service is not running. The identity was retained. Check the service before reinstalling.'
  committed=true
  if [ -n "$replace_agent" ]; then
    install_result '已重新接入，服务已启动' 'Agent re-enrolled and running'
  elif [ "$parts" = 0 ]; then
    install_result 'Agent 服务已启动' 'Agent service started' 'Agent 安装成功！' 'Agent installed successfully!'
  else
    install_result 'Agent 服务已启动' 'Agent service started'
  fi
}

install_agent "$@"
