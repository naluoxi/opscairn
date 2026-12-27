package aitools

import "encoding/json"

const (
	CredentialGenerateSSHKeyTool = "credential_generate_ssh_key"
	CredentialListTool           = "credential_list"
	CredentialGetPublicKeyTool   = "credential_get_public_key"
	AssetCreateTool              = "asset_create"
	AssetAddSSHConnectionTool    = "asset_add_ssh_connection"
	DatabaseCreateConnectionTool = "database_create_connection"
	DatabaseListDriversTool      = "database_list_drivers"
	DatabaseInstallDriverTool    = "database_install_driver"
)

func IsRegistrationTool(name string) bool {
	switch name {
	case CredentialGenerateSSHKeyTool, CredentialListTool, CredentialGetPublicKeyTool,
		AssetCreateTool, AssetAddSSHConnectionTool, DatabaseCreateConnectionTool, DatabaseListDriversTool, DatabaseInstallDriverTool:
		return true
	}
	return false
}

// Registration tools are added after checking the actor. They must not enter
// historical execution catalogs, background tasks or the generic read registry.
func RegistrationDefinitions() []Definition {
	const consent = " Obtain explicit user authorization for this action first. Deployment alone does not authorize it. Do not ask twice if already authorized. Never retry an uncertain write."
	const credentials = " Supply only a password already authorized for storage. Otherwise omit the password for private entry during approval. Never ask for secrets in chat, repeat them, or save them in memory."
	type fields = map[string]any
	text := func(maxLen int) fields { return fields{"type": "string", "minLength": 1, "maxLength": maxLen} }
	id := fields{"type": "string", "pattern": "^[1-9][0-9]{0,18}$"}
	port := fields{"type": "integer", "minimum": 1, "maximum": 65535}
	engine := fields{"type": "string", "enum": []string{"postgres", "mysql", "mariadb", "oracle"}}
	gateway := fields{
		"type": "object", "description": "Omit for a direct connection. Select exactly one authorized gateway. Use a literal target IP reachable from that gateway.",
		"properties":    fields{"agent_host_id": id, "ssh_connection_id": id},
		"minProperties": 1, "maxProperties": 1, "additionalProperties": false,
	}
	def := func(name, description string, props fields, required ...string) Definition {
		schema := fields{"type": "object", "properties": props, "additionalProperties": false}
		if len(required) > 0 {
			schema["required"] = required
		}
		raw, err := json.Marshal(schema)
		if err != nil {
			panic(err)
		}
		return Definition{Name: name, Description: description, Parameters: raw}
	}
	return []Definition{
		def(AssetCreateTool, "Register one new host in inventory and return host_id. Check for duplicates and use an existing group ID only when known. Agent enrollment and SSH setup are separate."+consent,
			fields{"name": text(128), "address": text(253), "description": text(2000), "group_id": id}, "name", "address"),
		def(AssetAddSSHConnectionTool, "Add an SSH connection to an authorized host_id using either username and password (saved as a managed credential named after the host) or credential_id alone for a managed SSH private key. Never send private keys. Obtain approval for storing or using this credential on this target. Report registration and connection test outcomes separately."+consent+credentials,
			fields{"host_id": id, "name": text(128), "address": text(253), "port": port, "username": text(128), "password": text(8192), "credential_id": id, "gateway": gateway}, "host_id", "name", "address", "port"),
		def(CredentialListTool, "List managed SSH credential metadata, not secrets. Only SSH private key IDs may be used to register a connection. Never guess an ID. Pass next_offset as offset for more entries.", fields{"offset": fields{"type": "integer", "minimum": 0, "maximum": 2147483647}}),
		def(CredentialGetPublicKeyTool, "Read an existing SSH credential's OpenSSH public key and fingerprint. Deploying it to a user account requires explicit user authorization.", fields{"credential_id": id}, "credential_id"),
		def(CredentialGenerateSSHKeyTool, "Generate a managed SSH key pair on the Panel (default ed25519). Returns credential_id, public key and fingerprint. Private key stays in the vault. Get explicit approval for the target account before adding a public key to authorized_keys. Preserve existing keys."+consent,
			fields{"name": text(128), "username": text(128), "algorithm": fields{"type": "string", "enum": []string{"ed25519", "rsa4096"}}}, "name", "username"),
		def(DatabaseListDriversTool, "Inspect database driver IDs, versions, installation status and execution support before registering a connection. This lookup does not install drivers.",
			fields{"engine": engine}),
		def(DatabaseInstallDriverTool, "Install or repair one catalog JDBC driver on the Panel using driver_id from database_list_drivers. Explain the version and download before asking. Connection registration alone does not authorize installation."+consent,
			fields{"driver_id": text(128)}, "driver_id"),
		def(DatabaseCreateConnectionTool, "Register a connection to an existing database (Oracle Thin service name). Check for duplicates. Inspect database_list_drivers and specify the selected driver. Report database_id and test_status separately. A failed test after creation is not a reason to create again."+consent+credentials,
			fields{"name": text(120), "engine": engine, "address": text(253), "port": port, "database": text(128), "username": text(128), "password": text(8192),
				"tls_mode":       fields{"type": "string", "enum": []string{"verify-full", "require", "disable"}},
				"jdbc_driver_id": fields{"type": "string", "description": "Use builtin or an installed executable JDBC ID from database_list_drivers. Oracle requires JDBC. MySQL and MariaDB need JDBC for persistent SQL sessions."},
				"gateway":        gateway}, "name", "engine", "address", "port", "database", "username", "tls_mode"),
	}
}
