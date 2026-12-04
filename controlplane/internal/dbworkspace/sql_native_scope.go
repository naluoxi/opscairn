package dbworkspace

// Native server/cluster and external-service entry points need target authority
// beyond this saved Database Resource. This is not an arbitrary-UDF sandbox.
func sqlNativeScope(node any) string {
	switch value := node.(type) {
	case []any:
		for _, child := range value {
			if code := sqlNativeScope(child); code != "" {
				return code
			}
		}
	case map[string]any:
		if call, ok := value["FuncCall"].(map[string]any); ok {
			name, valid := aiName(call["funcname"])
			if valid {
				if name.Schema == "" || name.Schema == "pg_catalog" {
					switch name.Name {
					case "pg_show_all_settings", "pg_show_all_file_settings":
						return "sql_secret_channel_required"
					case "pg_read_file", "pg_read_binary_file", "pg_stat_file", "pg_ls_dir", "pg_ls_logdir",
						"pg_ls_waldir", "pg_ls_archive_statusdir", "pg_ls_tmpdir", "pg_ls_logicalmapdir", "pg_ls_logicalsnapdir",
						"pg_file_write", "pg_file_sync", "pg_file_rename", "pg_file_unlink", "pg_logdir_ls",
						"lo_import", "lo_export", "pg_cancel_backend", "pg_terminate_backend", "pg_reload_conf", "pg_rotate_logfile",
						"pg_log_backend_memory_contexts", "pg_promote", "pg_switch_wal", "pg_switch_xlog",
						"pg_wal_replay_pause", "pg_wal_replay_resume", "pg_backup_start", "pg_backup_stop", "pg_start_backup", "pg_stop_backup",
						"pg_create_physical_replication_slot", "pg_copy_physical_replication_slot", "pg_drop_replication_slot",
						"pg_create_logical_replication_slot", "pg_copy_logical_replication_slot", "pg_replication_origin_create",
						"pg_replication_origin_drop", "pg_replication_origin_advance", "pg_replication_origin_session_setup",
						"pg_stat_get_activity", "pg_stat_get_backend_activity":
						return "sql_resource_scope_unavailable"
					}
				}
				// These extension functions are commonly installed in public or
				// an extension schema. Their endpoint/authentication/remote SQL
				// cannot be authorized by merely approving the outer SQL text.
				switch name.Name {
				case "dblink", "dblink_connect", "dblink_connect_u", "dblink_disconnect", "dblink_exec", "dblink_open", "dblink_fetch",
					"dblink_close", "dblink_send_query", "dblink_get_result", "dblink_cancel_query", "dblink_get_notify",
					"http", "http_get", "http_post", "http_put", "http_delete", "http_head", "http_patch",
					"http_set_curlopt", "http_reset_curlopt", "curl_easy_setopt", "curl_easy_reset":
					return "sql_resource_scope_unavailable"
				}
			}
		}
		for _, child := range value {
			if code := sqlNativeScope(child); code != "" {
				return code
			}
		}
	}
	return ""
}
