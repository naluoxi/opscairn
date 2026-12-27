package registration

import (
	"bytes"
	"encoding/json"
	"io"
	"net/netip"
	"strings"
	"unicode/utf8"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/gateway"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type arguments struct {
	offset                                         uint32
	name, address, description, username, password string
	engine, database, tlsMode, driverID, algorithm string
	hostID, groupID, credentialID                  idgen.ID
	port                                           int
	gateway                                        gateway.Path
}

// Validate is safe before prompting for a password. Actual execution requires
// the password for password-based registration.
func Validate(call aitools.Call) error {
	_, err := decode(call, true)
	return err
}

// Accept only exact, unique keys. Go's default case-insensitive unmarshalling
// could otherwise bind values invisible to scope checks or approval previews.
func object(d *json.Decoder, fields map[string]any) bool {
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return false
	}
	for d.More() {
		t, err := d.Token()
		key, ok := t.(string)
		target := fields[key]
		if err != nil || !ok || target == nil {
			return false
		}
		delete(fields, key)
		switch v := target.(type) {
		case *gateway.Path:
			if !object(d, map[string]any{"agent_host_id": &v.Agent, "ssh_connection_id": &v.SSH}) || (v.Agent == 0) == (v.SSH == 0) {
				return false
			}
		case *idgen.ID:
			var text string
			if d.Decode(&text) != nil || len(text) == 0 || text[0] < '1' || text[0] > '9' || v.UnmarshalJSON([]byte(text)) != nil || *v <= 0 {
				return false
			}
		case *string:
			if d.Decode(v) != nil || *v == "" || strings.ContainsRune(*v, 0) {
				return false
			}
		case *uint32:
			var offset *uint32
			if d.Decode(&offset) != nil || offset == nil || *offset > 2147483647 {
				return false
			}
			*v = *offset
		case *int:
			if d.Decode(v) != nil || *v <= 0 || *v > 65535 {
				return false
			}
		}
	}
	t, err := d.Token()
	return err == nil && t == json.Delim('}')
}

func decode(call aitools.Call, preview bool) (arguments, error) {
	var a arguments
	fields := map[string]any{}
	switch call.Name {
	case aitools.AssetCreateTool:
		fields = map[string]any{"name": &a.name, "address": &a.address, "description": &a.description, "group_id": &a.groupID}
	case aitools.AssetAddSSHConnectionTool, aitools.DatabaseCreateConnectionTool:
		fields = map[string]any{"name": &a.name, "address": &a.address, "port": &a.port, "username": &a.username, "password": &a.password, "gateway": &a.gateway}
		if call.Name == aitools.AssetAddSSHConnectionTool {
			fields["host_id"], fields["credential_id"] = &a.hostID, &a.credentialID
		} else {
			fields["engine"], fields["database"], fields["tls_mode"], fields["jdbc_driver_id"] = &a.engine, &a.database, &a.tlsMode, &a.driverID
		}
	case aitools.DatabaseListDriversTool:
		fields["engine"] = &a.engine
	case aitools.DatabaseInstallDriverTool:
		fields["driver_id"] = &a.driverID
	case aitools.CredentialListTool:
		fields["offset"] = &a.offset
	case aitools.CredentialGetPublicKeyTool:
		fields["credential_id"] = &a.credentialID
	case aitools.CredentialGenerateSSHKeyTool:
		fields = map[string]any{"name": &a.name, "username": &a.username, "algorithm": &a.algorithm}
	default:
		return arguments{}, aitools.ErrInvalid
	}
	d := json.NewDecoder(bytes.NewReader(call.Arguments))
	if len(call.Arguments) > 64*1024 || !utf8.Valid(call.Arguments) || !object(d, fields) {
		return arguments{}, aitools.ErrInvalid
	}
	if _, err := d.Token(); err != io.EOF || !a.valid(call.Name, preview) {
		return arguments{}, aitools.ErrInvalid
	}
	return a, nil
}

func (a arguments) valid(tool string, preview bool) bool {
	if len(a.name) > 128 || strings.TrimSpace(a.name) != a.name || strings.ContainsAny(a.name+a.username+a.database+a.driverID, "\r\n\t") ||
		len(a.username) > 128 || strings.TrimSpace(a.username) != a.username || strings.ContainsAny(a.username, ":/?#=") ||
		len(a.password) > 8192 || len(a.driverID) > 128 || strings.ContainsAny(a.driverID, ":/?#=@ ") {
		return false
	}
	validEngine := a.engine == "postgres" || a.engine == "mysql" || a.engine == "mariadb" || a.engine == "oracle"
	switch tool {
	case aitools.DatabaseListDriversTool:
		return a.engine == "" || validEngine
	case aitools.DatabaseInstallDriverTool:
		return a.driverID != ""
	case aitools.CredentialListTool:
		return true
	case aitools.CredentialGenerateSSHKeyTool:
		return a.name != "" && a.username != "" && (a.algorithm == "" || a.algorithm == "ed25519" || a.algorithm == "rsa4096")
	case aitools.CredentialGetPublicKeyTool:
		return a.credentialID > 0
	}
	if a.name == "" || a.address == "" || len(a.address) > 253 || strings.ContainsAny(a.address, "/\\\r\n\t ?#@[]=;") {
		return false
	}
	if !a.gateway.Direct() || strings.Contains(a.address, ":") {
		if _, err := netip.ParseAddr(a.address); err != nil {
			return false
		}
	}
	if tool == aitools.AssetCreateTool {
		return len(a.description) <= 2000
	}
	if a.port == 0 {
		return false
	}
	password := a.username != "" && (preview || a.password != "")
	if tool == aitools.AssetAddSSHConnectionTool {
		if a.hostID == 0 {
			return false
		}
		if a.credentialID != 0 {
			return a.username == "" && a.password == ""
		}
		return password
	}
	return password && validEngine && len(a.name) <= 120 && a.database != "" && len(a.database) <= 128 && !strings.Contains(a.database, "://") &&
		(a.tlsMode == "disable" || a.tlsMode == "require" || a.tlsMode == "verify-full")
}
