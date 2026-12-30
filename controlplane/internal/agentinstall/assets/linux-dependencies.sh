# Check the features used by the installer and its service, including BusyBox
# applets that have the right name but may not implement the required flags.
missing_tools() {
  missing=()
  local tool
  for tool in curl install sha256sum stat mktemp cmp; do
    command -v "$tool" >/dev/null 2>&1 || missing+=("$tool")
  done
  if [ -n "$ca_base64" ] && ! command -v base64 >/dev/null 2>&1; then missing+=(base64); fi
  if ! flock -n 8 8<<<'' 2>/dev/null ||
     { [[ $init_kind = sysvinit || $init_kind = busybox-init ]] && ! flock -w 0 8 8<<<'' 2>/dev/null; }; then
    missing+=(flock)
  fi
  if ! (tar -czf - /dev/null | tar -tzf - --no-same-owner --no-same-permissions) >/dev/null 2>&1; then
    missing+=(tar)
  fi
}

ensure_linux_tools() {
  local tool package packages=() missing
  missing_tools
  [ "${#missing[@]}" -gt 0 ] || return 0
  for tool in "${missing[@]}"; do
    case "$tool" in
      cmp) package=diffutils ;;
      flock) case "$manager" in apk|opkg) package=flock ;; *) package=util-linux ;; esac ;;
      curl|tar) package=$tool ;;
      *)
        if [ "$manager" = opkg ] || { [ "$manager" = apk ] && [ -e /etc/openwrt_release ]; }; then
          package=coreutils-$tool
        else
          package=coreutils
        fi ;;
    esac
    # Bash before 4.4 treats an empty array as unset under nounset.
    [[ " ${packages[*]-} " = *" $package "* ]] || packages+=("$package")
  done
  if [ -n "$manager" ]; then
    install_packages "${packages[@]}" || fail "依赖安装失败：${packages[*]}" "Could not install: ${packages[*]}"
    hash -r
    missing_tools
  fi
  [ "${#missing[@]}" -eq 0 ] || fail "缺少可用工具：${missing[*]}" "Missing or incompatible tools: ${missing[*]}"
}

# Entware commonly links /opt to a volume. Check both physical ancestors
# and the directories containing these privileged executables.
trusted_opt_tool() {
  local file=$1 path
  [ -x "$file" ] && [ -f "$file" ] || return 1
  path=/opt
  if [ -L /opt ]; then
    path=$(readlink /opt) || return 1
    [[ $path = /* && $path != */../* ]] || return 1
  fi
  root_managed "${file%/*}" "$file" || return 1
  while [ -n "$path" ]; do
    root_managed "$path" || return 1
    path=${path%/*}
  done
}

smartctl_ready() {
  local binary line
  for binary in "$(command -v smartctl || :)" /opt/sbin/smartctl /opt/bin/smartctl; do
    [ -n "$binary" ] || continue
    if [[ $binary = /opt/* ]]; then trusted_opt_tool "$binary" || continue; fi
    line=$("$binary" --version 2>/dev/null) || continue
    if [[ $line =~ ^smartctl[[:space:]]+([0-9]+)\.([0-9]+) ]] &&
       (( BASH_REMATCH[1] > 7 || (BASH_REMATCH[1] == 7 && BASH_REMATCH[2] >= 3) )); then
      return 0
    fi
  done
  return 1
}

ensure_smartctl() {
  smartctl_ready && return 0
  local manager=$manager
  if [ -z "$manager" ] && trusted_opt_tool /opt/bin/opkg; then
    manager=/opt/bin/opkg
    index_ready=
  fi
  if [ -n "$manager" ]; then
    install_packages smartmontools && hash -r
    smartctl_ready && return 0
  fi
  message '[提示] 未找到 smartctl 7.3+，部分磁盘健康数据可能不可用' \
    '[Note] smartctl 7.3+ unavailable. Some disk health data may be missing.' >&2
}
