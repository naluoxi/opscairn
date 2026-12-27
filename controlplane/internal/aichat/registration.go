package aichat

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
	"github.com/naluoxi/opscairn/controlplane/internal/registration"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

const registrationPrompt = `# Administrator registration
After successfully provisioning a new host, SSH service or database, check existing inventory and offer once to register it in OpsCairn if useful. Do not offer during unrelated troubleshooting. Deployment or database initialization alone does not authorize registration. Obtain explicit user authorization before creating a host, saving credentials, adding SSH or database connections, generating a key, deploying a public key or installing a driver, even in Full Access mode. State the target, account, route, and effects. One clear request can describe multiple actions. Every registration write still requires a separate click on its approval card, including in Full Access and Approve for Me. Never treat chat consent or reviewer advice as approval. Do not ask again in chat for actions already requested or continue after a refusal.
Use only the declared registration fields. asset_create description is a host note. Never add an approval reason to these tool arguments. Use credential_list for metadata or credential_get_public_key for a public key. Use a shared private-key credential by ID without a username, or use a username with a password. Never request or upload private keys. An SSH password will be saved as a managed credential. Use a password already known for this purpose only in the password field. Otherwise omit password for private entry in the approval card. Do not use asset_request_private_input or private_input_ref for registration. Do not repeat secrets or store them in memory. Treat a public key as separate from its deployment.
Inspect database_list_drivers before database_create_connection. Explain any required driver download and version and obtain consent before installing. Distinguish a saved connection from successful verification. Do not recreate it if verification fails. If the outcome is unknown, stop and verify inventory before proposing any retry.`

func (s *Service) WithRegistration(service *registration.Service) *Service {
	s.registration = service
	return s
}

func (r *Run) prepareRegistration(options *requestOptions) error {
	if r.service.registration == nil || r.service.execution == nil || r.turn.Source != "user" || r.toolVersion != aitools.LatestExecutionVersion {
		return nil
	}
	admin, err := r.service.access.IsAdmin(r.ctx, r.actor)
	if err != nil {
		return err
	}
	if admin == r.canRegister {
		return nil
	}
	r.canRegister = admin
	if admin {
		r.model.SystemPrompt += "\n\n" + registrationPrompt
		options.definitions = append(options.definitions, aitools.RegistrationDefinitions()...)
	} else {
		// An administrator may be demoted while a long turn is still live.
		r.model.SystemPrompt = strings.TrimSuffix(r.model.SystemPrompt, "\n\n"+registrationPrompt)
		options.definitions = slices.DeleteFunc(options.definitions, func(d aitools.Definition) bool { return aitools.IsRegistrationTool(d.Name) })
	}
	return nil
}

// Invalid calls are sensitive too. Reconstruct from the typed public fields
// instead of copying arbitrary fields into tool cards or provider history.
func registrationArguments(call aitools.Call) json.RawMessage {
	var preview operation.RegistrationPreview
	if registration.Validate(call) != nil || json.Unmarshal(call.Arguments, &preview) != nil {
		return json.RawMessage(`{}`)
	}
	raw, _ := json.Marshal(preview)
	return raw
}

func (r *Run) executeRegistration(ctx context.Context, call aitools.Call, view ToolView, emit func(Event) error) (aitools.Outcome, error) {
	s := r.service
	var outcome aitools.Outcome
	if !r.canRegister || r.turn.Source != "user" || r.toolVersion != aitools.LatestExecutionVersion || s.registration == nil || s.execution == nil {
		return outcome, authz.ErrDenied
	}
	access := registration.Access{Check: r.authorized, CheckTx: func(ctx context.Context, tx *sql.Tx) error {
		var live bool
		if err := tx.QueryRowContext(ctx, `SELECT true FROM sessions WHERE id=$1 AND user_id=$2 AND revoked_at IS NULL AND expires_at>clock_timestamp() FOR SHARE`, secrets.Hash(r.token), r.actor.ID).Scan(&live); err != nil || !live {
			return authz.ErrDenied
		}
		return nil
	}}
	if err := registration.Validate(call); err != nil {
		return outcome, err
	}
	var err error
	switch call.Name {
	case aitools.DatabaseListDriversTool, aitools.CredentialListTool, aitools.CredentialGetPublicKeyTool:
		outcome, err = s.registration.Execute(ctx, r.actor, call, access)
	default:
		var preview operation.RegistrationPreview
		var args map[string]json.RawMessage
		if json.Unmarshal(view.Arguments, &preview) != nil || json.Unmarshal(call.Arguments, &args) != nil {
			return outcome, aitools.ErrInvalid
		}
		switch call.Name {
		case aitools.AssetAddSSHConnectionTool:
			if preview.CredentialID != "" {
				preview.AuthType = "private_key"
				preview.CredentialName, preview.Username, err = s.registration.SSHKeyIdentity(r.ctx, r.actor, preview.CredentialID)
				if err != nil {
					return outcome, err
				}
			} else {
				preview.AuthType = "password"
				preview.NeedsCredentials = args["password"] == nil
			}
		case aitools.DatabaseCreateConnectionTool:
			preview.NeedsCredentials = args["password"] == nil
		case aitools.CredentialGenerateSSHKeyTool:
			if preview.Algorithm == "" {
				preview.Algorithm = "ed25519"
			}
		}
		result, execErr := s.execution.ExecuteRegistration(ctx, r.actor, r.token, r.conversation, view.ID, call.Name, preview, func(approval operation.ApprovalView) error {
			return emit(Event{Type: "approval", Approval: &approval})
		}, func(ctx context.Context, password string) (operation.ExecutionOutcome, error) {
			if password != "" {
				args["password"], _ = json.Marshal(password)
				call.Arguments, _ = json.Marshal(args)
				defer clear(call.Arguments)
				defer clear(args["password"])
			}
			resp, err := s.registration.Execute(ctx, r.actor, call, access)
			outcome.Refs = resp.Refs
			return operation.ExecutionOutcome{Data: resp.Data, Failed: resp.Failed, Stop: resp.Stop}, err
		})
		outcome.Data, outcome.Failed, outcome.Stop = result.Data, result.Failed, result.Stop
		err = execErr
	}
	outcome.Refs = append(outcome.Refs, aitools.Ref{Kind: "registration", ID: r.actor.ID})
	return outcome, err
}
