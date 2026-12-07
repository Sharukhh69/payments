package authn

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/sharukhh69/payment/internal/platform/logging"
)

func serviceName(fullMethod string) string {
	trimmed := strings.TrimPrefix(fullMethod, "/")
	svc, _, ok := strings.Cut(trimmed, "/")
	if !ok {
		return ""
	}
	return svc
}

// UnaryInterceptor verifies Bearer EdDSA JWTs from incoming gRPC metadata
// for all services not listed in publicServices, injecting user_id into ctx
// and logging attributes.
func UnaryInterceptor(verifier *Verifier, publicServices ...string) grpc.UnaryServerInterceptor {
	return func(
		ctx context.Context,
		req any,
		info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (any, error) {
		if slices.Contains(publicServices, serviceName(info.FullMethod)) {
			return handler(ctx, req)
		}

		md, ok := metadata.FromIncomingContext(ctx)
		if !ok {
			return nil, status.Error(codes.Unauthenticated, "missing metadata")
		}

		vals := md.Get("authorization")
		if len(vals) == 0 {
			return nil, status.Error(codes.Unauthenticated, "missing authorization header")
		}

		tokenStr, ok := strings.CutPrefix(vals[0], "Bearer ")
		if !ok || strings.TrimSpace(tokenStr) == "" {
			return nil, status.Error(codes.Unauthenticated, "invalid authorization scheme")
		}

		uid, err := verifier.Verify(strings.TrimSpace(tokenStr))
		if err != nil {
			return nil, status.Error(codes.Unauthenticated, "invalid or expired token")
		}

		ctx = context.WithValue(ctx, userIDKey{}, uid)
		ctx = logging.With(ctx, slog.String("user_id", uid.String()))
		return handler(ctx, req)
	}
}

// WithToken attaches a Bearer JWT to outgoing gRPC metadata on ctx.
func WithToken(ctx context.Context, token string) context.Context {
	return metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+token)
}
