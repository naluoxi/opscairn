# Capture the user's locale before macOS sets LC_ALL=C for parsing.
case "${LC_ALL:-${LC_MESSAGES:-${LANG:-}}}" in
  [zZ][hH]*) installer_zh=true ;;
  *) installer_zh=false ;;
esac
case "${LC_ALL:-${LC_CTYPE:-${LANG:-}}}" in
  *[uU][tT][fF]-8*|*[uU][tT][fF]8*) installer_utf8=true ;;
  *) installer_utf8=false ;;
esac

message() {
  if [ "$installer_zh" = true ]; then printf '%s\n' "$1"; else printf '%s\n' "$2"; fi || :
}

progress_tty=false
spinner_pid=
banner() {
  local release=$1 platform=$2 manager=$3 width=${COLUMNS:-} size
  if [ -t 2 ] && [ "${TERM:-}" != dumb ]; then
    if [ -z "$width" ]; then
      size=$(stty size <&2 2>/dev/null) || size=
      width=${size##* }
    fi
    if ! [[ $width =~ ^[1-9][0-9]*$ ]] || [ "$width" -ge 52 ]; then progress_tty=true; fi
  fi
  if [ "$progress_tty" = false ]; then
    printf 'OpsCairn Agent  %s  |  %s  |  %s\n' "$release" "$platform" "$manager" >&2 || :
    return
  fi

  ui_white= ui_blue= ui_dim= ui_green= ui_red= ui_reset=
  if [ -z "${NO_COLOR+x}" ]; then
    ui_white=$'\033[1;97m' ui_blue=$'\033[1;94m' ui_dim=$'\033[90m'
    ui_green=$'\033[1;32m' ui_red=$'\033[1;31m' ui_reset=$'\033[0m'
  fi
  if [ "$installer_utf8" = true ]; then
    ui_ok='✓' ui_failed='✗'
    ui_frames='⠋ ⠙ ⠹ ⠸ ⠼ ⠴ ⠦ ⠧ ⠇ ⠏'
    printf '\n %s%s%s%s%s\n %s%s%s%s%s\n %s%s%s%s%s\n\n %sAgent %s · %s · %s%s\n\n' \
      "$ui_white" '╔═╗╔═╗╔═╗' "$ui_blue" '╔═╗╔═╗╦╦═╗╔╗╔' "$ui_reset" \
      "$ui_white" '║ ║╠═╝╚═╗' "$ui_blue" '║  ╠═╣║╠╦╝║║║' "$ui_reset" \
      "$ui_white" '╚═╝╩  ╚═╝' "$ui_blue" '╚═╝╩ ╩╩╩╚═╝╚╝' "$ui_reset" \
      "$ui_dim" "$release" "${platform/ \/ / }" "$manager" "$ui_reset" >&2 || :
  else
    ui_ok='+' ui_failed='x'
    ui_frames='| / - \'
    printf '\n OpsCairn Agent %s | %s | %s\n\n' "$release" "$platform" "$manager" >&2 || :
  fi
}

finish_step() {
  [ -n "$spinner_pid" ] || return 0
  kill "$spinner_pid" 2>/dev/null || :
  wait "$spinner_pid" 2>/dev/null || :
  spinner_pid=
  local color=$ui_green mark=$ui_ok
  if [ "$1" = failed ]; then color=$ui_red mark=$ui_failed; fi
  printf '\r  %s%s%s  %s\n' "$color" "$mark" "$ui_reset" "$step_label" >&2 || :
}

step() {
  if [ "$progress_tty" = false ]; then
    message "[$1/3] $2" "[$1/3] $3" >&2
    return
  fi
  finish_step ok
  step_label=$(message "$2" "$3")
  printf '     %s' "$step_label" >&2 || :
  # Only animate the first column. Never inherit the installer lock or stdin.
  (
    trap - EXIT HUP INT TERM
    while kill -0 "$$" 2>/dev/null; do
      for frame in $ui_frames; do
        printf '\r  %s%s%s' "$ui_blue" "$frame" "$ui_reset" >&2 || exit
        sleep 0.12 2>/dev/null || sleep 1 || exit
      done
    done
  ) </dev/null >/dev/null 9>&- &
  spinner_pid=$!
}

# Leave the terminal to curl while it prints actual bytes and transfer speed.
download_step() {
  if [ "$progress_tty" = true ]; then
    message ' 下载 Agent 安装包' ' Download Agent package' >&2
  else
    message '[1/3] 下载 Agent 安装包' '[1/3] Download Agent package' >&2
  fi
}

download_file() {
  if [ -t 2 ] && [ "${TERM:-}" != dumb ]; then
    curl "$@"
  else
    curl "$@" --silent --show-error
  fi
}

verify_step() {
  if [ "$progress_tty" = true ]; then
    step 1 '校验安装包和版本' 'Verify package and version'
  else
    message '校验安装包和版本' 'Verify package and version' >&2
  fi
}

install_result() {
  finish_step ok
  if [ "$progress_tty" = true ]; then
    printf '\n ' || :
    message "${3:-$1}" "${4:-$2}"
  else
    message "[完成] $1" "[OK] $2"
  fi
}

fail() {
  finish_step failed
  message "[错误] $1" "[Error] $2" >&2
  exit "${3:-1}"
}

# Keep diagnostics on failure without echoing arguments or routine helper logs.
quiet() {
  local output status
  output=$("$@" 2>&1) && return 0
  status=$?
  finish_step failed
  if [ -n "$output" ]; then printf '%s\n' "$output" >&2 || :; fi
  return "$status"
}
