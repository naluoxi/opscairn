# POSIX sh, also used before Bash is available. Only use the host's configured feeds.
package_manager() {
  # DSM uses an existing Entware installation only. Its opkg path is verified separately.
  if [ -e /etc/synoinfo.conf ] || [ -e /etc.defaults/synoinfo.conf ]; then return 0; fi
  for pm in apk apt-get dnf yum zypper pacman opkg; do
    if command -v "$pm" >/dev/null 2>&1; then
      case "$(command -v "$pm")" in /opt/*) continue ;; esac
      printf '%s\n' "$pm"
      return
    fi
  done
}

install_packages() {
  case "${LC_ALL:-${LC_MESSAGES:-${LANG:-}}}" in
    [zZ][hH]*) printf '安装依赖 (%s)  %s\n' "$manager" "$*" >&2 ;;
    *) printf 'Installing dependencies (%s)  %s\n' "$manager" "$*" >&2 ;;
  esac
  # Package tools must not consume streamed script input or inherit private file modes.
  (
    umask 022
    cd / || exit 1
    case "$manager" in
      apk)
        if [ "$1" = smartmontools ]; then set -- --upgrade "$@"; fi
        apk add --no-cache "$@" ;;
      apt-get)
        export DEBIAN_FRONTEND=noninteractive
        [ "${index_ready:-}" = yes ] || apt-get update || exit 1
        apt-get install -y --no-install-recommends "$@" ;;
      dnf|yum) "$manager" -y install "$@" ;;
      zypper) zypper --non-interactive install --no-recommends "$@" ;;
      pacman) pacman -S --needed --noconfirm "$@" ;;
      opkg|/opt/bin/opkg)
        [ "${index_ready:-}" = yes ] || "$manager" update || exit 1
        if [ "$1" = smartmontools ] && "$manager" status smartmontools 2>/dev/null | grep -q '^Status: .* installed$'; then
          "$manager" upgrade smartmontools
        else
          "$manager" install "$@"
        fi ;;
      *) exit 1 ;;
    esac
  ) </dev/null 9>&- || return 1
  index_ready=yes
}
