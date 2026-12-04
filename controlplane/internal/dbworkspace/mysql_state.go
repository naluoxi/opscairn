package dbworkspace

import (
	"context"
	"database/sql"
	"strings"
)

// Session settings are observable through the unmodified driver's public SQL
// API. They are not evidence of whether a native transaction is active: DDL,
// repeated BEGIN and deadlocks can change that without changing autocommit.
type mysqlObservedSettings struct {
	Automatic       bool
	DefaultReadOnly bool
	ServerVersion   string
	// Display-only JDBC status; it does not expand automatic SQL capability or
	// change the existing settings fingerprint used for approval binding.
	NativeState string `json:"-"`
}

const mysqlSettingsSQL = "SHOW SESSION VARIABLES WHERE Variable_name IN ('autocommit','transaction_read_only','tx_read_only','version')"

func mysqlSessionSettings(ctx context.Context, conn *sql.Conn) (mysqlObservedSettings, error) {
	var settings mysqlObservedSettings
	rows, err := conn.QueryContext(ctx, mysqlSettingsSQL)
	if err != nil {
		return settings, err
	}
	defer rows.Close()
	var values [][2]string
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			return settings, err
		}
		values = append(values, [2]string{name, value})
	}
	if err := rows.Err(); err != nil {
		return settings, err
	}
	return parseMySQLSettings(values)
}

func parseMySQLSettings(values [][2]string) (mysqlObservedSettings, error) {
	var settings mysqlObservedSettings
	foundAuto, foundReadOnly := false, false
	for _, pair := range values {
		name, value := pair[0], pair[1]
		if strings.EqualFold(name, "version") {
			if value == "" || len(value) > 128 || strings.ContainsAny(value, "\x00\r\n") {
				return settings, ErrQueryCapability
			}
			settings.ServerVersion = value
			continue
		}
		var enabled bool
		switch strings.ToUpper(value) {
		case "ON", "1":
			enabled = true
		case "OFF", "0":
		default:
			return settings, ErrQueryCapability
		}
		switch strings.ToLower(name) {
		case "autocommit":
			settings.Automatic, foundAuto = enabled, true
		case "transaction_read_only", "tx_read_only":
			if foundReadOnly && settings.DefaultReadOnly != enabled {
				return settings, ErrConflict
			}
			settings.DefaultReadOnly, foundReadOnly = enabled, true
		}
	}
	if !foundAuto || !foundReadOnly || settings.ServerVersion == "" {
		return settings, ErrQueryCapability
	}
	return settings, nil
}
