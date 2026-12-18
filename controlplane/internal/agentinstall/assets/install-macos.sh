#!/bin/bash
# Parse the complete function before a streamed download can change the host.
install_macos_agent() {
set -euo pipefail
# @INSTALL_OUTPUT@
export PATH=/usr/bin:/bin:/usr/sbin:/sbin LC_ALL=C
umask 077

server= endpoint= token= ca_sha256= allow_http=false replace_agent=
update_agent= update_from= update_arch= update_mode= force=false
remote_choice=
while [ "$#" -gt 0 ]; do
  case "$1" in
    --disable-remote-update|--enable-remote-update)
      [ -z "$remote_choice" ] || fail '远程升级选项冲突' 'Supply only one remote update option.'
      remote_choice=$1
      shift
      continue ;;
  esac
  if [ "$1" = --force ]; then
    force=true
    shift
    continue
  fi
  [ "$#" -ge 2 ] || fail '安装参数缺少值' 'An installer argument is missing its value.'
  case "$1" in
    --server) server=$2 ;;
    --endpoint) endpoint=$2 ;;
    --token) token=$2 ;;
    --ca-sha256) ca_sha256=$2 ;;
    --allow-http) allow_http=$2 ;;
    --replace-agent) replace_agent=$2 ;;
    --update-agent) update_agent=$2 ;;
    --update-from) update_from=$2 ;;
    --update-arch) update_arch=$2 ;;
    --update-mode) update_mode=$2 ;;
    *) fail '不支持的 macOS Agent 安装参数' 'Unsupported macOS Agent installer argument.' ;;
  esac
  shift 2
done

[ "$(uname -s)" = Darwin ] || fail '请在 macOS 上运行' 'Run this installer on macOS.'
uid=$(id -u)
install_mode=darwin-launchd
if [ "$uid" = 0 ]; then install_mode=darwin-launchdaemon; fi
case "$allow_http:$server" in
  false:https://*) protocols='=https' ;;
  true:https://*|true:http://*) protocols='=http,https' ;;
  *) fail '下载地址或 HTTP 许可无效' 'The download URL or HTTP permission is invalid.' ;;
esac

matches_sha256() {
  printf '%s  %s\n' "$1" "$2" | shasum -a 256 -c --status
}

# @RELEASE_UPDATE@

arch=$(uname -m)
# An Apple Silicon terminal may be running under Rosetta.
if [ "$(sysctl -n hw.optional.arm64 2>/dev/null || true)" = 1 ]; then arch=arm64; fi
case "$arch" in
# @AGENT_TARGETS@
  *) fail '当前架构未提供 macOS Agent 安装包' 'No macOS Agent package is available for this architecture.' ;;
esac
version=# @AGENT_VERSION@
if [ "$remote_choice" = --enable-remote-update ] && [ -z "$update_agent" ]; then
  fail '请通过本机更新命令启用远程升级' 'Use the local update command to enable remote updates.'
fi
if [ -n "$update_agent$update_from$update_arch$update_mode" ] || [ "$force" = true ]; then
  [ "$update_mode" = "$install_mode" ] || fail '更新命令与当前执行权限不匹配，请按原安装模式运行' \
      'Run the update with the same privileges as the original installation.'
  [ -z "$endpoint$token$ca_sha256$replace_agent" ] && [[ "$update_agent" =~ ^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$ ]] &&
    [ "$package_arch" = "$update_arch" ] && allows_release_update "$version" "$update_from" "$force" || fail '更新身份、架构或版本不匹配' \
        'The update identity, architecture or version does not match.'
else
  [[ "$endpoint" =~ ^(\[[0-9A-Fa-f:]+\]|[A-Za-z0-9.-]+):[0-9]{1,5}$ ]] && [ -n "$token" ] || fail '注册需要有效的接入地址和注册令牌' \
      'Enrollment requires a valid Agent endpoint and enrollment token.'
  if [ -n "$replace_agent" ]; then
    [[ "$replace_agent" =~ ^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$ ]] || fail '待恢复 Agent ID 无效' \
        'The Agent ID supplied for recovery is invalid.'
  fi
  port=${endpoint##*:}
  [ "$((10#$port))" -ge 1 ] && [ "$((10#$port))" -le 65535 ] || fail 'Agent 接入端口无效' \
      'The Agent endpoint must specify a port between 1 and 65535.'
  if [ -n "$ca_sha256" ] || [[ "$server" = http://* ]]; then
    [[ "$ca_sha256" =~ ^[0-9a-f]{64}$ ]] || fail '缺少有效的 CA SHA-256 指纹' 'Supply a valid CA SHA-256 fingerprint.'
  fi
fi

label=cn.naluoxi.opscairn-agent
daemon_account=_opscairn_agent
install_name='OpsCairn Agent'
system_root="/Library/Application Support/$install_name"
system_plist="/Library/LaunchDaemons/$label.plist"

runtime_uid=$uid
runtime_gid=$(id -g)
binary_mode=700
if [ "$install_mode" = darwin-launchdaemon ]; then
  domain=system
  root=$system_root
  plist=$system_plist
  plist_dir=/Library/LaunchDaemons
  account_home=$root/state
  binary_mode=755
else
  domain=gui/$uid
  [[ "$HOME" = /* ]] && account_home=$(cd -P -- "$HOME" && pwd -P) || fail '无法确定账号目录' \
      'Could not determine the account home directory.'
  [[ "$account_home" != *$'\n'* && "$account_home" != *$'\r'* && "$account_home" != *\\* ]] || fail '账号目录包含无效字符' \
      'The account home directory contains invalid characters.'
  # Use the same account home for both installation and cross-mode detection.
  registered_home=$(dscacheutil -q user -a uid "$uid" | sed -n 's/^dir: //p')
  [ -n "$registered_home" ] && registered_home=$(cd -P -- "$registered_home" && pwd -P) &&
    [ "$account_home" = "$registered_home" ] || fail 'HOME 与账号登记目录不一致' \
        'HOME does not match the registered home directory for this account.'
  library=$account_home/Library
  support="$library/Application Support"
  plist_dir=$library/LaunchAgents
  root="$support/$install_name"
  plist=$plist_dir/$label.plist
fi
service=$domain/$label
launchctl print "$domain" >/dev/null 2>&1 || fail '对应 launchd 域不可用；用户级安装需要图形登录会话' \
    'The launchd domain is unavailable. Sign in to a graphical session for a per-user installation.'
state_dir=$root/state
state=$state_dir/agent-state.json
binary=$root/opscairn-agent
log_path=$root/agent.log

# Existing directories are only used if the account owns them and they cannot
# be replaced by another ordinary user.
owned_dir() {
  local path=$1 mode
  [ ! -L "$path" ] && [ -d "$path" ] && [ "$(stat -f %u "$path")" = "${2:-$uid}" ] || return 1
  mode=$(stat -f %Lp "$path") || return 1
  (( (8#$mode & 0022) == 0 ))
}

ensure_dir() {
  if [ ! -e "$1" ] && [ ! -L "$1" ]; then mkdir "$1" || return 1; fi
  owned_dir "$1"
}

owned_file() {
  [ ! -L "$1" ] && [ -f "$1" ] && [ "$(stat -f '%u:%l:%Lp' "$1")" = "${3:-$uid}:1:$2" ]
}

# @MACOS_DAEMON@

# Homebrew and its formulae are user-managed. Never execute them as root,
# including a --version probe from a LaunchDaemon installation.
as_brew_user() (
  umask 022
  if [ "$uid" = 0 ]; then
    set -- /usr/bin/sudo -n -H -u "#$brew_uid" -- "$@"
  fi
  "$@" </dev/null
)

brew_executable() {
  local info
  [ -f "$1" ] && [ -x "$1" ] || return 1
  info=$(stat -L -f '%u:%Lp' "$1") || return 1
  [ "${info%:*}" = "$brew_uid" ] || [ "${info%:*}" = 0 ] || return 1
  (( (8#${info##*:} & 0022) == 0 ))
}

smartctl_current() {
  local output
  brew_executable "$1" && output=$(as_brew_user "$1" --version 2>/dev/null) || return 1
  [[ $output =~ ^smartctl[[:space:]]+([0-9]+)\.([0-9]+) ]] &&
    (( 10#${BASH_REMATCH[1]} > 7 || (10#${BASH_REMATCH[1]} == 7 && 10#${BASH_REMATCH[2]} >= 3) ))
}

brew_formula() {
  # A Rosetta shell cannot install into the Apple Silicon prefix as x86_64.
  local machine=arm64
  if [ "$brew" = /usr/local/bin/brew ]; then machine=x86_64; fi
  as_brew_user /usr/bin/arch "-$machine" /usr/bin/env \
    HOMEBREW_NO_INSTALL_CLEANUP=1 HOMEBREW_NO_INSTALLED_DEPENDENTS_CHECK=1 "$brew" "$@"
}

ensure_smartmontools() {
  local brew_uid=$uid prefix brew= tool= action=install
  if [ "$uid" = 0 ]; then
    brew_uid=${SUDO_UID:-}
    if ! [[ "$brew_uid" =~ ^[1-9][0-9]{0,8}$ ]]; then
      [ -x /opt/homebrew/bin/smartctl ] || [ -x /usr/local/bin/smartctl ]
      return
    fi
  fi
  # Match the Agent's search order even on Macs with two Homebrew prefixes.
  for prefix in /opt/homebrew /usr/local; do
    if [ -z "$brew" ] && brew_executable "$prefix/bin/brew"; then brew=$prefix/bin/brew; fi
    if [ -x "$prefix/bin/smartctl" ]; then
      tool=$prefix/bin/smartctl
      smartctl_current "$tool" && return 0
      break
    fi
  done
  [ -n "$brew" ] || return 1
  if [ -n "$tool" ] && brew_formula list --versions smartmontools >/dev/null 2>&1; then
    action=upgrade
  fi
  message '[Homebrew] 安装或更新 smartmontools' '[Homebrew] Install or update smartmontools' >&2
  brew_formula "$action" --formula smartmontools || return 1
  smartctl_current "${brew%/*}/smartctl"
}

valid_update_argument() {
  if plutil -extract ProgramArguments.5 raw -o - "$plist" >/dev/null 2>&1; then
    [ "$(plutil -extract ProgramArguments.5 raw -o - "$plist")" = --disable-remote-update ] &&
      ! plutil -extract ProgramArguments.6 raw -o - "$plist" >/dev/null 2>&1
  fi
}

job_read() {
  launchctl print "$service" 2>/dev/null
}

job_matches() {
  local job
  job=$(job_read) || return 1
  printf '%s\n' "$job" | awk -v plist="$plist" -v binary="$binary" -v state="$state" -v endpoint="$endpoint" '
    { sub(/^[ \t]+/, "") }
    $0 == "path = " plist { pathok=1 }
    $0 == "program = " binary { binok=1 }
    $0 == "arguments = {" { inargs=1; n=0; next }
    inargs && $0 == "}" { inargs=0; argc=n; next }
    inargs { args[++n]=$0 }
    END { exit !(pathok && binok && (argc == 5 || (argc == 6 && args[6] == "--disable-remote-update")) && args[1] == binary &&
      args[2] == "-endpoint" && args[3] != "" && (endpoint == "" || args[3] == endpoint) && args[4] == "-state" && args[5] == state) }
  '
}

job_pid() {
  job_read | awk '$1 == "pid" && $2 == "=" && $3 ~ /^[0-9]+$/ { print $3 }'
}

load_job() {
  if [ "$install_mode" = darwin-launchdaemon ]; then
    verify_system_job || return 1
  fi
  launchctl bootstrap "$domain" "$plist" || return 1
  local pid attempt
  for ((attempt=0; attempt<15; attempt++)); do
    pid=$(job_pid) || pid=
    if [ -n "$pid" ] && job_matches; then
      sleep 2
      [ "$(job_pid)" = "$pid" ] && kill -0 "$pid" 2>/dev/null &&
        [ "$(ps -o uid= -p "$pid" | awk '{print $1}')" = "$runtime_uid" ] && return 0
    fi
    sleep 1
  done
  return 1
}

unload_job() {
  local pid attempt
  pid=$(job_pid) || pid=
  job_matches && launchctl bootout "$service" || return 1
  for ((attempt=0; attempt<50; attempt++)); do
    if ! job_read >/dev/null && { [ -z "$pid" ] || ! kill -0 "$pid" 2>/dev/null; }; then return 0; fi
    sleep 1
  done
  return 1
}

check_system_conflict() {
  if path_present "$system_root" || path_present "$system_plist" ||
    launchctl print "system/$label" >/dev/null 2>&1; then
    fail '发现系统级安装或未完成的安装；请核实原服务' 'A system-wide or incomplete installation already exists. Check the original service.'
  fi
}

if [ "$install_mode" = darwin-launchdaemon ]; then
  for parent in /Library '/Library/Application Support' /Library/LaunchDaemons; do
    safe_system_parent "$parent" || fail '系统安装父目录必须由 root 管理且普通账号不可写' \
        'System installation parent directories must be managed by root and must not be writable by ordinary users.'
  done
  check_user_services || fail '发现用户级安装或无法核实，保留原服务和身份' \
      'A per-user installation exists or could not be ruled out. The original service and identity were retained.'
else
  check_system_conflict
  owned_dir "$account_home" && ensure_dir "$library" && ensure_dir "$support" && ensure_dir "$plist_dir" ||
    fail '账号安装目录属主、权限或路径无效' 'The account installation directory has an invalid owner, permissions or path.'
fi

if [ -n "$update_agent$replace_agent" ]; then
  if [ "$install_mode" = darwin-launchdaemon ]; then
    verify_system_job || fail '无法核实系统服务文件、权限或专用账号' 'Could not verify the system service files, permissions or service account.'
  else
    owned_dir "$root" && [ "$(stat -f %Lp "$root")" = 700 ] &&
      owned_dir "$state_dir" && owned_file "$plist" 600 && owned_file "$binary" 700 ||
      fail '找不到与当前账号匹配的标准 LaunchAgent' 'No standard LaunchAgent matching this account was found.'
  fi
  valid_update_argument || fail '原服务启动参数不匹配' 'Unexpected service arguments.'
  if [ -n "$replace_agent" ]; then
    plutil -lint "$plist" >/dev/null &&
      [ "$(plutil -extract Label raw -o - "$plist")" = "$label" ] &&
      [ "$(plutil -extract ProgramArguments.0 raw -o - "$plist")" = "$binary" ] &&
      [ "$(plutil -extract ProgramArguments.1 raw -o - "$plist")" = -endpoint ] &&
      [ "$(plutil -extract ProgramArguments.2 raw -o - "$plist")" = "$endpoint" ] &&
      [ "$(plutil -extract ProgramArguments.3 raw -o - "$plist")" = -state ] &&
      [ "$(plutil -extract ProgramArguments.4 raw -o - "$plist")" = "$state" ] &&
      ! plutil -extract Program raw -o - "$plist" >/dev/null 2>&1 ||
      fail '原服务的程序、状态路径或接入地址不匹配' 'The original service executable, state path or endpoint does not match.'
    if job_read >/dev/null && ! job_matches; then fail '当前 launchd 任务定义存在冲突' \
        'The current launchd job definition conflicts with the expected one.'; fi
  else
    job_matches && [ "$(ps -o uid= -p "$(job_pid)" | awk '{print $1}')" = "$runtime_uid" ] ||
      fail '找不到按原定义运行的 launchd 任务' 'No running launchd job matches the original definition.'
  fi
else
  if path_present "$plist" || job_read >/dev/null || pgrep -x opscairn-agent >/dev/null; then
    fail '已存在 Agent 进程、服务或配置，请先核实原安装' \
        'An Agent process, service or configuration already exists. Check the original installation first.'
  fi
  if [ "$install_mode" = darwin-launchdaemon ]; then
    mkdir -m 755 "$root" || fail '已有系统目录，请先核实' 'The system installation directory already exists. Inspect it before continuing.'
    if ! check_user_services; then
      rmdir "$root"
      fail '发现用户级安装或无法核实，保留原服务和身份' \
          'A per-user installation exists or could not be ruled out. The original service and identity were retained.'
    fi
  else
    mkdir -m 700 "$root" || fail '已有安装或身份目录，请先核实' \
        'An installation or identity directory already exists. Inspect it before continuing.'
    if (check_system_conflict); then
      mkdir -m 700 "$state_dir" || fail '无法创建身份目录' 'Could not create the identity directory.'
    else
      rmdir "$root"
      exit 1
    fi
  fi
fi

lock=$root/.install.lock
mkdir "$lock" 2>/dev/null || fail '有其他安装／更新操作，或上一次操作仍待核实' \
    'Another install or update is in progress, or a previous operation still needs verification.'
work=
plist_tmp=
update_needs_restart=false
binary_replaced=false
published_plist=false
success=false
saved_release=false
policy_changed=false
disabled=false
policy=$root/disable-remote-update
apply_policy() {
  if [ "$disabled" = true ]; then
    if ! path_present "$policy"; then mkdir "$policy"; fi
  elif path_present "$policy"; then
    rmdir "$policy"
  fi
  if [ -n "$update_agent$replace_agent" ]; then
    cp -p "$plist" "$work/job.plist"
    if plutil -extract ProgramArguments.5 raw -o - "$plist" >/dev/null 2>&1; then
      plutil -remove ProgramArguments.5 "$work/job.plist"
    fi
    if [ "$disabled" = true ] && [ "$supports_update" = true ]; then
      plutil -insert ProgramArguments.5 -string --disable-remote-update "$work/job.plist"
    fi
    mv -f "$work/job.plist" "$plist"
  fi
}

cleanup() {
  local status=$?
  trap - EXIT HUP INT TERM
  finish_step failed
  set +e
  if [ "$success" = false ]; then
    if [ "$update_needs_restart" = true ]; then
      if [ "$binary_replaced" = true ] && job_matches; then unload_job; fi
      if ! job_read >/dev/null; then
        if [ "$policy_changed" = true ]; then
          mv -f "$work/previous.plist" "$plist"
          if [ "$was_disabled" = true ]; then mkdir -p "$policy"; else rmdir "$policy" 2>/dev/null || :; fi
        fi
        if [ "$saved_release" = true ]; then
          as_agent "$work/previous-agent" -internal-darwin-release restore "$state" || work=
        fi
      fi
      if [ -z "$work" ]; then :; elif [ "$binary_replaced" = false ] && job_matches; then
        : # The original binary and job are still in place.
      elif ! job_read >/dev/null &&
        { [ "$binary_replaced" = false ] || mv -f "$work/previous-agent" "$binary"; }; then
        if load_job; then
          message '[回滚] 已恢复原服务' '[Rollback] Previous service restored' >&2
        else
          message '旧二进制已恢复，请核对 launchd 服务' 'The previous binary was restored. Check the launchd service.' >&2
        fi
      else
        message '无法确认回滚，旧二进制保留在安装目录下的临时目录，请人工核实' 'Rollback could not be confirmed. Check the previous binary retained in the temporary directory under the installation directory.' >&2
        work=
      fi
    elif [ "$published_plist" = true ]; then
      if job_matches; then unload_job; fi
      message '安装未确认；本地身份和服务配置保留，请先核实 Panel' 'Installation was not confirmed. The local identity and service configuration were retained. Check Panel before retrying.' >&2
    fi
  fi
  [ -z "$plist_tmp" ] || rm -f "$plist_tmp"
  if [ -n "$work" ]; then
    rm -f "$work"/{agent.tar.gz,opscairn-agent,previous-agent,job.plist,previous.plist,controlplane-ca.pem,entry-list}
    rmdir "$work"
  fi
  rmdir "$lock"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

work=$(mktemp -d "$root/.install.XXXXXXXX")
if path_present "$policy" || { [ -f "$plist" ] && plutil -extract ProgramArguments.5 raw -o - "$plist" >/dev/null 2>&1; }; then
  disabled=true
fi
was_disabled=$disabled
case "$remote_choice" in
  --disable-remote-update) disabled=true ;;
  --enable-remote-update) disabled=false ;;
esac
old_support=false
if [ -n "$update_agent$replace_agent" ] && [ "$(as_agent "$binary" --service-template-version 2>/dev/null || :)" = 2 ]; then
  old_support=true
fi
if [ -n "$update_agent" ]; then
  if [ "$old_support" = true ]; then
    installed=$(as_agent "$binary" -internal-darwin-release version "$state")
  else
    installed=$(as_agent "$binary" -version)
  fi
  [ "$installed" = "$update_from" ] || fail '本机版本与 Panel 记录不一致' \
      'The installed version does not match the version recorded in Panel.'
  quiet as_agent "$binary" -state "$state" -check-update-agent "$update_agent"
fi

manager=LaunchAgent
if [ "$install_mode" = darwin-launchdaemon ]; then manager=LaunchDaemon; fi
banner "${update_from:+$update_from -> }$version" "macOS / $package_arch" "$manager"
ensure_smartmontools || message '[提示] 未确认 smartmontools 7.3+，磁盘健康采集可能受限' \
  '[Note] Could not confirm smartmontools 7.3+. Disk health monitoring may be limited.' >&2
download_step
download_file --disable -fSL --proto "$protocols" --proto-redir '=https' --tlsv1.2 --output "$work/agent.tar.gz" "${server%/}/api/agent/artifacts/$asset" ||
  fail 'Agent 安装包下载失败' 'Could not download the Agent package.'
verify_step
matches_sha256 "$expected" "$work/agent.tar.gz" || fail 'Agent 安装包 SHA-256 校验失败' 'The Agent package SHA-256 did not match.'
tar -tzf "$work/agent.tar.gz" > "$work/entry-list"
# Older packages contain only the executable. Current packages add two notices.
case "$(LC_ALL=C sort "$work/entry-list")" in
  opscairn-agent|"$(printf '%s\n' LICENSE THIRD-PARTY-NOTICES.txt opscairn-agent)") ;;
  *) fail 'Agent 安装包结构无效' 'The Agent package layout is invalid.' ;;
esac
tar -xOzf "$work/agent.tar.gz" opscairn-agent > "$work/opscairn-agent"
chmod "$binary_mode" "$work/opscairn-agent"
if [ "$install_mode" = darwin-launchdaemon ]; then
  chmod 711 "$work"
  if [ -z "$update_agent$replace_agent" ]; then create_system_account; fi
fi
[ "$(as_agent "$work/opscairn-agent" -version)" = "$version" ] || fail 'Agent 二进制版本与安装清单不一致' \
    'The Agent binary version does not match the installation manifest.'

supports_update=false
if [ "$(as_agent "$work/opscairn-agent" --service-template-version 2>/dev/null || :)" = 2 ]; then supports_update=true; fi
if [ -n "$update_agent" ]; then
  step 2 '核对身份并备份当前版本' 'Verify identity and back up current version'
  quiet as_agent "$work/opscairn-agent" -state "$state" -check-update-agent "$update_agent"
  cp -p "$binary" "$work/previous-agent"
  step 3 '替换程序并重启服务' 'Replace executable and restart service'
  update_needs_restart=true
  unload_job || fail '无法确认旧服务已停止；未替换二进制' 'Could not confirm the old service stopped. Its binary was not replaced.'
  if [ "$old_support" = true ]; then
    as_agent "$binary" -internal-darwin-release save "$state"
    saved_release=true
  fi
  cp -p "$plist" "$work/previous.plist"
  policy_changed=true
  apply_policy
  binary_replaced=true
  mv -f "$work/opscairn-agent" "$binary"
  load_job || fail '新服务未稳定启动，正在恢复旧版' 'The new service did not stay running. Restoring the previous version.'
  if [ "$saved_release" = true ]; then
    as_agent "$work/previous-agent" -internal-darwin-release finish "$state"
  fi
else
  curl --disable -fsS --proto "$protocols" --tlsv1.2 --output "$work/controlplane-ca.pem" "${server%/}/api/agent/ca.pem" ||
    fail 'Agent CA 下载失败' 'Could not download the Agent CA.'
  if [ -n "$ca_sha256" ]; then
    matches_sha256 "$ca_sha256" "$work/controlplane-ca.pem" || fail 'Agent CA SHA-256 校验失败' \
        'The Agent CA SHA-256 did not match.'
  fi

  if [ "$install_mode" = darwin-launchdaemon ]; then chmod 644 "$work/controlplane-ca.pem"; fi
  if [ -n "$replace_agent" ]; then
    step 2 '重新接入 Panel' 'Re-enroll with Panel'
    quiet as_agent "$work/opscairn-agent" -state "$state" -token "$token" -check-replacement "$replace_agent"
    if job_read >/dev/null; then unload_job || fail '无法确认旧任务已停止；未注册' \
        'Could not confirm the old job stopped. Enrollment was not attempted.'; fi
    quiet as_agent "$work/opscairn-agent" -endpoint "$endpoint" -state "$state" -ca "$work/controlplane-ca.pem" -token "$token" -replace-agent "$replace_agent" -enroll-only ||
      fail '恢复未确认；先核实 Panel 和本地身份，勿重放原命令' \
          'Recovery was not confirmed. Check Panel and the local identity before issuing another command.'
    token=
    step 3 '启动原服务' 'Start existing service'
    supports_update=$old_support
    apply_policy
    load_job || fail '新身份已保存，原服务未稳定启动；保留材料，请核实 Panel 和原服务' \
        'The new identity was saved but the original service did not stay running. Check Panel and the original service before retrying.'
    success=true
    install_result '已重新接入，服务已启动' 'Agent re-enrolled and running'
    exit 0
  fi
  step 2 '注册 Agent' 'Enroll Agent'
  plist_tmp=$(mktemp "$plist_dir/.$label.XXXXXXXX")
  printf '{}\n' > "$plist_tmp"
  plutil -convert xml1 "$plist_tmp"
  plutil -insert Label -string "$label" "$plist_tmp"
  plutil -insert ProgramArguments -json '[]' "$plist_tmp"
  i=0
  for arg in "$binary" -endpoint "$endpoint" -state "$state"; do
    plutil -insert "ProgramArguments.$i" -string "$arg" "$plist_tmp"
    i=$((i+1))
  done
  apply_policy
  if [ "$disabled" = true ] && [ "$supports_update" = true ]; then
    plutil -insert ProgramArguments.5 -string --disable-remote-update "$plist_tmp"
  fi
  plutil -insert EnvironmentVariables -json '{}' "$plist_tmp"
  plutil -insert EnvironmentVariables.HOME -string "$account_home" "$plist_tmp"
  if [ "$install_mode" = darwin-launchdaemon ]; then
    plutil -insert UserName -string "$daemon_account" "$plist_tmp"
    plutil -insert InitGroups -bool YES "$plist_tmp"
  fi
  plutil -insert RunAtLoad -bool YES "$plist_tmp"
  plutil -insert KeepAlive -bool YES "$plist_tmp"
  plutil -insert ExitTimeOut -integer 45 "$plist_tmp"
  plutil -insert Umask -integer 63 "$plist_tmp"
  plutil -insert StandardOutPath -string "$log_path" "$plist_tmp"
  plutil -insert StandardErrorPath -string "$log_path" "$plist_tmp"
  plutil -lint "$plist_tmp" >/dev/null

  ln "$work/opscairn-agent" "$binary" || fail '可执行文件已存在；原文件已保留' 'The executable already exists. The original file was retained.'
  touch "$root/registration-attempt"
  if ! quiet as_agent "$binary" -endpoint "$endpoint" -state "$state" -ca "$work/controlplane-ca.pem" -token "$token" -enroll-only; then
    fail '注册未确认，令牌可能已消费，请先核实 Panel、本地身份和尝试记录' \
        'Enrollment was not confirmed and the token may have been used. Check Panel, the local identity and the attempt record before retrying.'
  fi
  token=
  step 3 '配置并启动服务' 'Configure and start service'
  ln "$plist_tmp" "$plist" || fail '服务配置已存在；原文件已保留' 'The service configuration already exists. The original file was retained.'
  rm "$plist_tmp"
  plist_tmp=
  published_plist=true
  # The private archive was linked into place. Drop the staging link before
  # checking the privileged executable's link count.
  rm "$work/opscairn-agent"
  load_job || fail 'launchd 服务未稳定启动' 'The launchd service did not stay running.'
fi

success=true
if [ -n "$update_agent" ]; then
  install_result "Agent 已更新至 $version，服务已启动" "Agent updated to $version and running"
else
  install_result 'Agent 服务已启动' 'Agent service started' 'Agent 安装成功！' 'Agent installed successfully!'
fi
}
install_macos_agent "$@"
