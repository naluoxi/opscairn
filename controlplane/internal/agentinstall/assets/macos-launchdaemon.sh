account_field() {
  dscl -plist . -read "/Users/$daemon_account" "$1" 2>/dev/null |
    plutil -extract "dsAttrTypeStandard:$1.0" raw -o - - 2>/dev/null
}

# macOS ACLs can grant write access even when the mode bits look safe.
no_acl_grants() {
  local metadata
  metadata=$(ls -lde "$1") || return 1
  printf '%s\n' "$metadata" | awk '/^[[:space:]]*[0-9]+:.*[[:space:]]allow[[:space:]]/{grant=1} END{exit grant}'
}

safe_system_parent() {
  owned_dir "$1" 0 && no_acl_grants "$1"
}

system_account() {
  local guid
  owned_file "$root/service-account" 600 0 && no_acl_grants "$root/service-account" || return 1
  guid=$(cat "$root/service-account") || return 1
  [[ "$guid" =~ ^[0-9A-Fa-f-]{36}$ ]] && [ "$(account_field GeneratedUID)" = "$guid" ] || return 1
  runtime_uid=$(id -u "$daemon_account") || return 1
  runtime_gid=$(id -g "$daemon_account") || return 1
  [ "$runtime_uid" -ge 400 ] && [ "$runtime_uid" -le 499 ] && [ "$runtime_gid" = 1 ] &&
    [ "$(account_field NFSHomeDirectory)" = "$state_dir" ] &&
    [ "$(account_field UserShell)" = /usr/bin/false ] && [ "$(account_field Password)" = '*' ] &&
    ! id -G "$daemon_account" | grep -Eq '(^| )(0|80)( |$)'
}

create_system_account() {
  local new_uid guid record
  record="/Users/$daemon_account"
  if id "$daemon_account" >/dev/null 2>&1 || dscl . -read "$record" >/dev/null 2>&1; then
    fail '专用服务账号已存在' 'The dedicated service account already exists.'
  fi
  for ((new_uid=499; new_uid>=400; new_uid--)); do
    if ! id -un "$new_uid" >/dev/null 2>&1; then break; fi
  done
  [ "$new_uid" -ge 400 ] || fail '没有可用的本机服务 UID' 'No local UID is available for the service account.'
  guid=$(uuidgen)
  printf '%s\n' "$guid" > "$root/service-account"
  dscl . -create "$record" GeneratedUID "$guid"
  dscl . -create "$record" UniqueID "$new_uid"
  dscl . -create "$record" PrimaryGroupID 1
  dscl . -create "$record" NFSHomeDirectory "$state_dir"
  dscl . -create "$record" UserShell /usr/bin/false
  dscl . -create "$record" Password '*'
  dscl . -create "$record" IsHidden 1
  dscl . -create "$record" RealName 'OpsCairn Agent'
  system_account || fail '新建服务账号校验失败' 'Could not verify the new service account.'
  install -d -o "$runtime_uid" -g "$runtime_gid" -m 700 "$state_dir"
  install -o "$runtime_uid" -g "$runtime_gid" -m 600 /dev/null "$log_path"
}

path_present() { [ -e "$1" ] || [ -L "$1" ]; }

check_user_services() {
  local label
  for label in "$current_label" "$legacy_label"; do
    check_user_label "$label" || return 1
  done
}

check_user_label() {
  local label=$1 homes account user_home user_uid
  ! path_present "/Library/LaunchAgents/$label.plist" || return 1
  homes=$(dscl . -list /Users NFSHomeDirectory) || return 1
  # An elevated caller or current console session may belong to a directory
  # service outside the local account list.
  for user_uid in "${SUDO_UID:-0}" "$(stat -f %u /dev/console)"; do
    [[ "$user_uid" =~ ^[0-9]+$ ]] || return 1
    [ "$user_uid" -ne 0 ] || continue
    user_home=$(dscacheutil -q user -a uid "$user_uid" | sed -n 's/^dir: //p')
    [[ "$user_home" = /* ]] || return 1
    if path_present "$user_home/Library/LaunchAgents/$label.plist" ||
      path_present "$user_home/Library/Application Support/$install_name" ||
      launchctl print "gui/$user_uid/$label" >/dev/null 2>&1; then
      return 1
    fi
  done
  while read -r account user_home; do
    [[ "$user_home" = /* ]] || continue
    if path_present "$user_home/Library/LaunchAgents/$label.plist" ||
      path_present "$user_home/Library/Application Support/$install_name"; then
      return 1
    fi
    user_uid=$(id -u "$account" 2>/dev/null) || continue
    if [ "$user_uid" != 0 ] && launchctl print "gui/$user_uid/$label" >/dev/null 2>&1; then
      return 1
    fi
  done <<< "$homes"
}

as_agent() {
  local executable=$1
  shift
  if [ "$install_mode" = darwin-launchdaemon ]; then
    "$executable" -internal-darwin-service-install "$runtime_uid" "$runtime_gid" "$state_dir" "$@"
  else
    "$executable" "$@"
  fi
}

# Validate the exact protected files before any privileged execution or reload.
verify_system_job() {
  safe_system_parent "$root" && system_account &&
    owned_dir "$state_dir" "$runtime_uid" && no_acl_grants "$state_dir" && [ "$(stat -f %Lp "$state_dir")" = 700 ] &&
    owned_file "$log_path" 600 "$runtime_uid" && no_acl_grants "$log_path" &&
    owned_file "$binary" 755 0 && no_acl_grants "$binary" &&
    owned_file "$plist" 600 0 && no_acl_grants "$plist" &&
    [ "$(plutil -extract UserName raw -o - "$plist")" = "$daemon_account" ] &&
    [ "$(plutil -extract InitGroups raw -o - "$plist")" = true ] &&
    [ "$(plutil -extract Label raw -o - "$plist")" = "$label" ] &&
    [ "$(plutil -extract ProgramArguments.0 raw -o - "$plist")" = "$binary" ] &&
    [ "$(plutil -extract ProgramArguments.3 raw -o - "$plist")" = -state ] &&
    [ "$(plutil -extract ProgramArguments.4 raw -o - "$plist")" = "$state" ] &&
    [ "$(plutil -extract StandardOutPath raw -o - "$plist")" = "$log_path" ] &&
    [ "$(plutil -extract StandardErrorPath raw -o - "$plist")" = "$log_path" ] &&
    ! plutil -extract Program raw -o - "$plist" >/dev/null 2>&1
}
