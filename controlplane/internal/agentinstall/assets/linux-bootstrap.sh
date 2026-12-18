#!/bin/sh
# A complete function (including the quoted Bash payload) must arrive before
# even bootstrapping Bash. A truncated curl stream cannot run a partial setup.
bootstrap_agent() {
  unset OPSCAIRN_BOOTSTRAP_INDEX
  if ! command -v bash >/dev/null 2>&1; then
    needs_setup=false
    for arg in "$@"; do
      if [ "$arg" = --server ]; then needs_setup=true; break; fi
    done
    if [ "$needs_setup" = true ] && [ "$(id -u)" = 0 ] && [ "$(uname -s)" = Linux ]; then
# @LINUX_PACKAGES@
      manager=$(package_manager)
      if [ -n "$manager" ]; then
        index_ready=
        install_packages bash || return 1
        export OPSCAIRN_BOOTSTRAP_INDEX=$manager
      fi
    fi
    if ! command -v bash >/dev/null 2>&1; then
      case "${LC_ALL:-${LC_MESSAGES:-${LANG:-}}}" in
        [zZ][hH]*) echo '[错误] 请先安装 Bash，再以 root 权限运行命令' >&2 ;;
        *) echo '[Error] Install Bash and run the command as root.' >&2 ;;
      esac
      return 1
    fi
  fi
  exec bash -s -- "$@" <<'OPSCAIRN_BASH_INSTALLER'
# @LINUX_INSTALLER@
OPSCAIRN_BASH_INSTALLER
}
bootstrap_agent "$@"
