package mcpserver

import (
	"context"
	"encoding/json"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/oauth"
	"github.com/naluoxi/opscairn/controlplane/internal/sshgate"
)

func certificateTool(name string) bool {
	switch name {
	case "ssh_issue_certificate", "ssh_list_certificates", "ssh_revoke_certificate":
		return true
	}
	return false
}

// These operations use a client-owned key. Do not add them to the built-in
// assistant's execution catalog or accept a caller-supplied grant or username.
func certificateDefinitions() []aitools.Definition {
	return []aitools.Definition{
		{
			Name:        "ssh_issue_certificate",
			Description: "Request a temporary OpenSSH user certificate for one exact Agent or saved SSH account. Terminals, remote commands, file transfers and port forwarding share that route. Generate a new Ed25519 key locally. Send only the public .pub line. Use the returned full login and pin host_key. Never retry an uncertain issue. Check ssh_list_certificates by public key fingerprint.",
			Parameters: json.RawMessage(`{"type":"object","properties":{
				"host_id":{"type":"string","pattern":"^[1-9][0-9]{0,18}$"},
				"transport":{"type":"string","enum":["agent","ssh"]},
				"connection_id":{"type":"string","pattern":"^[1-9][0-9]{0,18}$","description":"Required for ssh. Omit for agent."},
				"public_key":{"type":"string","minLength":1,"maxLength":16384,"description":"One fresh OpenSSH ssh-ed25519 public key. Never supply a private key."},
				"ttl_seconds":{"type":"integer","minimum":60,"maximum":86400,"description":"Subject to the server maximum and grant expiry. Omit for the server default."}
			},"required":["host_id","transport","public_key"],"additionalProperties":false}`),
		},
		{
			Name:        "ssh_list_certificates",
			Description: "List only the temporary SSH certificates issued under this OAuth grant, newest first. Filter by the local public key fingerprint to check an uncertain issue. Pass next_cursor as cursor to see older certificates.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"cursor":{"type":"string","pattern":"^[1-9][0-9]{0,18}$"},"fingerprint":{"type":"string","pattern":"^SHA256:[A-Za-z0-9+/]{43}$"}},"additionalProperties":false}`),
		},
		{
			Name:        "ssh_revoke_certificate",
			Description: "Revoke a certificate from this grant by its certificate_id or list entry id. This disconnects associated sessions and port forwards. Stop the local SSH process and remove the temporary key files.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"certificate_id":{"type":"string","pattern":"^[1-9][0-9]{0,18}$"}},"required":["certificate_id"],"additionalProperties":false}`),
		},
	}
}

func certificateInventoryOnly(g oauth.Grant) bool {
	return g.HasScope(oauth.SSHCertificateScope) && !g.HasScope("monitor") && !g.HasScope("shell") && !g.HasScope("files.read") && !registrationTargets(g)
}

type terminalInventory struct {
	oauth.Grant
	hosts map[idgen.ID]bool
}

func (scope terminalInventory) AllowsHost(id idgen.ID) bool {
	return scope.hosts[id] && scope.Grant.AllowsHost(id)
}

// Narrow inventory before pagination. A certificate grant alone must not
// expose hosts without terminal access, Docker or monitoring summaries.
func (s *Server) sshInventory(ctx context.Context, g oauth.Grant, call aitools.Call, check func(context.Context) error) (aitools.Outcome, error) {
	if s.gateway == nil {
		return aitools.Outcome{}, authz.ErrDenied
	}
	targets, err := s.gateway.Targets(ctx, g.Actor, 0)
	if err != nil {
		return aitools.Outcome{}, err
	}
	scope := terminalInventory{g, make(map[idgen.ID]bool)}
	for _, target := range targets {
		scope.hosts[target.HostID] = true
	}
	call.Name = "list_assets"
	return s.registry.Scoped(scope, check).Execute(ctx, g.Actor, call)
}

func (s *Server) sshTargets(ctx context.Context, c invocation, call aitools.Call) (aitools.Outcome, error) {
	var req struct {
		HostID idgen.ID `json:"host_id"`
		Offset int      `json:"offset"`
	}
	if aitools.Decode(call.Arguments, &req) != nil || req.HostID <= 0 || req.Offset < 0 {
		return aitools.Outcome{}, aitools.ErrInvalid
	}
	g := c.grant
	if s.gateway == nil || !g.AllowsHost(req.HostID) {
		return aitools.Outcome{}, authz.ErrDenied
	}
	targets, err := s.gateway.Targets(ctx, g.Actor, req.HostID)
	if err != nil {
		return aitools.Outcome{}, err
	}
	data := map[string]any{"host_id": req.HostID}
	if (g.HasScope("shell") || registrationTargets(g)) && req.Offset == 0 {
		// Preserve the original Shell fields on the first page. The direct
		// execution tool has its own authorization and accepts only host_id.
		call.Arguments, err = json.Marshal(data)
		if err != nil {
			return aitools.Outcome{}, err
		}
		legacy, err := s.direct(ctx, c, call)
		if err != nil || legacy.Failed || legacy.Stop {
			return legacy, err
		}
		if err := json.Unmarshal(legacy.Data, &data); err != nil {
			return aitools.Outcome{}, err
		}
	} else if len(targets) == 0 {
		return aitools.Outcome{}, authz.ErrDenied
	}
	access, err := s.gateway.CertificateAccess(ctx, g.Actor)
	if err != nil {
		return aitools.Outcome{}, err
	}
	// Long names and the existing Shell fields share the response budget.
	// Shrink the route page as needed without losing the continuation.
	start := min(req.Offset, len(targets))
	for count := min(25, len(targets)-start); ; count /= 2 {
		end := start + count
		var next *int
		if end < len(targets) {
			next = &end
		}
		data["ssh_gateway"] = struct {
			sshgate.CertificateAccess
			Items      []sshgate.Target `json:"items"`
			NextOffset *int             `json:"next_offset"`
		}{access, targets[start:end], next}
		out, err := certificateOutcome(data, req.HostID)
		if err != aitools.ErrResultTooLarge || count <= 1 {
			return out, err
		}
	}
}

func (s *Server) certificateCall(ctx context.Context, g oauth.Grant, call aitools.Call) (aitools.Outcome, error) {
	if s.gateway == nil || !g.HasScope(oauth.SSHCertificateScope) {
		return aitools.Outcome{}, authz.ErrDenied
	}
	switch call.Name {
	case "ssh_issue_certificate":
		var req sshgate.CertificateRequest
		if aitools.Decode(call.Arguments, &req) != nil {
			return aitools.Outcome{}, aitools.ErrInvalid
		}
		issued, err := s.gateway.IssueCertificate(ctx, g, req)
		if err != nil {
			return aitools.Outcome{}, err
		}
		return certificateOutcome(issued, req.HostID)
	case "ssh_list_certificates":
		var req sshgate.CertificateQuery
		if aitools.Decode(call.Arguments, &req) != nil {
			return aitools.Outcome{}, aitools.ErrInvalid
		}
		items, err := s.gateway.GrantCertificates(ctx, g, req)
		if err != nil {
			return aitools.Outcome{}, err
		}
		return certificateOutcome(items, 0)
	case "ssh_revoke_certificate":
		var req struct {
			ID idgen.ID `json:"certificate_id"`
		}
		if aitools.Decode(call.Arguments, &req) != nil || req.ID <= 0 {
			return aitools.Outcome{}, aitools.ErrInvalid
		}
		if err := s.gateway.RevokeGrantCertificate(ctx, g, req.ID); err != nil {
			return aitools.Outcome{}, err
		}
		return certificateOutcome(map[string]any{"certificate_id": req.ID, "revoked": true}, 0)
	default:
		return aitools.Outcome{}, aitools.ErrInvalid
	}
}

func certificateOutcome(value any, host idgen.ID) (aitools.Outcome, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return aitools.Outcome{}, err
	}
	if len(data) > aitools.MaxResultBytes {
		return aitools.Outcome{}, aitools.ErrResultTooLarge
	}
	out := aitools.Outcome{Data: data}
	if host != 0 {
		out.Refs = []aitools.Ref{{Kind: "host", ID: host}}
	}
	return out, nil
}
