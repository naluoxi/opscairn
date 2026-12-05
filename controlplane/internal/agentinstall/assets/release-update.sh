# In-place updates accept canonical vX.Y.Z and vX.Y.Z-rc.N.
allows_release_update() {
  local LC_ALL=C pattern='^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-rc\.(0|[1-9][0-9]*))?$'
  local -a target current
  local i a b
  [[ "$1" =~ $pattern ]] || return 1
  target=("${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}" "${BASH_REMATCH[3]}" "${BASH_REMATCH[5]:-}")
  [[ "$2" =~ $pattern ]] || return 1
  current=("${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}" "${BASH_REMATCH[3]}" "${BASH_REMATCH[5]:-}")
  [ "$3" = true ] && return 0

  for i in 0 1 2 3; do
    a=${target[i]} b=${current[i]}
    [ "$a" != "$b" ] || continue
    # An absent RC number means the final release. Compare numbers without overflow.
    [ -n "$a" ] || return 0
    [ -n "$b" ] || return 1
    [ "${#a}" -gt "${#b}" ] || { [ "${#a}" -eq "${#b}" ] && [[ "$a" > "$b" ]]; }
    return
  done
  return 1
}
