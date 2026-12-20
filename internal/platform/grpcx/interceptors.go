package grpcx

import (
	"context"
	"log/slog"
	"runtime/debug"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/sharukhh69/payment/internal/platform/httpx"
)

const requestIDMetadataKey = "x-request-id"

// NewServer constructs a *grpc.Server with standard unary interceptors chained in
// order: RequestID, Log, Recover, Errors, followed by any extraUnary interceptors.
func NewServer(logger *slog.Logger, extraUnary ...grpc.UnaryServerInterceptor) *grpc.Server {
	return NewServerWithOptions(logger, nil, extraUnary...)
}

// NewServerWithOptions constructs a *grpc.Server with optional extra
// grpc.ServerOption values (such as mTLS credentials) and standard unary
// interceptors.
func NewServerWithOptions(logger *slog.Logger, serverOpts []grpc.ServerOption, extraUnary ...grpc.UnaryServerInterceptor) *grpc.Server {
	chain := make([]grpc.UnaryServerInterceptor, 0, 4+len(extraUnary))
	chain = append(chain,
		requestIDInterceptor(),
		logInterceptor(logger),
		recoverInterceptor(logger),
		errorsInterceptor(logger),
	)
	chain = append(chain, extraUnary...)

	opts := make([]grpc.ServerOption, 0, 2+len(serverOpts))
	for _, o := range serverOpts {
		if o != nil {
			opts = append(opts, o)
		}
	}
	opts = append(opts,
		grpc.StatsHandler(otelgrpc.NewServerHandler()),
		grpc.KeepaliveParams(keepalive.ServerParameters{
			MaxConnectionIdle: 5 * time.Minute,
			Time:              30 * time.Second,
			Timeout:           10 * time.Second,
		}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime:             10 * time.Second,
			PermitWithoutStream: true,
		}),
		grpc.ChainUnaryInterceptor(chain...),
	)
	return grpc.NewServer(opts...)
}

func requestIDInterceptor() grpc.UnaryServerInterceptor {
	return func(
		ctx context.Context,
		req any,
		_ *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (any, error) {
		var incoming string
		if md, ok := metadata.FromIncomingContext(ctx); ok {
			if vals := md.Get(requestIDMetadataKey); len(vals) > 0 {
				incoming = vals[0]
			}
		}

		ctx, id := httpx.WithRequestID(ctx, incoming)
		_ = grpc.SetHeader(ctx, metadata.Pairs(requestIDMetadataKey, id))
		return handler(ctx, req)
	}
}

func logInterceptor(logger *slog.Logger) grpc.UnaryServerInterceptor {
	return func(
		ctx context.Context,
		req any,
		info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (any, error) {
		start := time.Now()
		resp, err := handler(ctx, req)
		code := status.Code(err)

		level := slog.LevelInfo
		if code == codes.Internal || code == codes.Unknown || code == codes.Unavailable {
			level = slog.LevelError
		}
		if logger != nil {
			logger.LogAttrs(ctx, level, "grpc request",
				slog.String("method", info.FullMethod),
				slog.String("code", code.String()),
				slog.Duration("duration", time.Since(start)),
			)
		}
		return resp, err
	}
}

func recoverInterceptor(logger *slog.Logger) grpc.UnaryServerInterceptor {
	return func(
		ctx context.Context,
		req any,
		info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (resp any, err error) {
		defer func() {
			if rec := recover(); rec != nil {
				if logger != nil {
					logger.ErrorContext(ctx, "grpc panic recovered",
						"method", info.FullMethod,
						"panic", rec,
						"stack", string(debug.Stack()),
					)
				}
				err = status.Error(codes.Internal, "internal server error")
			}
		}()
		return handler(ctx, req)
	}
}

func errorsInterceptor(logger *slog.Logger) grpc.UnaryServerInterceptor {
	return func(
		ctx context.Context,
		req any,
		info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (any, error) {
		resp, err := handler(ctx, req)
		if err == nil {
			return resp, nil
		}
		mapped := ToStatus(err)
		if status.Code(mapped) == codes.Internal && logger != nil {
			logger.ErrorContext(ctx, "grpc internal error",
				"method", info.FullMethod,
				"err", err,
			)
		}
		return nil, mapped
	}
}

// PropagateRequestID is a client unary interceptor that forwards request_id
// from ctx into outgoing x-request-id gRPC metadata.
func PropagateRequestID() grpc.UnaryClientInterceptor {
	return func(
		ctx context.Context,
		method string,
		req, reply any,
		cc *grpc.ClientConn,
		invoker grpc.UnaryInvoker,
		opts ...grpc.CallOption,
	) error {
		if id := httpx.RequestIDFromContext(ctx); id != "" {
			ctx = metadata.AppendToOutgoingContext(ctx, requestIDMetadataKey, id)
		}
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}

// Shutdown gracefully stops srv, falling back to srv.Stop() if ctx expires.
func Shutdown(ctx context.Context, srv *grpc.Server) {
	done := make(chan struct{})
	go func() {
		srv.GracefulStop()
		close(done)
	}()

	select {
	case <-done:
	case <-ctx.Done():
		srv.Stop()
	}
}
