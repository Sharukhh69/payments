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
	"github.com/sharukhh69/payment/internal/platform/idempotency"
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

func parseWalletUUID(raw string) (uuid.UUID, error) {
	id, err := uuid.Parse(raw)
	if err != nil || id == uuid.Nil {
		var ve apperr.ValidationError
		ve.Add("wallet_id", "must be a valid non-nil UUID")
		return uuid.Nil, ve.Err()
	}
	return id, nil
}

// GetWallet returns wallet metadata for req.WalletId.
func (s *GRPCServer) GetWallet(ctx context.Context, req *walletv1.GetWalletRequest) (*walletv1.GetWalletResponse, error) {
	id, err := parseWalletUUID(req.GetWalletId())
	if err != nil {
		return nil, err
	}

	acct, err := s.svc.Wallet(ctx, id)
	if err != nil {
		return nil, err
	}

	var ownerID string
	if acct.OwnerID != nil {
		ownerID = acct.OwnerID.String()
	}

	return &walletv1.GetWalletResponse{
		Wallet: &walletv1.Wallet{
			Id:         acct.ID.String(),
			OwnerId:    ownerID,
			Name:       acct.Name,
			Currency:   acct.Currency,
			CreateTime: timestamppb.New(acct.CreatedAt),
		},
	}, nil
}

// GetBalance returns the derived balance for req.WalletId.
func (s *GRPCServer) GetBalance(ctx context.Context, req *walletv1.GetBalanceRequest) (*walletv1.GetBalanceResponse, error) {
	id, err := parseWalletUUID(req.GetWalletId())
	if err != nil {
		return nil, err
	}

	bal, err := s.svc.Balance(ctx, id)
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

// Transfer atomically moves funds between two wallets with idempotency protection.
func (s *GRPCServer) Transfer(ctx context.Context, req *walletv1.TransferRequest) (*walletv1.TransferResponse, error) {
	rawReq, err := proto.MarshalOptions{Deterministic: true}.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("marshal transfer request: %w", err)
	}

	key, err := idempotency.NewKeyFromBytes(
		anonymousScope,
		req.GetIdempotencyKey(),
		"GRPC",
		walletv1.WalletService_Transfer_FullMethodName,
		rawReq,
	)
	if err != nil {
		return nil, err
	}

	res, err := s.idem.Run(ctx, key, func(ctx context.Context, tx pgx.Tx) (idempotency.Response, error) {
		var money Money
		if req.GetAmount() != nil {
			money = Money{
				Amount:   req.GetAmount().GetAmountMinor(),
				Currency: req.GetAmount().GetCurrency(),
			}
		}

		posted, err := s.svc.WithTx(tx).Transfer(ctx, req.GetFromWalletId(), req.GetToWalletId(), money)
		if err != nil {
			return idempotency.Response{}, err
		}

		resp := &walletv1.TransferResponse{
			TransactionId: posted.Transaction.ID.String(),
			FromWalletId:  req.GetFromWalletId(),
			ToWalletId:    req.GetToWalletId(),
			Amount: &walletv1.Money{
				AmountMinor: money.Amount,
				Currency:    money.Currency,
			},
			CreateTime: timestamppb.New(posted.Transaction.CreatedAt),
		}

		body, err := proto.Marshal(resp)
		if err != nil {
			return idempotency.Response{}, fmt.Errorf("marshal transfer response: %w", err)
		}

		return idempotency.Response{
			StatusCode: 0,
			Body:       body,
		}, nil
	})
	if err != nil {
		return nil, err
	}

	if res.Replayed {
		_ = grpc.SetHeader(ctx, metadata.Pairs("idempotent-replayed", "true"))
	}

	var out walletv1.TransferResponse
	if err := proto.Unmarshal(res.Body, &out); err != nil {
		return nil, fmt.Errorf("unmarshal transfer response: %w", err)
	}
	return &out, nil
}
