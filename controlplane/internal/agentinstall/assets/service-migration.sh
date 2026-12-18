# Manual updates never change the service's enablement, binary path or identity.
# Publish a complete rollback set before requesting stop. No installer arguments
# or identity secrets are recorded here.
service_digest() {
  local digest
  digest=$(sha256sum < "$1") || return 1
  printf '%s\n' "${digest%% *}"
}

save_service_metadata() {
  local dir=$1
  if [ -f "$template_hash" ]; then
    cp -p "$template_hash" "$dir/previous.sha256"
  fi
}

restore_service_metadata() {
  local dir=$1
  if [ "$previous_disabled" = true ]; then
    : > "$disable_file" || return 1
  else
    rm -f -- "$disable_file" || return 1
  fi
  if [ -f "$dir/previous.sha256" ]; then
    cp -p "$dir/previous.sha256" "$template_hash" || return 1
  else
    rm -f -- "$template_hash" || return 1
  fi
  if [ -f "$dir/update-state.json" ]; then
    mv -f "$dir/update-state.json" "$state_dir/update-state.json" || return 1
  fi
}

begin_service_update() {
  local dir="$migration.new"
  mkdir -m 700 "$dir"
  cp -p "$unit" "$dir/previous.service"
  ln "$binary" "$dir/previous-agent" 2>/dev/null || cp -p "$binary" "$dir/previous-agent"
  save_service_metadata "$dir"
  local old_hash new_hash unit_hash identity_hash
  old_hash=$(service_digest "$binary")
  new_hash=$(service_digest "$binary_tmp")
  unit_hash=$(service_digest "${unit_tmp:-$unit}")
  identity_hash=$(service_digest "$state")
  printf '%s %s %s %s %s %s %s\n' "$init_kind" "$binary" "$previous_disabled" "$old_hash" "$new_hash" "$unit_hash" "$identity_hash" > "$dir/record"
  sync
  # Until publication there is nothing to roll back. Do not stop a service
  # restarted, replaced or reconfigured during the download and backup.
  if ! cmp -s "$unit" "$dir/previous.service" ||
    [ "$(verified_service_process)" != "$update_process" ]; then
    remove_service_backup
    fail '更新期间 Agent 进程或配置发生变化，未停止服务' \
        'The Agent process or configuration changed during the update. The service was not stopped.'
  fi
  mv "$dir" "$migration"
  sync
}

finish_service_update() {
  # Once the rename is durable, recovery must never revert a verified update.
  sync && mv "$migration" "$migration.new" && sync && remove_service_backup
}

remove_service_backup() {
  local dir="$migration.new"
  [ ! -L "$dir" ] && [ -d "$dir" ] && [ -O "$dir" ] || return 1
  rm -f -- "$dir/previous.service" "$dir/previous-agent" "$dir/previous.sha256" "$dir/record" "$dir/update-state.json" &&
    rmdir "$dir"
}

restore_managed_file() {
  local tmp
  tmp=$(mktemp "${2%/*}/.opscairn-agent-restore.XXXXXXXX") || return 1
  if ! cp -p "$1" "$tmp" || ! mv -f "$tmp" "$2"; then
    rm -f -- "$tmp"
    return 1
  fi
}

recover_service_update() {
  local kind path previous_disabled old_hash new_hash unit_hash identity_hash current
  [ -d "$migration" ] && [ ! -L "$migration" ] && [ -O "$migration" ] &&
    [ "$(stat -c %a "$migration")" = 700 ] || return 1
  read -r kind path previous_disabled old_hash new_hash unit_hash identity_hash < "$migration/record" || return 1
  [ "$kind" = "$init_kind" ] && [ "$installed_path" = "$path" ] &&
    [ "$(managed_binary)" = "$path" ] && [ "$(service_digest "$state")" = "$identity_hash" ] &&
    [ "$(service_digest "$migration/previous-agent")" = "$old_hash" ] || return 1
  current=$(service_digest "$path") || return 1
  [ "$current" = "$old_hash" ] || [ "$current" = "$new_hash" ] || return 1
  if ! cmp -s "$unit" "$migration/previous.service"; then
    [ "$preserve_unit" = false ] && [ "$(service_digest "$unit")" = "$unit_hash" ] || return 1
  fi
  if service_active; then
    [ "$(running_service_binary)" = "$path" ] && service_command stop || return 1
  fi
  service_active && return 1
  if [ "$current" != "$old_hash" ]; then
    restore_managed_file "$migration/previous-agent" "$path" || return 1
  fi
  if ! cmp -s "$unit" "$migration/previous.service"; then
    restore_managed_file "$migration/previous.service" "$unit" || return 1
  fi
  restore_service_metadata "$migration" && service_reload && sync &&
    service_command start && service_wait_active &&
    [ "$(running_service_binary)" = "$path" ] && finish_service_update
}
