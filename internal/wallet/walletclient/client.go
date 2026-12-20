package walletclient

import (
	"context"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/keepalive"

	walletv1 "github.com/sharukhh69/payment/gen/wallet/v1"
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
				{"service": "wallet.v1.WalletService", "method": "GetWallet"},
				{"service": "wallet.v1.WalletService", "method": "GetBalance"}
			],
			"retryPolicy": {
				"maxAttempts": 3,
				"initialBackoff": "0.1s",
				"maxBackoff": "1s",
				"backoffMultiplier": 2,
				"retryableStatusCodes": ["UNAVAILABLE"]
			}
		},
		{
			"name": [
				{"service": "wallet.v1.WalletService", "method": "Deposit"},
				{"service": "wallet.v1.WalletService", "method": "Transfer"},
				{"service": "wallet.v1.HoldService", "method": "Hold"},
				{"service": "wallet.v1.HoldService", "method": "Capture"},
				{"service": "wallet.v1.HoldService", "method": "Release"}
			],
			"retryPolicy": {
				"maxAttempts": 3,
				"initialBackoff": "0.1s",
				"maxBackoff": "1s",
				"backoffMultiplier": 2,
				"retryableStatusCodes": ["UNAVAILABLE", "ABORTED"]
			}
		}
	]
}`

// Client wraps typed WalletService and HoldService gRPC clients and their connection.
type Client struct {
	walletv1.WalletServiceClient
	Hold walletv1.HoldServiceClient
	conn *grpc.ClientConn
}

// New dials target and returns a configured WalletService + HoldService client
// with round-robin load balancing, retries, request-ID propagation, and a
// default 3-second per-call deadline.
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
		WalletServiceClient: walletv1.NewWalletServiceClient(conn),
		Hold:                walletv1.NewHoldServiceClient(conn),
		conn:                conn,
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
