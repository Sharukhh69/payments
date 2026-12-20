package authclient

import (
	"context"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/keepalive"

	authv1 "github.com/sharukhh69/payment/gen/auth/v1"
	"github.com/sharukhh69/payment/internal/platform/grpcx"
)

const defaultCallTimeout = 3 * time.Second

const serviceConfigJSON = `{
	"loadBalancingConfig": [{"round_robin": {}}],
	"retryThrottling": {
		"maxTokens": 10,
		"tokenRatio": 0.1
	},
	"methodConfig": [
		{
			"name": [
				{"service": "auth.v1.AuthService", "method": "GetUser"}
			],
			"retryPolicy": {
				"maxAttempts": 3,
				"initialBackoff": "0.1s",
				"maxBackoff": "1s",
				"backoffMultiplier": 2,
				"retryableStatusCodes": ["UNAVAILABLE"]
			}
		}
	]
}`

// Client wraps a typed AuthService gRPC client and its connection.
type Client struct {
	authv1.AuthServiceClient
	conn *grpc.ClientConn
}

// New dials target and returns a configured AuthService client.
func New(target string, opts ...grpc.DialOption) (*Client, error) {
	baseOpts := []grpc.DialOption{
		grpc.WithStatsHandler(otelgrpc.NewClientHandler()),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                30 * time.Second,
			Timeout:             10 * time.Second,
			PermitWithoutStream: true,
		}),
		grpc.WithDefaultServiceConfig(serviceConfigJSON),
		grpc.WithChainUnaryInterceptor(
			grpcx.PropagateRequestID(),
			defaultTimeoutInterceptor(defaultCallTimeout),
		),
	}
	baseOpts = append(baseOpts, opts...)

	conn, err := grpc.NewClient(target, baseOpts...)
	if err != nil {
		return nil, err
	}

	return &Client{
		AuthServiceClient: authv1.NewAuthServiceClient(conn),
		conn:              conn,
	}, nil
}

// Close closes the underlying gRPC connection.
func (c *Client) Close() error {
	return c.conn.Close()
}

func defaultTimeoutInterceptor(d time.Duration) grpc.UnaryClientInterceptor {
	return func(
		ctx context.Context,
		method string,
		req, reply any,
		cc *grpc.ClientConn,
		invoker grpc.UnaryInvoker,
		opts ...grpc.CallOption,
	) error {
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, d)
			defer cancel()
		}
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}
