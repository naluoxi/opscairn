package agentapi

import (
	"context"
	"errors"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/pki"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

// Enroll is anonymous at TLS level; this unary RPC must explicitly require
// verified client authentication. StreamAuth does not cover unary methods.
func (s *Server) RenewCertificate(ctx context.Context, request *agentv1.RenewCertificateRequest) (*agentv1.RenewCertificateResponse, error) {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return nil, status.Error(codes.Unauthenticated, "续签需要有效 mTLS 身份")
	}
	secured, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(secured.State.VerifiedChains) == 0 || len(secured.State.PeerCertificates) == 0 {
		return nil, status.Error(codes.Unauthenticated, "续签需要有效 mTLS 身份")
	}
	result, err := s.enroll.Authorities().Renew(ctx, secured.State.PeerCertificates[0], idgen.Long(request.GetTrustedRevision()), time.Now())
	if errors.Is(err, pki.ErrRenewalIdentity) {
		return nil, status.Error(codes.Unauthenticated, "客户端身份已失效")
	}
	if errors.Is(err, pki.ErrLifecycleConflict) {
		return nil, status.Error(codes.FailedPrecondition, "证书阶段已变化")
	}
	if err != nil {
		return nil, status.Error(codes.Unavailable, "身份维护未完成，保留现有身份")
	}
	return &agentv1.RenewCertificateResponse{ClientCertPem: result.Certificate, CaBundlePem: result.TrustBundle, TrustRevision: int64(result.Revision)}, nil
}
