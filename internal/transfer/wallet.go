package transfer

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	walletv1 "github.com/sharukhh69/payment/gen/wallet/v1"
	"github.com/sharukhh69/payment/internal/wallet/walletclient"
)

// RejectionError indicates a permanent business or validation rejection from the
// wallet service (no retry will succeed).
type RejectionError struct {
	Code    string
	Message string
}

func (e *RejectionError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	}
	return e.Message
}

// WalletClient abstracts HoldService operations for the saga orchestrator.
type WalletClient interface {
	Hold(ctx context.Context, holdID, ownerID, walletID uuid.UUID, amount int64, currency string) error
	Capture(ctx context.Context, holdID, toWalletID uuid.UUID) error
	Release(ctx context.Context, holdID uuid.UUID) error
}

// FXWalletClient is an optional extension of WalletClient supporting cross-currency capture.
type FXWalletClient interface {
	CaptureFX(ctx context.Context, holdID, toWalletID uuid.UUID, targetAmount int64, targetCurrency string) error
}

// GRPCWalletClient adapts *walletclient.Client to WalletClient.
type GRPCWalletClient struct {
	client *walletclient.Client
}

// NewGRPCWalletClient creates a GRPCWalletClient.
func NewGRPCWalletClient(client *walletclient.Client) *GRPCWalletClient {
	return &GRPCWalletClient{client: client}
}

func (w *GRPCWalletClient) Hold(ctx context.Context, holdID, ownerID, walletID uuid.UUID, amount int64, currency string) error {
	_, err := w.client.Hold.Hold(ctx, &walletv1.HoldRequest{
		HoldId:   holdID.String(),
		OwnerId:  ownerID.String(),
		WalletId: walletID.String(),
		Amount: &walletv1.Money{
			AmountMinor: amount,
			Currency:    currency,
		},
	})
	return classifyRPCError(err)
}

func (w *GRPCWalletClient) Capture(ctx context.Context, holdID, toWalletID uuid.UUID) error {
	_, err := w.client.Hold.Capture(ctx, &walletv1.CaptureRequest{
		HoldId:     holdID.String(),
		ToWalletId: toWalletID.String(),
	})
	return classifyRPCError(err)
}

func (w *GRPCWalletClient) CaptureFX(ctx context.Context, holdID, toWalletID uuid.UUID, targetAmount int64, targetCurrency string) error {
	_, err := w.client.Hold.Capture(ctx, &walletv1.CaptureRequest{
		HoldId:            holdID.String(),
		ToWalletId:        toWalletID.String(),
		TargetAmountMinor: targetAmount,
		TargetCurrency:    targetCurrency,
	})
	return classifyRPCError(err)
}

func (w *GRPCWalletClient) Release(ctx context.Context, holdID uuid.UUID) error {
	_, err := w.client.Hold.Release(ctx, &walletv1.ReleaseRequest{
		HoldId: holdID.String(),
	})
	return classifyRPCError(err)
}

func classifyRPCError(err error) error {
	if err == nil {
		return nil
	}

	st, ok := status.FromError(err)
	if !ok {
		return err
	}

	switch st.Code() {
	case codes.FailedPrecondition:
		code := "failed_precondition"
		for _, d := range st.Details() {
			if ei, ok := d.(*errdetails.ErrorInfo); ok && ei.GetReason() != "" {
				code = ei.GetReason()
				break
			}
		}
		return &RejectionError{Code: code, Message: st.Message()}
	case codes.NotFound:
		return &RejectionError{Code: "wallet_not_found", Message: st.Message()}
	case codes.InvalidArgument:
		return &RejectionError{Code: "invalid_argument", Message: st.Message()}
	default:
		return err
	}
}
