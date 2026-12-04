# Both adapters embed this fixed bootstrap; keep the two copies identical.
shell=${1:-${SHELL:-/bin/sh}}
case "${shell##*/}" in
  bash|zsh|sh|ash|dash) ;;
  *)
    printf '%s\n' 'OpsCairn: unsupported shell for isolated history' >&2
    exit 126
    ;;
esac
_oc_original_umask=$(umask)
umask 077
OPSCAIRN_INIT_DIR=$(mktemp -d "${TMPDIR:-/tmp}/opscairn-shell.XXXXXX") || exit 125
export OPSCAIRN_INIT_DIR
# On a bootstrap failure, remove only our known files. Successful exec replaces
# this shell; the interactive wrapper cleans up after sourcing the startup files.
_oc_bootstrap_cleanup() {
  command rm -f -- "$OPSCAIRN_INIT_DIR/rc" "$OPSCAIRN_INIT_DIR/.zshenv" "$OPSCAIRN_INIT_DIR/.zprofile" "$OPSCAIRN_INIT_DIR/.zshrc" "$OPSCAIRN_INIT_DIR/.zlogin"
  command rmdir -- "$OPSCAIRN_INIT_DIR"
}
trap _oc_bootstrap_cleanup 0
export OPSCAIRN_ORIGINAL_ENV=${ENV-}
export OPSCAIRN_ORIGINAL_ZDOTDIR=${ZDOTDIR:-$HOME}
export HISTFILE=/dev/null SAVEHIST=0

# Bash's rc wrapper also serves as ENV for POSIX interactive shells.
cat > "$OPSCAIRN_INIT_DIR/rc" <<'RC' || exit 125
# Load the normal login environment (including profile.d through /etc/profile).
[ ! -r /etc/profile ] || . /etc/profile
if [ -n "${BASH_VERSION-}" ]; then
  _oc_profile_loaded=
  for _oc_profile in "$HOME/.bash_profile" "$HOME/.bash_login" "$HOME/.profile"; do
    if [ -r "$_oc_profile" ]; then
      . "$_oc_profile"
      _oc_profile_loaded=1
      break
    fi
  done
  # As with a Bash login, an existing profile owns sourcing .bashrc.
  # Without a personal login profile, load .bashrc directly.
  if [ -z "$_oc_profile_loaded" ] && [ -r "$HOME/.bashrc" ]; then
    . "$HOME/.bashrc"
  fi
else
  [ ! -r "$HOME/.profile" ] || . "$HOME/.profile"
  _oc_user_env=${ENV-}
  if [ "$_oc_user_env" = "$OPSCAIRN_INIT_DIR/rc" ]; then
    _oc_user_env=$OPSCAIRN_ORIGINAL_ENV
  fi
  if [ -n "$_oc_user_env" ] && [ -r "$_oc_user_env" ]; then
    . "$_oc_user_env"
  fi
fi
# Startup files are trusted code; their ordinary history settings are reset last.
if [ -n "${BASH_VERSION-}" ]; then
  for _oc_parameter in HISTFILE SAVEHIST; do
    case "$(builtin declare -p "$_oc_parameter" 2>/dev/null)" in
      declare\ -*r*\ *) exit 125 ;;
    esac
  done
else
  case "$(readonly -p)" in
    *" HISTFILE="*|*" SAVEHIST="*) exit 125 ;;
  esac
fi
HISTFILE=/dev/null || exit 125
export HISTFILE
SAVEHIST=0
if command -v history >/dev/null 2>&1; then
  history -c || exit 125
fi
if [ -n "${BASH_VERSION-}" ]; then
  # A disabled or zero-sized history in the user's rc must not silently remove
  # this session's recall. Keep a positive user size; otherwise match zsh's
  # existing bounded, memory-only default. Readonly zero values fail closed.
  if [ "${HISTSIZE:-0}" -le 0 ] 2>/dev/null; then
    case "$(builtin declare -p HISTSIZE 2>/dev/null)" in
      declare\ -*r*\ *) exit 125 ;;
    esac
    HISTSIZE=1000 || exit 125
  fi
  builtin history -c || exit 125
  builtin set -o history || exit 125
fi
if [ "${ENV-}" = "$OPSCAIRN_INIT_DIR/rc" ]; then
  ENV=$OPSCAIRN_ORIGINAL_ENV
  export ENV
fi
command rm -f -- "$OPSCAIRN_INIT_DIR/rc" "$OPSCAIRN_INIT_DIR/.zshenv" "$OPSCAIRN_INIT_DIR/.zprofile" "$OPSCAIRN_INIT_DIR/.zshrc" "$OPSCAIRN_INIT_DIR/.zlogin"
command rmdir -- "$OPSCAIRN_INIT_DIR"
if [ "${ZDOTDIR-}" = "$OPSCAIRN_INIT_DIR" ]; then
  ZDOTDIR=$OPSCAIRN_ORIGINAL_ZDOTDIR
  export ZDOTDIR
fi
unset OPSCAIRN_INIT_DIR OPSCAIRN_ORIGINAL_ENV OPSCAIRN_ORIGINAL_ZDOTDIR
unset _oc_profile _oc_profile_loaded _oc_user_env _oc_parameter
RC

# Keep the zsh wrapper available if a trusted profile execs Entware zsh.
# Let zsh load its platform-specific global files in its native login order.
# Redirect only personal files, restoring the user's ZDOTDIR while sourcing.
cat > "$OPSCAIRN_INIT_DIR/.zshenv" <<'ZSHENV' || exit 125
typeset -g _oc_init_dir=$OPSCAIRN_INIT_DIR
typeset -g _oc_user_zdotdir=$OPSCAIRN_ORIGINAL_ZDOTDIR
_oc_zsh_finish() {
  ZDOTDIR=$_oc_user_zdotdir
  # Reset after every startup file, before zsh loads history or displays a prompt.
  [[ ${parameters[HISTFILE]-} != *readonly* && ${parameters[SAVEHIST]-} != *readonly* ]] || exit 125
  HISTFILE=/dev/null || exit 125
  SAVEHIST=0
  unsetopt APPEND_HISTORY INC_APPEND_HISTORY INC_APPEND_HISTORY_TIME SHARE_HISTORY
  fc -p /dev/null 1000 0 || exit 125
  command rm -f -- "$_oc_init_dir/rc" "$_oc_init_dir/.zshenv" "$_oc_init_dir/.zprofile" "$_oc_init_dir/.zshrc" "$_oc_init_dir/.zlogin"
  command rmdir -- "$_oc_init_dir"
  if [[ ${ENV-} = "$_oc_init_dir/rc" ]]; then
    export ENV=$OPSCAIRN_ORIGINAL_ENV
  fi
  unset OPSCAIRN_INIT_DIR OPSCAIRN_ORIGINAL_ENV OPSCAIRN_ORIGINAL_ZDOTDIR
  unset _oc_init_dir _oc_user_zdotdir
}
ZDOTDIR=$_oc_user_zdotdir
[[ ! -r $ZDOTDIR/.zshenv ]] || source "$ZDOTDIR/.zshenv"
_oc_user_zdotdir=${ZDOTDIR:-$HOME}
ZDOTDIR=$_oc_init_dir
setopt RCS
ZSHENV
for _oc_file in .zprofile .zshrc; do
  cat > "$OPSCAIRN_INIT_DIR/$_oc_file" <<'ZSHRC' || exit 125
ZDOTDIR=$_oc_user_zdotdir
ZSHRC
  printf '[[ ! -r $ZDOTDIR/%s ]] || source "$ZDOTDIR/%s"\n' "$_oc_file" "$_oc_file" >> "$OPSCAIRN_INIT_DIR/$_oc_file" || exit 125
  cat >> "$OPSCAIRN_INIT_DIR/$_oc_file" <<'ZSHRC' || exit 125
_oc_user_zdotdir=${ZDOTDIR:-$HOME}
ZDOTDIR=$_oc_init_dir
setopt RCS
ZSHRC
done
cat >> "$OPSCAIRN_INIT_DIR/.zshrc" <<'ZSHNONLOGIN' || exit 125
if [[ ! -o login ]]; then
  _oc_zsh_finish
  unfunction _oc_zsh_finish
fi
ZSHNONLOGIN
cat > "$OPSCAIRN_INIT_DIR/.zlogin" <<'ZSHLOGIN' || exit 125
ZDOTDIR=$_oc_user_zdotdir
[[ ! -r $ZDOTDIR/.zlogin ]] || source "$ZDOTDIR/.zlogin"
_oc_user_zdotdir=${ZDOTDIR:-$HOME}
_oc_zsh_finish
unfunction _oc_zsh_finish
ZSHLOGIN
ZDOTDIR=$OPSCAIRN_INIT_DIR
export ZDOTDIR

case "${shell##*/}" in
  bash)
    umask "$_oc_original_umask"
    exec "$shell" --noprofile --rcfile "$OPSCAIRN_INIT_DIR/rc" -i
    ;;
  sh|ash|dash)
    ENV=$OPSCAIRN_INIT_DIR/rc
    export ENV
    umask "$_oc_original_umask"
    exec "$shell" -i
    ;;
  zsh)
    umask "$_oc_original_umask"
    exec "$shell" -l -i
    ;;
esac
