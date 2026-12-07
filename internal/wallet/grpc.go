package wallet

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	walletv1 "github.com/sharukhh69/payment/gen/wallet/v1"
	"github.com/sharukhh69/payment/internal/platform/apperr"
	"github.com/sharukhh69/payment/internal/platform/authn"
	"github.com/sharukhh69/payment/internal/platform/idempotency"
	"github.com/sharukhh69/payment/internal/wallet/walletdb"
)

// GRPCServer implements walletv1.WalletServiceServer.
type GRPCServer struct {
	walletv1.UnimplementedWalletServiceServer
	svc  *Service
	idem *idempotency.Store
}

// NewGRPCServer creates a wallet gRPC server backed by svc and idem.
func NewGRPCServer(svc *Service, idem *idempotency.Store) *GRPCServer {
	return &GRPCServer{svc: svc, idem: idem}
}

func callerFromContext(ctx context.Context) (uuid.UUID, error) {
	uid, ok := authn.UserID(ctx)
	if !ok {
		return uuid.Nil, apperr.ErrUnauthenticated
	}
	return uid, nil
}

func parseWalletUUID(raw string) (uuid.UUID, error) {
	id, err := uuid.Parse(raw)
	if err != nil || id == uuid.Nil {
		var ve apperr.ValidationError
		ve.Add("wallet_id", "must be a valid non-nil UUID")
		return uuid.Nil, ve.Err()
	}
	return id, nil
}

func toProtoWallet(acct walletdb.Account) *walletv1.Wallet {
	var ownerID string
	if acct.OwnerID != nil {
		ownerID = acct.OwnerID.String()
	}
	return &walletv1.Wallet{
		Id:         acct.ID.String(),
		OwnerId:    ownerID,
		Name:       acct.Name,
		Currency:   acct.Currency,
		CreateTime: timestamppb.New(acct.CreatedAt),
	}
}

// CreateWallet creates a wallet owned by the authenticated caller.
func (s *GRPCServer) CreateWallet(ctx context.Context, req *walletv1.CreateWalletRequest) (*walletv1.CreateWalletResponse, error) {
	caller, err := callerFromContext(ctx)
	if err != nil {
		return nil, err
	}

	acct, err := s.svc.CreateWallet(ctx, caller.String(), req.GetCurrency())
	if err != nil {
		return nil, err
	}

	return &walletv1.CreateWalletResponse{
		Wallet: toProtoWallet(acct),
	}, nil
}

// GetWallet returns wallet metadata for req.WalletId owned by the caller.
func (s *GRPCServer) GetWallet(ctx context.Context, req *walletv1.GetWalletRequest) (*walletv1.GetWalletResponse, error) {
	caller, err := callerFromContext(ctx)
	if err != nil {
		return nil, err
	}

	id, err := parseWalletUUID(req.GetWalletId())
	if err != nil {
		return nil, err
	}

	acct, err := s.svc.As(caller).Wallet(ctx, id)
	if err != nil {
		return nil, err
	}

	return &walletv1.GetWalletResponse{
		Wallet: toProtoWallet(acct),
	}, nil
}

// GetBalance returns the derived balance for req.WalletId owned by the caller.
func (s *GRPCServer) GetBalance(ctx context.Context, req *walletv1.GetBalanceRequest) (*walletv1.GetBalanceResponse, error) {
	caller, err := callerFromContext(ctx)
	if err != nil {
		return nil, err
	}

	id, err := parseWalletUUID(req.GetWalletId())
	if err != nil {
		return nil, err
	}

	bal, err := s.svc.As(caller).Balance(ctx, id)
	if err != nil {
		return nil, err
	}

	return &walletv1.GetBalanceResponse{
		WalletId: bal.AccountID.String(),
		Balance: &walletv1.Money{
			AmountMinor: bal.Balance,
			Currency:    bal.Currency,
		},
	}, nil
}

// Deposit atomically credits a caller-owned wallet with idempotency protection.
func (s *GRPCServer) Deposit(ctx context.Context, req *walletv1.DepositRequest) (*walletv1.DepositResponse, error) {
	caller, err := callerFromContext(ctx)
	if err != nil {
		return nil, err
	}

	id, err := parseWalletUUID(req.GetWalletId())
	if err != nil {
		return nil, err
	}

	var out walletv1.DepositResponse
	err = runIdempotentProto(
		ctx,
		s.idem,
		caller.String(),
		req.GetIdempotencyKey(),
		walletv1.WalletService_Deposit_FullMethodName,
		req,
		&out,
		func(ctx context.Context, tx pgx.Tx) (proto.Message, error) {
			var money Money
			if req.GetAmount() != nil {
				money = Money{
					Amount:   req.GetAmount().GetAmountMinor(),
					Currency: req.GetAmount().GetCurrency(),
				}
			}

			posted, err := s.svc.As(caller).WithTx(tx).Deposit(ctx, id, money)
			if err != nil {
				return nil, err
			}

			return &walletv1.DepositResponse{
				TransactionId: posted.Transaction.ID.String(),
				WalletId:      id.String(),
				Amount: &walletv1.Money{
					AmountMinor: money.Amount,
					Currency:    money.Currency,
				},
				CreateTime: timestamppb.New(posted.Transaction.CreatedAt),
			}, nil
		},
	)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// Transfer atomically moves funds from a caller-owned wallet with idempotency protection.
func (s *GRPCServer) Transfer(ctx context.Context, req *walletv1.TransferRequest) (*walletv1.TransferResponse, error) {
	caller, err := callerFromContext(ctx)
	if err != nil {
		return nil, err
	}

	var out walletv1.TransferResponse
	err = runIdempotentProto(
		ctx,
		s.idem,
		caller.String(),
		req.GetIdempotencyKey(),
		walletv1.WalletService_Transfer_FullMethodName,
		req,
		&out,
		func(ctx context.Context, tx pgx.Tx) (proto.Message, error) {
			var money Money
			if req.GetAmount() != nil {
				money = Money{
					Amount:   req.GetAmount().GetAmountMinor(),
					Currency: req.GetAmount().GetCurrency(),
				}
			}

			posted, err := s.svc.As(caller).WithTx(tx).Transfer(ctx, req.GetFromWalletId(), req.GetToWalletId(), money)
			if err != nil {
				return nil, err
			}

			return &walletv1.TransferResponse{
				TransactionId: posted.Transaction.ID.String(),
				FromWalletId:  req.GetFromWalletId(),
				ToWalletId:    req.GetToWalletId(),
				Amount: &walletv1.Money{
					AmountMinor: money.Amount,
					Currency:    money.Currency,
				},
				CreateTime: timestamppb.New(posted.Transaction.CreatedAt),
			}, nil
		},
	)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func runIdempotentProto(
	ctx context.Context,
	idem *idempotency.Store,
	scope, idemKey, method string,
	req, out proto.Message,
	fn func(ctx context.Context, tx pgx.Tx) (proto.Message, error),
) error {
	rawReq, err := proto.MarshalOptions{Deterministic: true}.Marshal(req)
	if err != nil {
		return fmt.Errorf("marshal request: %w", err)
	}

	key, err := idempotency.NewKeyFromBytes(scope, idemKey, "GRPC", method, rawReq)
	if err != nil {
		return err
	}

	res, err := idem.Run(ctx, key, func(ctx context.Context, tx pgx.Tx) (idempotency.Response, error) {
		msg, err := fn(ctx, tx)
		if err != nil {
			return idempotency.Response{}, err
		}
		body, err := proto.Marshal(msg)
		if err != nil {
			return idempotency.Response{}, fmt.Errorf("marshal response: %w", err)
		}
		return idempotency.Response{StatusCode: 0, Body: body}, nil
	})
	if err != nil {
		return err
	}

	if res.Replayed {
		_ = grpc.SetHeader(ctx, metadata.Pairs("idempotent-replayed", "true"))
	}

	if err := proto.Unmarshal(res.Body, out); err != nil {
		return fmt.Errorf("unmarshal response: %w", err)
	}
	return nil
}
