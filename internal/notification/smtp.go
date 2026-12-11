package notification

import (
	"context"
	"fmt"
	"net"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

// Email represents an outgoing plain-text notification email.
type Email struct {
	To      string
	Subject string
	Body    string
}

// EmailSender delivers notification emails.
type EmailSender interface {
	Send(ctx context.Context, msg Email) error
}

// SMTPSender delivers emails to an SMTP server (such as Mailpit) with
// context-aware dialing and per-send timeouts.
type SMTPSender struct {
	addr    string
	host    string
	from    string
	timeout time.Duration
}

// NewSMTPSender creates an SMTPSender targeting host:port.
func NewSMTPSender(host string, port int, from string, timeout time.Duration) *SMTPSender {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &SMTPSender{
		addr:    net.JoinHostPort(host, strconv.Itoa(port)),
		host:    host,
		from:    from,
		timeout: timeout,
	}
}

// Send connects to the SMTP server and delivers msg.
func (s *SMTPSender) Send(ctx context.Context, msg Email) error {
	sendCtx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()

	dialer := net.Dialer{Timeout: s.timeout}
	conn, err := dialer.DialContext(sendCtx, "tcp", s.addr)
	if err != nil {
		return fmt.Errorf("smtp dial %s: %w", s.addr, err)
	}

	if deadline, ok := sendCtx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}

	client, err := smtp.NewClient(conn, s.host)
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("smtp client: %w", err)
	}
	defer func() { _ = client.Close() }()

	if err := client.Mail(s.from); err != nil {
		return fmt.Errorf("smtp MAIL FROM: %w", err)
	}
	if err := client.Rcpt(msg.To); err != nil {
		return fmt.Errorf("smtp RCPT TO: %w", err)
	}

	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("smtp DATA: %w", err)
	}

	raw := buildRFC2822Message(s.from, msg.To, msg.Subject, msg.Body)
	if _, err := w.Write([]byte(raw)); err != nil {
		_ = w.Close()
		return fmt.Errorf("smtp write body: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("smtp close data: %w", err)
	}

	if err := client.Quit(); err != nil {
		return fmt.Errorf("smtp QUIT: %w", err)
	}
	return nil
}

func buildRFC2822Message(from, to, subject, body string) string {
	var b strings.Builder
	b.WriteString("From: " + sanitizeHeader(from) + "\r\n")
	b.WriteString("To: " + sanitizeHeader(to) + "\r\n")
	b.WriteString("Subject: " + sanitizeHeader(subject) + "\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	b.WriteString("\r\n")
	b.WriteString(strings.ReplaceAll(body, "\n", "\r\n"))
	return b.String()
}

func sanitizeHeader(v string) string {
	v = strings.ReplaceAll(v, "\r", "")
	v = strings.ReplaceAll(v, "\n", "")
	return v
}
