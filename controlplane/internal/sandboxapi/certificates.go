package sandboxapi

import (
	"context"
	"errors"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/pki"
	pb "github.com/naluoxi/opscairn/proto/workspace/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

// The shared listener allows unauthenticated enrollment. Streaming auth
// does not protect this unary RPC, so require a verified TLS peer here.
func (s *Service) RenewCertificate(ctx context.Context, request *pb.RenewCertificateRequest) (*pb.RenewCertificateResponse, error) {
	denied := status.Error(codes.Unauthenticated, "invalid sandbox identity")
	p, ok := peer.FromContext(ctx)
	if !ok {
		return nil, denied
	}
	info, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(info.State.VerifiedChains) == 0 || len(info.State.PeerCertificates) == 0 {
		return nil, denied
	}
	reply, err := s.authorities.RenewWorkspace(ctx, info.State.PeerCertificates[0], idgen.Long(request.GetTrustedRevision()), time.Now())
	switch {
	case errors.Is(err, pki.ErrRenewalIdentity):
		return nil, denied
	case errors.Is(err, pki.ErrLifecycleConflict):
		return nil, status.Error(codes.FailedPrecondition, "invalid trust revision")
	case err != nil:
		return nil, status.Error(codes.Unavailable, "sandbox renewal unavailable")
	}
	return &pb.RenewCertificateResponse{CaBundlePem: reply.TrustBundle, TrustRevision: int64(reply.Revision), ClientCertPem: reply.Certificate}, nil
}
