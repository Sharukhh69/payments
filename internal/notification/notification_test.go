package notification

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sharukhh69/payment/internal/platform/apperr"
	"github.com/sharukhh69/payment/internal/platform/events"
	"github.com/sharukhh69/payment/internal/transfer/transferevents"
	"github.com/sharukhh69/payment/internal/wallet/walletevents"
)

// --- In-memory test doubles ---

type memoryStore struct {
	mu          sync.Mutex
	processed   map[uuid.UUID]bool
	deadLetters map[uuid.UUID]DeadLetter
	byEventID   map[uuid.UUID]uuid.UUID
}

func newMemoryStore() *memoryStore {
	return &memoryStore{
		processed:   make(map[uuid.UUID]bool),
		deadLetters: make(map[uuid.UUID]DeadLetter),
		byEventID:   make(map[uuid.UUID]uuid.UUID),
	}
}

func (m *memoryStore) HasProcessed(_ context.Context, eventID uuid.UUID) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.processed[eventID], nil
}

func (m *memoryStore) MarkProcessed(_ context.Context, eventID uuid.UUID, _, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.processed[eventID] = true
	return nil
}

func (m *memoryStore) UpsertDeadLetter(_ context.Context, p UpsertDeadLetterParams) (DeadLetter, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	if existingID, ok := m.byEventID[p.EventID]; ok {
		dl := m.deadLetters[existingID]
		dl.AttemptCount = p.AttemptCount
		dl.LastError = p.LastError
		dl.Status = "pending"
		dl.ResolvedAt = nil
		dl.UpdatedAt = now
		m.deadLetters[existingID] = dl
		return dl, nil
	}
	id := uuid.New()
	dl := DeadLetter{
		ID:           id,
		EventID:      p.EventID,
		EventType:    p.EventType,
		Subject:      p.Subject,
		Payload:      p.Payload,
		AttemptCount: p.AttemptCount,
		LastError:    p.LastError,
		Status:       "pending",
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	m.deadLetters[id] = dl
	m.byEventID[p.EventID] = id
	return dl, nil
}

func (m *memoryStore) GetDeadLetter(_ context.Context, id uuid.UUID) (DeadLetter, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	dl, ok := m.deadLetters[id]
	if !ok {
		return DeadLetter{}, apperr.ErrNotFound
	}
	return dl, nil
}

func (m *memoryStore) ListDeadLetters(_ context.Context, status string, limit, offset int32) ([]DeadLetter, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []DeadLetter
	for _, dl := range m.deadLetters {
		if status == "" || dl.Status == status {
			out = append(out, dl)
		}
	}
	start := min(int(offset), len(out))
	end := min(start+int(limit), len(out))
	return out[start:end], nil
}

func (m *memoryStore) ListPendingDeadLetters(ctx context.Context, limit int32) ([]DeadLetter, error) {
	return m.ListDeadLetters(ctx, "pending", limit, 0)
}

func (m *memoryStore) MarkDeadLetterResolved(_ context.Context, id uuid.UUID) (DeadLetter, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	dl, ok := m.deadLetters[id]
	if !ok {
		return DeadLetter{}, apperr.ErrNotFound
	}
	now := time.Now().UTC()
	dl.Status = "resolved"
	dl.ResolvedAt = &now
	dl.UpdatedAt = now
	m.deadLetters[id] = dl
	return dl, nil
}

func (m *memoryStore) RecordDeadLetterRetryFailure(_ context.Context, id uuid.UUID, lastErr string) (DeadLetter, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	dl, ok := m.deadLetters[id]
	if !ok {
		return DeadLetter{}, apperr.ErrNotFound
	}
	dl.AttemptCount++
	dl.LastError = lastErr
	dl.UpdatedAt = time.Now().UTC()
	m.deadLetters[id] = dl
	return dl, nil
}

type fakeUsers map[uuid.UUID]string

func (f fakeUsers) GetUserEmail(_ context.Context, userID uuid.UUID) (string, error) {
	email, ok := f[userID]
	if !ok {
		return "", fmt.Errorf("user %s not found", userID)
	}
	return email, nil
}

type fakeWallets map[uuid.UUID]uuid.UUID

func (f fakeWallets) GetWalletOwner(_ context.Context, walletID uuid.UUID) (uuid.UUID, error) {
	owner, ok := f[walletID]
	if !ok {
		return uuid.Nil, fmt.Errorf("wallet %s not found", walletID)
	}
	return owner, nil
}

type mockSender struct {
	mu      sync.Mutex
	failErr error
	sent    []Email
}

func (s *mockSender) Send(_ context.Context, msg Email) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failErr != nil {
		return s.failErr
	}
	s.sent = append(s.sent, msg)
	return nil
}

func (s *mockSender) setFail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failErr = err
}

func (s *mockSender) emails() []Email {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Email, len(s.sent))
	copy(out, s.sent)
	return out
}

type fakeJSMsg struct {
	subject      string
	data         []byte
	numDelivered uint64

	acked    bool
	nacked   bool
	nakDelay time.Duration
	termed   bool
}

func (m *fakeJSMsg) Metadata() (*jetstream.MsgMetadata, error) {
	return &jetstream.MsgMetadata{NumDelivered: m.numDelivered}, nil
}
func (m *fakeJSMsg) Data() []byte                        { return m.data }
func (m *fakeJSMsg) Headers() nats.Header                { return nil }
func (m *fakeJSMsg) Subject() string                     { return m.subject }
func (m *fakeJSMsg) Reply() string                       { return "" }
func (m *fakeJSMsg) Ack() error                          { m.acked = true; return nil }
func (m *fakeJSMsg) DoubleAck(_ context.Context) error   { m.acked = true; return nil }
func (m *fakeJSMsg) Nak() error                          { m.nacked = true; return nil }
func (m *fakeJSMsg) NakWithDelay(d time.Duration) error  { m.nacked = true; m.nakDelay = d; return nil }
func (m *fakeJSMsg) InProgress() error                   { return nil }
func (m *fakeJSMsg) Term() error                         { m.termed = true; return nil }
func (m *fakeJSMsg) TermWithReason(_ string) error       { m.termed = true; return nil }

// --- Tests ---

func TestFormatMoney(t *testing.T) {
	cases := []struct {
		amount   int64
		currency string
		want     string
	}{
		{0, "USD", "0.00 USD"},
		{5, "USD", "0.05 USD"},
		{12345, "usd", "123.45 USD"},
		{-990, "EUR", "-9.90 EUR"},
		{1500, "JPY", "1500 JPY"},
	}
	for _, tc := range cases {
		if got := FormatMoney(tc.amount, tc.currency); got != tc.want {
			t.Errorf("FormatMoney(%d, %q) = %q, want %q", tc.amount, tc.currency, got, tc.want)
		}
	}
}

func TestLoadConfig(t *testing.T) {
	_, err := LoadConfig(func(string) (string, bool) { return "", false })
	if err == nil {
		t.Fatal("expected error when NOTIFICATION_DATABASE_URL is missing")
	}

	env := map[string]string{
		"NOTIFICATION_DATABASE_URL": "postgres://payments:payments@localhost:5432/notification?sslmode=disable",
		"NOTIFICATION_MAX_RETRIES":  "7",
		"NOTIFICATION_SMTP_PORT":    "2525",
	}
	cfg, err := LoadConfig(func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	})
	if err != nil {
		t.Fatalf("LoadConfig unexpected error: %v", err)
	}
	if cfg.MaxRetries != 7 || cfg.SMTPPort != 2525 || cfg.HTTPAddr != ":8084" {
		t.Fatalf("unexpected config: %+v", cfg)
	}
}

func TestBackoffDelay(t *testing.T) {
	base := 100 * time.Millisecond
	maxD := 1 * time.Second
	for attempt := 1; attempt <= 6; attempt++ {
		d := BackoffDelay(attempt, base, maxD)
		if d <= 0 || d > maxD {
			t.Fatalf("attempt %d: delay %v out of bounds (0, %v]", attempt, d, maxD)
		}
	}
}

func TestHappyPath_EventsToEmails(t *testing.T) {
	ctx := context.Background()
	senderID := uuid.New()
	recipientID := uuid.New()
	fromWallet := uuid.New()
	toWallet := uuid.New()

	store := newMemoryStore()
	users := fakeUsers{
		senderID:    "alice@example.com",
		recipientID: "bob@example.com",
	}
	wallets := fakeWallets{
		fromWallet: senderID,
		toWallet:   recipientID,
	}
	sender := &mockSender{}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	svc := NewService(store, users, wallets, sender, logger)
	consumer := NewConsumer(svc, store, nil, logger, 3, 10*time.Millisecond, 100*time.Millisecond)

	// 1. TransferCompleted -> sends to sender and recipient
	ev, err := events.New(transferevents.TypeTransferCompleted, uuid.New(), transferevents.TransferCompleted{
		TransferID:   uuid.New(),
		UserID:       senderID,
		FromWalletID: fromWallet,
		ToWalletID:   toWallet,
		Amount:       2550,
		Currency:     "USD",
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(ev)
	msg := &fakeJSMsg{subject: transferevents.SubjectTransferCompleted, data: raw, numDelivered: 1}
	consumer.HandleMessage(ctx, msg)

	if !msg.acked {
		t.Fatal("expected message to be acked")
	}
	emails := sender.emails()
	if len(emails) != 2 {
		t.Fatalf("expected 2 emails (sender + recipient), got %d", len(emails))
	}
	if emails[0].To != "alice@example.com" || !strings.Contains(emails[0].Body, "25.50 USD") {
		t.Errorf("unexpected sender email: %+v", emails[0])
	}
	if emails[1].To != "bob@example.com" || !strings.Contains(emails[1].Body, "25.50 USD") {
		t.Errorf("unexpected recipient email: %+v", emails[1])
	}

	// 2. TransferFailed -> sends failure email to sender
	failEv, _ := events.New(transferevents.TypeTransferFailed, uuid.New(), transferevents.TransferFailed{
		TransferID:   uuid.New(),
		UserID:       senderID,
		FromWalletID: fromWallet,
		ToWalletID:   toWallet,
		Amount:       5000,
		Currency:     "USD",
		FinalState:   "failed",
		Reason:       "insufficient funds",
	})
	failRaw, _ := json.Marshal(failEv)
	failMsg := &fakeJSMsg{subject: transferevents.SubjectTransferFailed, data: failRaw, numDelivered: 1}
	consumer.HandleMessage(ctx, failMsg)

	if !failMsg.acked {
		t.Fatal("expected failed-transfer event message to be acked")
	}
	emails = sender.emails()
	if len(emails) != 3 {
		t.Fatalf("expected 3 total emails, got %d", len(emails))
	}
	if !strings.Contains(emails[2].Body, "insufficient funds") || !strings.Contains(emails[2].Body, "50.00 USD") {
		t.Errorf("unexpected failure email: %+v", emails[2])
	}

	// 3. DepositCompleted -> sends deposit email to wallet owner
	depEv, _ := events.New(walletevents.TypeDepositCompleted, toWallet, walletevents.DepositCompleted{
		TransactionID: uuid.New(),
		WalletID:      toWallet,
		Amount:        10000,
		Currency:      "USD",
	})
	depRaw, _ := json.Marshal(depEv)
	depMsg := &fakeJSMsg{subject: walletevents.SubjectDepositCompleted, data: depRaw, numDelivered: 1}
	consumer.HandleMessage(ctx, depMsg)

	if !depMsg.acked {
		t.Fatal("expected deposit event message to be acked")
	}
	emails = sender.emails()
	if len(emails) != 4 {
		t.Fatalf("expected 4 total emails, got %d", len(emails))
	}
	if emails[3].To != "bob@example.com" || !strings.Contains(emails[3].Body, "100.00 USD") {
		t.Errorf("unexpected deposit email: %+v", emails[3])
	}
}

func TestIdempotency_RedeliveredEventSendsOnce(t *testing.T) {
	ctx := context.Background()
	userID := uuid.New()
	store := newMemoryStore()
	users := fakeUsers{userID: "alice@example.com"}
	sender := &mockSender{}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	svc := NewService(store, users, fakeWallets{}, sender, logger)
	consumer := NewConsumer(svc, store, nil, logger, 3, 10*time.Millisecond, 100*time.Millisecond)

	ev, _ := events.New(transferevents.TypeTransferFailed, uuid.New(), transferevents.TransferFailed{
		TransferID: uuid.New(),
		UserID:     userID,
		Amount:     1200,
		Currency:   "USD",
		FinalState: "failed",
		Reason:     "insufficient funds",
	})
	raw, _ := json.Marshal(ev)

	msg1 := &fakeJSMsg{subject: transferevents.SubjectTransferFailed, data: raw, numDelivered: 1}
	msg2 := &fakeJSMsg{subject: transferevents.SubjectTransferFailed, data: raw, numDelivered: 2}

	consumer.HandleMessage(ctx, msg1)
	consumer.HandleMessage(ctx, msg2)

	if !msg1.acked || !msg2.acked {
		t.Fatal("expected both deliveries to be acked")
	}
	if got := len(sender.emails()); got != 1 {
		t.Fatalf("expected exactly 1 email sent across duplicate deliveries, got %d", got)
	}
}

func TestRetryAndDLQ_AndReplay(t *testing.T) {
	ctx := context.Background()
	userID := uuid.New()
	store := newMemoryStore()
	users := fakeUsers{userID: "alice@example.com"}
	sender := &mockSender{failErr: errors.New("smtp connection refused")}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	svc := NewService(store, users, fakeWallets{}, sender, logger)
	consumer := NewConsumer(svc, store, nil, logger, 3, 20*time.Millisecond, 200*time.Millisecond)

	ev, _ := events.New(transferevents.TypeTransferFailed, uuid.New(), transferevents.TransferFailed{
		TransferID: uuid.New(),
		UserID:     userID,
		Amount:     4200,
		Currency:   "USD",
		FinalState: "failed",
		Reason:     "insufficient funds",
	})
	raw, _ := json.Marshal(ev)

	// Attempt 1 & 2 -> NakWithDelay
	for attempt := uint64(1); attempt <= 2; attempt++ {
		m := &fakeJSMsg{subject: transferevents.SubjectTransferFailed, data: raw, numDelivered: attempt}
		consumer.HandleMessage(ctx, m)
		if !m.nacked || m.acked || m.nakDelay <= 0 {
			t.Fatalf("attempt %d: expected NakWithDelay, got acked=%v nacked=%v delay=%v", attempt, m.acked, m.nacked, m.nakDelay)
		}
	}

	// Attempt 3 (reaches maxRetries=3) -> parked in DLQ and Acked
	m3 := &fakeJSMsg{subject: transferevents.SubjectTransferFailed, data: raw, numDelivered: 3}
	consumer.HandleMessage(ctx, m3)
	if !m3.acked || m3.nacked {
		t.Fatalf("attempt 3: expected Ack after DLQ handoff, got acked=%v nacked=%v", m3.acked, m3.nacked)
	}

	// Inspect DLQ via HTTP handler
	mux := http.NewServeMux()
	NewHandler(svc).RegisterRoutes(mux)

	listReq := httptest.NewRequest(http.MethodGet, "/internal/dlq?status=pending", nil)
	listRec := httptest.NewRecorder()
	mux.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /internal/dlq status = %d, want 200: %s", listRec.Code, listRec.Body.String())
	}

	var listResp struct {
		Items []DeadLetter `json:"items"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Items) != 1 {
		t.Fatalf("expected 1 DLQ item, got %d", len(listResp.Items))
	}
	dlqItem := listResp.Items[0]
	if dlqItem.AttemptCount != 3 || !strings.Contains(dlqItem.LastError, "smtp connection refused") {
		t.Fatalf("unexpected DLQ metadata: %+v", dlqItem)
	}

	// Recover SMTP and replay via HTTP endpoint
	sender.setFail(nil)

	replayReq := httptest.NewRequest(http.MethodPost, "/internal/dlq/"+dlqItem.ID.String()+"/replay", nil)
	replayRec := httptest.NewRecorder()
	mux.ServeHTTP(replayRec, replayReq)
	if replayRec.Code != http.StatusOK {
		t.Fatalf("POST /internal/dlq/{id}/replay status = %d, want 200: %s", replayRec.Code, replayRec.Body.String())
	}

	var resolved DeadLetter
	if err := json.Unmarshal(replayRec.Body.Bytes(), &resolved); err != nil {
		t.Fatal(err)
	}
	if resolved.Status != "resolved" || resolved.ResolvedAt == nil {
		t.Fatalf("expected resolved DLQ item, got %+v", resolved)
	}
	if len(sender.emails()) != 1 {
		t.Fatalf("expected 1 email delivered after replay, got %d", len(sender.emails()))
	}

	// Replaying again is idempotent and sends no duplicate email
	replayRec2 := httptest.NewRecorder()
	mux.ServeHTTP(replayRec2, httptest.NewRequest(http.MethodPost, "/internal/dlq/"+dlqItem.ID.String()+"/replay", nil))
	if replayRec2.Code != http.StatusOK {
		t.Fatalf("second replay status = %d, want 200", replayRec2.Code)
	}
	if len(sender.emails()) != 1 {
		t.Fatalf("expected still 1 email after idempotent replay, got %d", len(sender.emails()))
	}
}

func TestSMTPSender_RealTCPServer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var received bytes.Buffer
	done := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			done <- err
			return
		}
		defer conn.Close()

		rw := bufio.NewReadWriter(bufio.NewReader(conn), bufio.NewWriter(conn))
		writeLine := func(s string) {
			_, _ = rw.WriteString(s + "\r\n")
			_ = rw.Flush()
		}

		writeLine("220 localhost ESMTP test")
		inData := false
		for {
			line, err := rw.ReadString('\n')
			if err != nil {
				done <- err
				return
			}
			trimmed := strings.TrimRight(line, "\r\n")
			if inData {
				if trimmed == "." {
					inData = false
					writeLine("250 OK")
					continue
				}
				received.WriteString(trimmed + "\n")
				continue
			}
			upper := strings.ToUpper(trimmed)
			switch {
			case strings.HasPrefix(upper, "EHLO"), strings.HasPrefix(upper, "HELO"):
				writeLine("250-localhost")
				writeLine("250 OK")
			case strings.HasPrefix(upper, "MAIL FROM:"):
				writeLine("250 OK")
			case strings.HasPrefix(upper, "RCPT TO:"):
				writeLine("250 OK")
			case upper == "DATA":
				inData = true
				writeLine("354 End data with <CR><LF>.<CR><LF>")
			case upper == "QUIT":
				writeLine("221 Bye")
				done <- nil
				return
			default:
				writeLine("250 OK")
			}
		}
	}()

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)

	sender := NewSMTPSender(host, port, "no-reply@payments.local", 2*time.Second)
	err = sender.Send(context.Background(), Email{
		To:      "bob@example.com",
		Subject: "Transfer received: 10.00 USD",
		Body:    "Hello Bob, you received 10.00 USD.",
	})
	if err != nil {
		t.Fatalf("SMTPSender.Send failed: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("test SMTP server error: %v", err)
	}

	got := received.String()
	if !strings.Contains(got, "To: bob@example.com") || !strings.Contains(got, "Hello Bob, you received 10.00 USD.") {
		t.Fatalf("unexpected SMTP payload:\n%s", got)
	}
}
