package authz

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/servertrust"
)

// TrustRDPCertificate performs first-use compare-and-set, or an explicitly
// reviewed administrator update. A racing first connection must match the winner.
func (s *Service) TrustRDPCertificate(ctx context.Context, actor *auth.User, host idgen.ID, target RDPTarget, observed string, review *servertrust.Review) (RDPTarget, error) {
	if actor == nil || !rdpFingerprint.MatchString(observed) {
		return RDPTarget{}, ErrInvalid
	}
	var tx *sql.Tx
	var err error
	if review != nil {
		tx, err = s.AdminTransaction(ctx, actor)
	} else {
		tx, err = s.db.BeginTx(ctx, nil)
	}
	if err != nil {
		return RDPTarget{}, err
	}
	defer tx.Rollback()
	id := target.ID
	if id == 0 {
		id = host
	}
	allowed, err := canUseDesktop(ctx, tx, actor, host, id, RDPDesktop)
	if err != nil || !allowed {
		return RDPTarget{}, ErrDenied
	}
	var previous, version, address string
	var port int
	if err := tx.QueryRowContext(ctx, `SELECT certificate_sha256,version::text,address,port FROM rdp_desktops WHERE host_id=$1 AND id=$2 FOR UPDATE`, host, id).Scan(&previous, &version, &address, &port); err != nil {
		return RDPTarget{}, err
	}
	if version != target.Version || address != target.Address || port != target.Port {
		return RDPTarget{}, servertrust.ErrReview
	}
	if review != nil {
		route, err := servertrust.Route(ctx, tx, int64(target.SSHGatewayID), int64(target.AgentGatewayHost), true)
		if err != nil || route != review.Route {
			return RDPTarget{}, servertrust.ErrReview
		}
		if !review.Expires.After(time.Now()) || review.Revision != version || review.Address != address || review.Port != port || review.Previous != previous || review.Observed != observed || previous == observed {
			return RDPTarget{}, servertrust.ErrReview
		}
		version = uuid.NewString()
	} else if previous != "" && previous != observed {
		return RDPTarget{}, servertrust.ErrReview
	} else if previous == observed {
		target.CertificateSHA256 = observed
		return target, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE rdp_desktops SET certificate_sha256=$2,version=$3 WHERE host_id=$1 AND id=$4`, host, observed, version, id); err != nil {
		return RDPTarget{}, err
	}
	detail := auth.AuditDetail{ActorID: actor.ID, ActorType: "user", HostID: host, ConnectionID: id, HostName: target.HostName,
		ResourceType: "asset", ResourceName: target.HostName, ResourceContext: fmt.Sprintf("RDP · %s:%d", address, port),
		PreviousPublicFingerprint: previous, PublicFingerprint: observed, Outcome: "succeeded"}
	action := "rdp.certificate.first_trust"
	if review != nil {
		action = "rdp.certificate.update"
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, action, fmt.Sprint(host), detail); err != nil {
		return RDPTarget{}, err
	}
	if err := tx.Commit(); err != nil {
		return RDPTarget{}, servertrust.ErrOutcomeUnknown
	}
	target.CertificateSHA256, target.Version = observed, version
	return target, nil
}

func (s *Service) RDPTrustRoute(ctx context.Context, host idgen.ID, version string, connection ...idgen.ID) (string, error) {
	target, err := s.RDPTarget(ctx, host, connection...)
	if err != nil || target.Version != version {
		return "", servertrust.ErrReview
	}
	return servertrust.Route(ctx, s.db, int64(target.SSHGatewayID), int64(target.AgentGatewayHost), false)
}
