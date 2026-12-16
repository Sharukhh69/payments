package notification

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	authv1 "github.com/sharukhh69/payment/gen/auth/v1"
	walletv1 "github.com/sharukhh69/payment/gen/wallet/v1"
	"github.com/sharukhh69/payment/internal/platform/events"
	"github.com/sharukhh69/payment/internal/transfer/transferevents"
	"github.com/sharukhh69/payment/internal/wallet/walletevents"
)

// PermanentError marks a failure that should not be retried (e.g. malformed payload)
// and should be parked in the DLQ immediately.
type PermanentError struct {
	Err error
}

func (e *PermanentError) Error() string { return e.Err.Error() }
func (e *PermanentError) Unwrap() error { return e.Err }

func isPermanent(err error) bool {
	var pe *PermanentError
	return errors.As(err, &pe)
}

// UserLookup resolves a user's email address by user ID.
type UserLookup interface {
	GetUserEmail(ctx context.Context, userID uuid.UUID) (string, error)
}

// WalletOwnerLookup resolves the owner user ID of a wallet.
type WalletOwnerLookup interface {
	GetWalletOwner(ctx context.Context, walletID uuid.UUID) (uuid.UUID, error)
}

// GRPCUserLookup adapts authv1.AuthServiceClient to UserLookup.
type GRPCUserLookup struct {
	client authv1.AuthServiceClient
}

// NewGRPCUserLookup creates a GRPCUserLookup.
func NewGRPCUserLookup(client authv1.AuthServiceClient) *GRPCUserLookup {
	return &GRPCUserLookup{client: client}
}

func (g *GRPCUserLookup) GetUserEmail(ctx context.Context, userID uuid.UUID) (string, error) {
	resp, err := g.client.GetUser(ctx, &authv1.GetUserRequest{UserId: userID.String()})
	if err != nil {
		return "", fmt.Errorf("auth GetUser(%s): %w", userID, err)
	}
	if resp.GetUser() == nil || resp.GetUser().GetEmail() == "" {
		return "", fmt.Errorf("auth GetUser(%s): empty email", userID)
	}
	return resp.GetUser().GetEmail(), nil
}

// GRPCWalletOwnerLookup adapts walletv1.HoldServiceClient to WalletOwnerLookup.
type GRPCWalletOwnerLookup struct {
	client walletv1.HoldServiceClient
}

// NewGRPCWalletOwnerLookup creates a GRPCWalletOwnerLookup.
func NewGRPCWalletOwnerLookup(client walletv1.HoldServiceClient) *GRPCWalletOwnerLookup {
	return &GRPCWalletOwnerLookup{client: client}
}

func (g *GRPCWalletOwnerLookup) GetWalletOwner(ctx context.Context, walletID uuid.UUID) (uuid.UUID, error) {
	resp, err := g.client.GetWalletOwner(ctx, &walletv1.GetWalletOwnerRequest{WalletId: walletID.String()})
	if err != nil {
		return uuid.Nil, fmt.Errorf("wallet GetWalletOwner(%s): %w", walletID, err)
	}
	uid, err := uuid.Parse(resp.GetOwnerId())
	if err != nil {
		return uuid.Nil, fmt.Errorf("wallet GetWalletOwner(%s): invalid owner_id %q: %w", walletID, resp.GetOwnerId(), err)
	}
	return uid, nil
}

// Service processes payment/transfer events into idempotent email notifications
// and manages dead-letter inspection and replay.
type Service struct {
	store   Store
	users   UserLookup
	wallet  WalletOwnerLookup
	sender  EmailSender
	logger  *slog.Logger
	metrics *Metrics
}

// SetMetrics attaches Prometheus notification metrics to Service.
func (s *Service) SetMetrics(m *Metrics) {
	s.metrics = m
}

// NewService constructs a notification Service.
func NewService(
	store Store,
	users UserLookup,
	wallet WalletOwnerLookup,
	sender EmailSender,
	logger *slog.Logger,
) *Service {
	return &Service{
		store:  store,
		users:  users,
		wallet: wallet,
		sender: sender,
		logger: logger,
	}
}

// ProcessEvent decodes rawPayload, checks idempotency, sends the relevant
// email notification(s), and marks the event as processed on success.
func (s *Service) ProcessEvent(ctx context.Context, subject string, rawPayload []byte) error {
	var ev events.Event
	if err := json.Unmarshal(rawPayload, &ev); err != nil {
		return &PermanentError{Err: fmt.Errorf("unmarshal event envelope: %w", err)}
	}
	if ev.ID == uuid.Nil {
		return &PermanentError{Err: errors.New("event id is nil")}
	}

	processed, err := s.store.HasProcessed(ctx, ev.ID)
	if err != nil {
		return err
	}
	if processed {
		if s.logger != nil {
			s.logger.DebugContext(ctx, "skipping already processed event", "event_id", ev.ID, "type", ev.Type)
		}
		return nil
	}

	switch ev.Type {
	case transferevents.TypeTransferCompleted:
		err = s.handleTransferCompleted(ctx, ev.Data)
		s.recordEmailOutcome(ev.Type, err)
		if err != nil {
			return err
		}
	case transferevents.TypeTransferFailed:
		err = s.handleTransferFailed(ctx, ev.Data)
		s.recordEmailOutcome(ev.Type, err)
		if err != nil {
			return err
		}
	case walletevents.TypeDepositCompleted:
		err = s.handleDepositCompleted(ctx, ev.Data)
		s.recordEmailOutcome(ev.Type, err)
		if err != nil {
			return err
		}
	default:
		// Non-notifiable events (e.g. wallet.wallet.created.v1 or wallet.transfer.completed.v1
		// which is already covered by transfer.transfer.completed.v1) are acknowledged cleanly.
		if s.logger != nil {
			s.logger.DebugContext(ctx, "ignoring non-notifiable event", "event_id", ev.ID, "type", ev.Type)
		}
	}

	if err := s.store.MarkProcessed(ctx, ev.ID, ev.Type, subject); err != nil {
		return err
	}
	return nil
}

func (s *Service) handleTransferCompleted(ctx context.Context, raw json.RawMessage) error {
	var data transferevents.TransferCompleted
	if err := json.Unmarshal(raw, &data); err != nil {
		return &PermanentError{Err: fmt.Errorf("unmarshal transfer.completed: %w", err)}
	}

	formatted := FormatMoney(data.Amount, data.Currency)

	senderEmail, err := s.users.GetUserEmail(ctx, data.UserID)
	if err != nil {
		return err
	}
	if err := s.sender.Send(ctx, Email{
		To:      senderEmail,
		Subject: fmt.Sprintf("Transfer sent: %s", formatted),
		Body: fmt.Sprintf(
			"Your transfer of %s has completed.\n\nTransfer ID: %s\nFrom Wallet: %s\nTo Wallet: %s\n",
			formatted, data.TransferID, data.FromWalletID, data.ToWalletID,
		),
	}); err != nil {
		return fmt.Errorf("send sender email: %w", err)
	}

	if s.wallet != nil {
		recipientID, err := s.wallet.GetWalletOwner(ctx, data.ToWalletID)
		if err != nil {
			return err
		}
		recipientEmail, err := s.users.GetUserEmail(ctx, recipientID)
		if err != nil {
			return err
		}
		if err := s.sender.Send(ctx, Email{
			To:      recipientEmail,
			Subject: fmt.Sprintf("Transfer received: %s", formatted),
			Body: fmt.Sprintf(
				"You received a transfer of %s.\n\nTransfer ID: %s\nTo Wallet: %s\n",
				formatted, data.TransferID, data.ToWalletID,
			),
		}); err != nil {
			return fmt.Errorf("send recipient email: %w", err)
		}
	}

	return nil
}

func (s *Service) handleTransferFailed(ctx context.Context, raw json.RawMessage) error {
	var data transferevents.TransferFailed
	if err := json.Unmarshal(raw, &data); err != nil {
		return &PermanentError{Err: fmt.Errorf("unmarshal transfer.failed: %w", err)}
	}

	formatted := FormatMoney(data.Amount, data.Currency)
	senderEmail, err := s.users.GetUserEmail(ctx, data.UserID)
	if err != nil {
		return err
	}

	reason := data.Reason
	if reason == "" {
		reason = data.FinalState
	}

	return s.sender.Send(ctx, Email{
		To:      senderEmail,
		Subject: fmt.Sprintf("Transfer failed: %s", formatted),
		Body: fmt.Sprintf(
			"Your transfer of %s could not be completed.\n\nTransfer ID: %s\nStatus: %s\nReason: %s\n",
			formatted, data.TransferID, data.FinalState, reason,
		),
	})
}

func (s *Service) handleDepositCompleted(ctx context.Context, raw json.RawMessage) error {
	if s.wallet == nil {
		return nil
	}
	var data walletevents.DepositCompleted
	if err := json.Unmarshal(raw, &data); err != nil {
		return &PermanentError{Err: fmt.Errorf("unmarshal deposit.completed: %w", err)}
	}

	ownerID, err := s.wallet.GetWalletOwner(ctx, data.WalletID)
	if err != nil {
		return err
	}
	email, err := s.users.GetUserEmail(ctx, ownerID)
	if err != nil {
		return err
	}

	formatted := FormatMoney(data.Amount, data.Currency)
	return s.sender.Send(ctx, Email{
		To:      email,
		Subject: fmt.Sprintf("Deposit received: %s", formatted),
		Body: fmt.Sprintf(
			"A deposit of %s has been credited to your wallet.\n\nTransaction ID: %s\nWallet ID: %s\n",
			formatted, data.TransactionID, data.WalletID,
		),
	})
}

func (s *Service) recordEmailOutcome(eventType string, err error) {
	if s.metrics == nil {
		return
	}
	status := "sent"
	if err != nil {
		status = "failed"
	}
	s.metrics.emailsTotal.WithLabelValues(eventType, status).Inc()
}

// ListDeadLetters returns dead-lettered notifications filtered by status.
func (s *Service) ListDeadLetters(ctx context.Context, status string, limit, offset int32) ([]DeadLetter, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	return s.store.ListDeadLetters(ctx, status, limit, offset)
}

// GetDeadLetter returns a single dead-letter record by ID.
func (s *Service) GetDeadLetter(ctx context.Context, id uuid.UUID) (DeadLetter, error) {
	return s.store.GetDeadLetter(ctx, id)
}

// ReplayDeadLetter replays a single dead-lettered notification through ProcessEvent.
// If it succeeds, the record is marked resolved; if it fails, attempt_count and last_error are updated.
func (s *Service) ReplayDeadLetter(ctx context.Context, id uuid.UUID) (DeadLetter, error) {
	dl, err := s.store.GetDeadLetter(ctx, id)
	if err != nil {
		return DeadLetter{}, err
	}
	if dl.Status == "resolved" {
		return dl, nil
	}

	if err := s.ProcessEvent(ctx, dl.Subject, dl.Payload); err != nil {
		if s.metrics != nil {
			s.metrics.dlqReplays.WithLabelValues("failed").Inc()
		}
		updated, recErr := s.store.RecordDeadLetterRetryFailure(ctx, id, err.Error())
		if recErr != nil {
			return dl, fmt.Errorf("replay failed (%w); also failed to record error: %v", err, recErr)
		}
		return updated, err
	}

	resolved, err := s.store.MarkDeadLetterResolved(ctx, id)
	if err == nil && s.metrics != nil {
		s.metrics.dlqReplays.WithLabelValues("resolved").Inc()
		s.metrics.dlqItems.Dec()
	}
	return resolved, err
}

// ReplayPendingDeadLetters replays up to limit pending DLQ entries.
func (s *Service) ReplayPendingDeadLetters(ctx context.Context, limit int32) ([]DeadLetter, []error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	items, err := s.store.ListPendingDeadLetters(ctx, limit)
	if err != nil {
		return nil, []error{err}
	}

	var results []DeadLetter
	var errs []error
	for _, item := range items {
		res, err := s.ReplayDeadLetter(ctx, item.ID)
		results = append(results, res)
		if err != nil {
			errs = append(errs, fmt.Errorf("dlq %s: %w", item.ID, err))
		}
	}
	return results, errs
}
