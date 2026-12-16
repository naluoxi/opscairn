# Inserted into the outer install function so streaming still parses first.
configure_linux_service() {
  local pid1
  pid1=$(readlink /proc/1/exe) || fail '无法识别 PID 1，未修改 Agent 安装' \
      'Could not identify PID 1. The installation was left unchanged.'
  local systemd_unit=/etc/systemd/system/opscairn-agent.service
  local init_unit=/etc/init.d/opscairn-agent
  local busybox_unit=/etc/init.d/S90opscairn-agent
  state_dir=/var/lib/opscairn-agent
  install_lock=/run/opscairn-agent-install.lock
  case "${pid1##*/}" in
    systemd)
      [ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1 ||
        fail 'systemd 服务管理器不可用，未修改 Agent 安装' 'The systemd service manager is unavailable. The installation was left unchanged.'
      case "$(systemctl is-system-running 2>/dev/null || true)" in
        running|degraded) ;;
        *) fail 'systemd 尚未就绪，未修改 Agent 安装' 'systemd is not ready. The installation was left unchanged.' ;;
      esac
      init_kind=systemd
      unit=$systemd_unit
      ;;
    procd)
      [ -r /etc/openwrt_release ] && [ -x /etc/rc.common ] &&
        command -v ubus >/dev/null 2>&1 && command -v jsonfilter >/dev/null 2>&1 &&
        procd_service_info >/dev/null 2>&1 ||
        fail 'OpenWrt procd 服务管理器不可用，未修改 Agent 安装' \
            'The OpenWrt procd service manager is unavailable. The installation was left unchanged.'
      if [ ! -d /run ]; then
        [ -d /var/run ] && [ -O /var/run ] || fail 'OpenWrt 运行目录不可用，未修改 Agent 安装' \
            'The OpenWrt runtime directory is unavailable. The installation was left unchanged.'
        install_lock=/var/run/opscairn-agent-install.lock
      fi
      init_kind=procd
      unit=$init_unit
      # OpenWrt mounts /var on temporary storage.
      state_dir=/etc/opscairn-agent
      ;;
    init|busybox|busybox.static|openrc-init)
      if [ "${pid1##*/}" = openrc-init ] || [ -e /run/openrc/softlevel ] ||
        awk -F: '
          !/^[[:space:]]*#/ && $3 ~ /^(sysinit|wait|once)$/ &&
          $4 ~ /^[[:space:]]*([^[:space:]]*\/)?openrc([[:space:]]|$)/ { found=1 }
          END { exit !found }
        ' /etc/inittab 2>/dev/null; then
        [ -e /run/openrc/softlevel ] && [ -x /sbin/openrc-run ] &&
          command -v rc-service >/dev/null 2>&1 && command -v rc-update >/dev/null 2>&1 ||
          fail '启动链使用 OpenRC，但服务管理器不可用，未修改 Agent 安装' \
              'The system boots with OpenRC but its service manager is unavailable. The installation was left unchanged.'
        init_kind=openrc
        unit=$init_unit
      else
        case "${pid1##*/}" in
          init)
            LC_ALL=C grep -aiq sysvinit /proc/1/exe &&
              command -v update-rc.d >/dev/null 2>&1 && [ -x /etc/init.d/rc ] &&
              grep -Eq '^[^#]*:wait:[[:space:]]*/etc/init.d/rc[[:space:]]' /etc/inittab 2>/dev/null ||
              fail '无法确认 PID 1 和启动规则为受支持的 SysVinit 布局，未修改 Agent 安装' \
                  'PID 1 and the boot rules do not identify a supported SysVinit layout. The installation was left unchanged.'
            init_kind=sysvinit
            unit=$init_unit
            ;;
          *)
            [ -x /etc/init.d/rcS ] && [ -x /etc/init.d/rcK ] &&
              grep -Eq '^[^#]*:sysinit:[[:space:]]*/etc/init.d/rcS[[:space:]]*$' /etc/inittab 2>/dev/null &&
              grep -Eq '^[^#]*:shutdown:[[:space:]]*/etc/init.d/rcK[[:space:]]*$' /etc/inittab &&
              grep -Eq '^[[:space:]]*for [[:alnum:]_]+ in /etc/init.d/S[?][?][*][[:blank:]]*;[[:space:]]*do' /etc/init.d/rcS &&
              grep -Eq '^[[:space:]]*for [[:alnum:]_]+ in [$][(]ls -r /etc/init.d/S[?][?][*][)][[:blank:]]*;[[:space:]]*do' /etc/init.d/rcK ||
              fail 'BusyBox init 的 rcS/rcK 启动规则无法确认，未修改 Agent 安装' \
                  'Could not verify the BusyBox init rcS/rcK boot rules. The installation was left unchanged.'
            init_kind=busybox-init
            unit=$busybox_unit
            ;;
        esac
      fi
      ;;
    *) fail '无法确认受支持的 Linux 服务管理器，未修改 Agent 安装' \
        'Could not identify a supported Linux service manager. The installation was left unchanged.' ;;
  esac
  local other
  for other in "$systemd_unit" "$init_unit" "$busybox_unit"; do
    [ "$other" = "$unit" ] || { [ ! -e "$other" ] && [ ! -L "$other" ]; } ||
      fail '发现其他 init 方式的 Agent 服务文件，请先核实原部署，未修改 Agent 安装' \
          'Found an Agent service for another init system. Check the original deployment before continuing.'
  done
  [ ! -L "$unit" ] || fail '安装路径不能是符号链接' 'The installation path must not be a symbolic link.'
  if [ -e "$unit" ] && [ "$init_kind" != systemd ]; then
    [ -f "$unit" ] && [ -x "$unit" ] && [ -O "$unit" ] &&
      grep -Fxq '# Managed by the OpsCairn Linux installer' "$unit" &&
      grep -Fxq "install_method='linux-$init_kind'" "$unit" ||
      fail '已有同名 init 脚本不属于标准 Agent 安装，未修改' \
          'An existing init script has the same name and is not a standard Agent installation. It was left in place.'
  fi
}

procd_service_info() {
  ubus -t 2 call service list '{"name":"opscairn-agent"}'
}

service_command() {
  case "$init_kind" in
    systemd) systemctl "$1" opscairn-agent.service ;;
    procd)
      [ -x "$unit" ] || return 1
      case "$1" in
        stop)
          local info pid path attempt
          path=$(managed_binary) || return 1
          info=$(procd_service_info) || return 1
          pid=$(jsonfilter -s "$info" -e '@["opscairn-agent"].instances.agent.pid') || pid=
          if [ -n "$pid" ]; then
            [[ "$pid" =~ ^[1-9][0-9]*$ ]] && [ "$path" -ef "/proc/$pid/exe" ] || return 1
          fi
          "$unit" stop 9>&- || return 1
          if [ -n "$pid" ]; then
            for ((attempt=0; attempt<35; attempt++)); do
              [ "$path" -ef "/proc/$pid/exe" ] || break
              sleep 1
            done
            [ ! "$path" -ef "/proc/$pid/exe" ] || return 1
          fi
          info=$(procd_service_info) || return 1
          [ "$(jsonfilter -s "$info" -e '@["opscairn-agent"].instances.agent.running')" != true ] ;;
        *) "$unit" "$1" 9>&- ;;
      esac
      ;;
    openrc) [ -x "$unit" ] && rc-service opscairn-agent "$1" 9>&- ;;
    *) [ -x "$unit" ] && "$unit" "$1" 9>&- ;;
  esac
}

service_active() {
  case "$init_kind" in
    systemd) systemctl is-active --quiet opscairn-agent.service ;;
    procd|openrc) running_service_binary >/dev/null 2>&1 ;;
    *) service_command status >/dev/null 2>&1 ;;
  esac
}

service_wait_active() {
  local attempt
  for attempt in 1 2 3 4 5; do
    service_active && return 0
    sleep 1
  done
  return 1
}

service_enabled() {
  case "$init_kind" in
    systemd) systemctl is-enabled --quiet opscairn-agent.service 2>/dev/null ;;
    procd) service_command enabled ;;
    openrc) [ -L /etc/runlevels/default/opscairn-agent ] && [ /etc/runlevels/default/opscairn-agent -ef "$unit" ] ;;
    sysvinit)
      local link
      for link in /etc/rc[2345].d/S??opscairn-agent; do
        if [ -L "$link" ] && [ "$link" -ef "$unit" ]; then
          return 0
        fi
      done
      return 1 ;;
    busybox-init) [ -x "$unit" ] ;;
  esac
}

service_enable() {
  case "$init_kind" in
    systemd|procd) service_command enable ;;
    openrc) rc-update add opscairn-agent default ;;
    sysvinit) update-rc.d opscairn-agent defaults && update-rc.d opscairn-agent enable ;;
    busybox-init) ;;
  esac
}

service_disable() {
  case "$init_kind" in
    systemd|procd) service_command disable ;;
    openrc)
      if [ "${1:-}" = remove ]; then
        local link runlevel
        for link in /etc/runlevels/*/opscairn-agent; do
          [ -L "$link" ] || continue
          runlevel=${link%/*}
          rc-update delete opscairn-agent "${runlevel##*/}" || return 1
        done
      elif service_enabled; then
        rc-update delete opscairn-agent default
      fi
      ;;
    sysvinit)
      if [ "${1:-}" = remove ]; then
        update-rc.d -f opscairn-agent remove
      else
        update-rc.d opscairn-agent disable
      fi
      ;;
    busybox-init) ;;
  esac
}

service_reload() {
  if [ "$init_kind" = systemd ]; then
    systemctl daemon-reload
  fi
}

systemd_property() {
  local result
  result=$(systemctl show -p "$1" opscairn-agent.service) || return 1
  [[ "$result" == "$1="* && "$result" != *$'\n'* ]] || return 1
  printf '%s\n' "${result#*=}"
}

service_pid() {
  case "$init_kind" in
    systemd) systemd_property MainPID ;;
    procd)
      procd_service_info |
        jsonfilter -e '@["opscairn-agent"].instances.agent.pid' ;;
    openrc)
      local pid
      [ -f /run/opscairn-agent.pid ] && [ ! -L /run/opscairn-agent.pid ] &&
        read -r pid < /run/opscairn-agent.pid && printf '%s\n' "$pid" ;;
    *) service_command pid ;;
  esac
}

managed_binary() {
  local configured path
  if [ "$init_kind" = systemd ]; then
    [ "$(systemd_property FragmentPath)" = "$unit" ] || return 1
    configured=$(systemd_property ExecStart) || return 1
    [[ "$configured" == '{ path='*' ;'* ]] || return 1
    path=${configured#'{ path='}
    path=${path%%' ;'*}
  elif [ "$init_kind" = procd ] || [ "$init_kind" = openrc ]; then
    path=$(sed -n "s/^agent_binary='\([^']*\)'$/\1/p" "$unit") || return 1
  else
    path=$(service_command binary) || return 1
  fi
  [[ "$path" =~ ^/usr/local/lib/opscairn-agent/[A-Za-z0-9][A-Za-z0-9_.-]*/opscairn-agent$ ]] &&
    [ ! -L /usr/local/lib/opscairn-agent ] && [ ! -L "${path%/*}" ] && [ ! -L "$path" ] &&
    [ -f "$path" ] && [ -O "$path" ] || return 1
  printf '%s\n' "$path"
}

running_service_binary() {
  local path pid
  path=$(managed_binary) || return 1
  pid=$(service_pid) || return 1
  [[ "$pid" =~ ^[1-9][0-9]*$ ]] && [ "$path" -ef "/proc/$pid/exe" ] || return 1
  printf '%s\n' "$path"
}

uninstall_linux_service() {
  if [ ! -e "$unit" ]; then
    printf '\n%s\n' '----------------------------------------' >&2 || :
    printf '%s\n' 'Agent 服务未安装。身份材料已保留。'
    printf '%s\n' 'The Agent service is not installed. The identity files were retained.' >&2 || :
    return
  fi
  local installed_binary
  installed_binary=$(managed_binary) || fail 'Agent 服务不属于标准安装，请使用原部署方式卸载' \
      'The Agent service is nonstandard. Use the original deployment method to uninstall it.'
  service_command stop || fail '无法停止 Agent，未移除服务文件' 'Could not stop the Agent. The service files were retained.'
  if service_active; then
    fail 'Agent 仍在运行，未移除服务文件' 'The Agent is still running. The service files were retained.'
  fi
  service_disable remove || fail '无法移除 Agent 自启规则' 'Could not remove the Agent startup rules.'
  rm -f -- "$unit"
  service_reload
  rm -f -- "$installed_binary"
  rmdir "${installed_binary%/*}" /usr/local/lib/opscairn-agent 2>/dev/null || true
  sync
  printf '\n%s\n' '----------------------------------------' >&2 || :
  printf '%s\n' 'Agent 服务已卸载。身份与历史版本目录已保留。'
  printf '%s\n' 'Agent service uninstalled. Identity files and previous version directories were retained.' >&2 || :
}

write_linux_init_script() {
  if [ "$init_kind" = procd ]; then
    cat <<'PROCD_HEADER'
#!/bin/sh /etc/rc.common
# Managed by the OpsCairn Linux installer
START=90
STOP=10
USE_PROCD=1
PROCD_HEADER
    printf "agent_binary='%s'\nendpoint='%s'\nstate_dir='%s'\ninstall_method='linux-procd'\n" "$binary" "$endpoint" "$state_dir"
    cat <<'PROCD_BODY'

start_service() {
  procd_open_instance agent
  procd_set_param command "$agent_binary" --endpoint "$endpoint" --state "$state_dir/agent-state.json"
  procd_set_param env "OPSCAIRN_LINUX_INSTALL_METHOD=$install_method"
  procd_set_param term_timeout 30
  procd_set_param stdout 1
  procd_set_param stderr 1
  procd_close_instance
}
PROCD_BODY
    return
  fi
  if [ "$init_kind" = openrc ]; then
    cat <<'OPENRC_HEADER'
#!/sbin/openrc-run
# Managed by the OpsCairn Linux installer
description='OpsCairn Agent'
OPENRC_HEADER
    printf "agent_binary='%s'\nendpoint='%s'\ninstall_method='linux-openrc'\n" "$binary" "$endpoint"
    cat <<'OPENRC_BODY'
command="$agent_binary"
directory=/var/lib/opscairn-agent
command_args="--endpoint $endpoint --state $directory/agent-state.json"
command_background=true
pidfile=/run/opscairn-agent.pid
retry=TERM/30
umask=077
output_log="$directory/agent.log"
error_log="$output_log"
export OPSCAIRN_LINUX_INSTALL_METHOD=$install_method

depend() {
  use net dns logger
}
OPENRC_BODY
    return
  fi
  cat <<'INIT_HEADER'
#!/bin/sh
# Managed by the OpsCairn Linux installer
### BEGIN INIT INFO
# Provides:          opscairn-agent
# Required-Start:    $network $remote_fs
# Required-Stop:     $network $remote_fs
# Default-Start:     2 3 4 5
# Default-Stop:      0 1 6
# Short-Description: OpsCairn Agent
### END INIT INFO
INIT_HEADER
  printf "agent_binary='%s'\nendpoint='%s'\ninstall_method='linux-%s'\n" "$binary" "$endpoint" "$init_kind"
  cat <<'INIT_BODY'
state_dir=/var/lib/opscairn-agent
run_dir=/run/opscairn-agent
pidfile=$run_dir/agent.pid

matching_pid() {
  [ -f "$pidfile" ] && [ ! -L "$pidfile" ] || return 1
  read -r pid < "$pidfile" || return 1
  case "$pid" in ''|0|1|*[!0-9]*) return 1 ;; esac
  [ "$agent_binary" -ef "/proc/$pid/exe" ]
}

start_agent() {
  matching_pid && return 0
  umask 077
  cd "$state_dir" || return 1
  OPSCAIRN_LINUX_INSTALL_METHOD=$install_method "$agent_binary" --endpoint "$endpoint" \
    --state "$state_dir/agent-state.json" </dev/null >> "$state_dir/agent.log" 2>&1 8>&- &
  child=$!
  printf '%s\n' "$child" > "$pidfile" || return 1
  for attempt in 1 2 3 4 5; do
    matching_pid && return 0
    kill -0 "$child" 2>/dev/null || break
    sleep 1
  done
  return 1
}

stop_agent() {
  if matching_pid; then
    kill -TERM "$pid" || { matching_pid && return 1; }
    remaining=30
    while matching_pid && [ "$remaining" -gt 0 ]; do
      sleep 1
      remaining=$((remaining - 1))
    done
    matching_pid && return 1
  fi
  rm -f -- "$pidfile"
}

case "${1:-}" in
  binary) printf '%s\n' "$agent_binary"; exit ;;
  status) matching_pid; exit ;;
  pid) matching_pid && printf '%s\n' "$pid"; exit ;;
  start|stop|restart|force-reload) ;;
  *) printf '%s\n' 'Usage: opscairn-agent {start|stop|restart|force-reload|status}' >&2; exit 2 ;;
esac
[ ! -L "$run_dir" ] && install -d -m 700 "$run_dir" && [ -O "$run_dir" ] || exit 1
exec 8>"$run_dir/service.lock"
flock -w 35 8 || exit 1
case "$1" in
  start) start_agent ;;
  stop) stop_agent ;;
  restart|force-reload) stop_agent && start_agent ;;
esac
INIT_BODY
}
