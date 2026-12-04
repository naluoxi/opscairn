//go:build cgo

package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/godror/godror"
	"github.com/naluoxi/opscairn/controlplane/internal/oracleworker"
	"github.com/naluoxi/opscairn/controlplane/internal/sqlcell"
)

// This prototype accepts trusted local test SQL, then exits. Native READ ONLY
// is not SQL admission: PL/SQL can end it, and autonomous transactions can write.
// Product SQL admission, session adapters and protected target/redirect routing
// must precede exposing this private component via an API or an AI tool.
func main() {
	response := oracleworker.Response{Protocol: oracleworker.ProtocolVersion}
	if err := run(&response); err != nil {
		response.Columns, response.Rows = nil, nil
		response.ErrorCode = "oracle_worker_failed"
		if errors.Is(err, oracleworker.ErrClientIdentity) {
			response.ErrorCode = "oracle_client_identity_changed"
		}
		var native interface{ Code() int }
		if errors.As(err, &native) {
			response.ErrorCode = fmt.Sprintf("ORA-%05d", native.Code())
		}
	}
	// Bound the final encoded envelope, including column names and metadata.
	// Do not print driver diagnostics: they can contain credentials or SQL.
	encoded, err := json.Marshal(response)
	if err != nil || len(encoded) > 4*1024*1024 {
		response.Columns, response.Rows = nil, nil
		response.ErrorCode = "oracle_worker_output_limit"
		encoded, _ = json.Marshal(response)
	}
	_, _ = os.Stdout.Write(append(encoded, '\n'))
}

func run(response *oracleworker.Response) error {
	var request oracleworker.OpenRequest
	payload, err := io.ReadAll(io.LimitReader(os.Stdin, 96*1024+1))
	if err != nil || len(payload) > 96*1024 {
		return errors.New("oversized private request")
	}
	defer clear(payload)
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&request) != nil || decoder.Decode(new(any)) != io.EOF {
		return errors.New("invalid private request")
	}
	// Keep this unexposed implementation stage confined to local test servers.
	// Remote and gateway routes need the protected transport adapter first.
	address := net.ParseIP(request.Host)
	if request.Protocol != oracleworker.ProtocolVersion || (request.Host != "localhost" && (address == nil || !address.IsLoopback())) ||
		request.Port < 1 || request.Port > 65535 || !filepath.IsAbs(request.LibraryDir) ||
		!regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`).MatchString(request.Service) ||
		request.Username == "" || len(request.Username) > 128 || len(request.Password) > 8192 ||
		strings.ContainsRune(request.Username, 0) || strings.ContainsRune(request.Password, 0) || strings.ContainsRune(request.SQL, 0) ||
		request.SQL == "" || len(request.SQL) > 64*1024 || !utf8.ValidString(request.SQL) ||
		request.TimeoutMS < 1 || request.TimeoutMS > 30000 {
		return errors.New("unsupported private request")
	}
	if request.ConfigDir != "" && (!filepath.IsAbs(request.ConfigDir) || len(request.ConfigDir) > 4096 || strings.ContainsRune(request.ConfigDir, 0)) {
		return errors.New("unsupported native client configuration")
	}
	protocol, security := "TCP", ""
	if request.TLSMode == "verify-full" {
		if !filepath.IsAbs(request.ConfigDir) {
			return errors.New("native TLS requires its private client configuration")
		}
		protocol, security = "TCPS", "(SECURITY=(SSL_SERVER_DN_MATCH=YES))"
	} else if request.TLSMode != "" && request.TLSMode != "disable" {
		return errors.New("unsupported native transport")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(request.TimeoutMS)*time.Millisecond)
	defer cancel()
	root, err := filepath.EvalSymlinks(request.LibraryDir)
	if err != nil {
		return oracleworker.ErrClientIdentity
	}
	response.ClientVersion, err = preloadClientVersion(root)
	if err != nil {
		return oracleworker.ErrClientIdentity
	}
	response.LoadedLibrary = loadedClientLibrary()
	if !clientIdentityMatches(root, request.ClientVersion, response) {
		return oracleworker.ErrClientIdentity
	}
	params := godror.ConnectionParams{}
	params.Username, params.Password = request.Username, godror.NewPassword(request.Password)
	request.Password = ""
	params.LibDir, params.ConfigDir = request.LibraryDir, request.ConfigDir
	params.ConnectString = fmt.Sprintf("(DESCRIPTION=(FAILOVER=OFF)(LOAD_BALANCE=OFF)(ADDRESS=(PROTOCOL=%s)(HOST=%s)(PORT=%d))(CONNECT_DATA=(SERVER=DEDICATED)(SERVICE_NAME=%s))%s)", protocol, request.Host, request.Port, request.Service, security)
	params.StandaloneConnection = sql.NullBool{Bool: true, Valid: true}
	connector := godror.NewConnector(params)
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(0)
	defer db.Close()
	conn, connectErr := db.Conn(ctx)
	// ODPI initializes its client before authentication. Retain the actual
	// loaded identity even if the server rejects this client's authentication.
	version, versionErr := connector.Driver().(interface {
		ClientVersion() (godror.VersionInfo, error)
	}).ClientVersion()
	if versionErr == nil && version.Version != 0 {
		response.ClientVersion = version.String()
	}
	response.LoadedLibrary = loadedClientLibrary()
	if connectErr != nil {
		return connectErr
	}
	defer conn.Close()
	if !clientIdentityMatches(root, request.ClientVersion, response) {
		return oracleworker.ErrClientIdentity
	}
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, request.SQL, godror.NumberAsString(), godror.LobAsReader(), godror.FetchArraySize(1), godror.PrefetchCount(1))
	if err != nil {
		return err
	}
	defer rows.Close()
	response.Columns, err = rows.Columns()
	if err != nil {
		return err
	}
	remaining := 2 * 1024 * 1024
	for rows.Next() {
		if len(response.Rows) >= 500 {
			response.Truncated = true
			break
		}
		values := make([]any, len(response.Columns))
		targets := make([]any, len(values))
		for i := range values {
			targets[i] = &values[i]
		}
		if err := rows.Scan(targets...); err != nil {
			return err
		}
		row := make([]*string, len(values))
		for i, raw := range values {
			if raw == nil {
				continue
			}
			var value string
			lobValue := false
			binaryValue := false
			switch native := raw.(type) {
			case *godror.Lob:
				if native == nil || native.Reader == nil {
					continue
				}
				lobValue = true
				binaryValue = !native.IsClob
				data, readErr := io.ReadAll(io.LimitReader(native.Reader, 64*1024+1))
				if closer, ok := native.Reader.(io.Closer); ok {
					closeErr := closer.Close()
					if readErr == nil {
						readErr = closeErr
					}
				}
				if readErr != nil {
					return readErr
				}
				value = string(data)
			case []byte:
				binaryValue = true
				value = string(native)
			case time.Time:
				value = native.Format(time.RFC3339Nano)
			default:
				value = fmt.Sprint(native)
			}
			// Oracle empty character values are NULL. godror represents bare
			// NULL as empty text for some types; an empty LOB is still distinct.
			if value == "" && !lobValue && !binaryValue {
				continue
			}
			var truncated bool
			if binaryValue {
				value, truncated = sqlcell.Binary([]byte(value), 64*1024)
			} else {
				value, truncated = sqlcell.Text(value, 64*1024)
			}
			response.Truncated = response.Truncated || truncated
			row[i] = &value
		}
		encoded, err := json.Marshal(row)
		if err != nil {
			return err
		}
		if len(encoded) > remaining {
			response.Truncated = true
			break
		}
		remaining -= len(encoded)
		response.Rows = append(response.Rows, row)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	return tx.Rollback()
}

func loadedClientLibrary() string {
	mappings, _ := os.ReadFile("/proc/self/maps")
	for _, line := range strings.Split(string(mappings), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 6 && strings.Contains(fields[len(fields)-1], "/libclntsh.so.") {
			return fields[len(fields)-1]
		}
	}
	return ""
}

func clientIdentityMatches(root, expected string, response *oracleworker.Response) bool {
	actual, err := filepath.EvalSymlinks(response.LoadedLibrary)
	return err == nil && response.ClientVersion == expected && strings.HasPrefix(actual, root+string(os.PathSeparator))
}
