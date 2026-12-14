package notify

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"github.com/scott/castbot/internal/store"
)

const (
	SMTPStartTLS = "starttls"
	SMTPImplicit = "implicit"
	SMTPNoTLS    = "none"

	defaultSMTPTimeout = 10 * time.Second
)

var errEmailHeader = errors.New("invalid email header")

// SMTPConfig holds instance-level SMTP relay configuration.
type SMTPConfig struct {
	Host    string
	Port    int
	User    string
	Pass    string
	From    string
	TLSMode string
}

// Configured reports whether instance SMTP has the required host and sender address.
func (c SMTPConfig) Configured() bool {
	return strings.TrimSpace(c.Host) != "" && strings.TrimSpace(c.From) != ""
}

// UserEmailFunc resolves the verified account email address for userID.
type UserEmailFunc func(ctx context.Context, userID string) (string, error)

// EmailOptions configures an EmailSender.
type EmailOptions struct {
	SMTP      SMTPConfig
	UserEmail UserEmailFunc
	TLSConfig *tls.Config
	Timeout   time.Duration
	Now       func() time.Time
}

// EmailSender delivers plain-text RFC 5322 alert emails through instance SMTP
// to the user's verified account email address only.
type EmailSender struct {
	store     *store.Store
	smtp      SMTPConfig
	userEmail UserEmailFunc
	tlsConfig *tls.Config
	timeout   time.Duration
	now       func() time.Time
}

// NewEmailSender builds an EmailSender backed by st.
func NewEmailSender(st *store.Store, opt EmailOptions) *EmailSender {
	timeout := opt.Timeout
	if timeout <= 0 {
		timeout = defaultSMTPTimeout
	}
	nowFn := opt.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &EmailSender{
		store:     st,
		smtp:      opt.SMTP,
		userEmail: opt.UserEmail,
		tlsConfig: opt.TLSConfig,
		timeout:   timeout,
		now:       nowFn,
	}
}

// Send delivers payload by email to the user's verified account address.
func (e *EmailSender) Send(ctx context.Context, userID, targetID string, payload Payload) error {
	if e == nil || e.store == nil || !e.smtp.Configured() {
		return &DeliveryError{Code: "smtp_unconfigured", Permanent: true}
	}
	ch, err := e.store.GetNotificationChannel(ctx, userID, targetID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return &DeliveryError{Code: "channel_not_found", Permanent: true}
		}
		return &DeliveryError{Code: "channel_load_failed", Permanent: false}
	}
	if ch.Kind != store.NotifyKindEmail {
		return &DeliveryError{Code: "invalid_channel_kind", Permanent: true}
	}

	toRaw, err := e.resolveUserEmail(ctx, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return &DeliveryError{Code: "user_not_found", Permanent: true}
		}
		return &DeliveryError{Code: "user_load_failed", Permanent: false}
	}
	fromAddr, err := cleanEmailAddress(e.smtp.From)
	if err != nil {
		return &DeliveryError{Code: "invalid_smtp_from", Permanent: true}
	}
	toAddr, err := cleanEmailAddress(toRaw)
	if err != nil {
		return &DeliveryError{Code: "invalid_recipient", Permanent: true}
	}

	title := strings.TrimSpace(payload.Title)
	if title == "" {
		title = "Notification"
	}
	subject := title
	if !strings.HasPrefix(strings.ToLower(subject), "castbot") {
		subject = "castbot: " + subject
	}
	msg, err := buildEmailMessage(fromAddr, toAddr, subject, formatAlertText(payload), e.now())
	if err != nil {
		return &DeliveryError{Code: "invalid_email_headers", Permanent: true}
	}

	return e.sendSMTP(ctx, fromAddr, toAddr, msg)
}

func (e *EmailSender) resolveUserEmail(ctx context.Context, userID string) (string, error) {
	if e.userEmail != nil {
		return e.userEmail(ctx, userID)
	}
	u, err := e.store.GetUser(ctx, userID)
	if err != nil {
		return "", err
	}
	return u.Email, nil
}

func cleanEmailAddress(raw string) (string, error) {
	if strings.ContainsAny(raw, "\r\n\x00") {
		return "", errEmailHeader
	}
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 254 {
		return "", errEmailHeader
	}
	parsed, err := mail.ParseAddress(raw)
	if err != nil || parsed == nil || parsed.Address == "" {
		return "", errEmailHeader
	}
	addr := strings.TrimSpace(parsed.Address)
	if strings.ContainsAny(addr, "\r\n\x00<> ") || !strings.Contains(addr, "@") {
		return "", errEmailHeader
	}
	return addr, nil
}

func buildEmailMessage(from, to, subject, body string, now time.Time) ([]byte, error) {
	if strings.ContainsAny(from, "\r\n\x00") ||
		strings.ContainsAny(to, "\r\n\x00") ||
		strings.ContainsAny(subject, "\r\n\x00") {
		return nil, errEmailHeader
	}
	if from == "" || to == "" {
		return nil, errEmailHeader
	}
	subject = strings.TrimSpace(subject)
	if subject == "" {
		subject = "castbot notification"
	}
	if len(subject) > 200 {
		subject = strings.TrimSpace(subject[:200])
	}
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.ReplaceAll(body, "\r", "\n")
	body = strings.ReplaceAll(body, "\x00", "")
	body = strings.ReplaceAll(body, "\n", "\r\n")

	var b strings.Builder
	b.WriteString("From: ")
	b.WriteString(from)
	b.WriteString("\r\n")
	b.WriteString("To: ")
	b.WriteString(to)
	b.WriteString("\r\n")
	b.WriteString("Subject: ")
	b.WriteString(subject)
	b.WriteString("\r\n")
	b.WriteString("Date: ")
	b.WriteString(now.UTC().Format(time.RFC1123Z))
	b.WriteString("\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
	b.WriteString("\r\n")
	b.WriteString(body)
	b.WriteString("\r\n")
	return []byte(b.String()), nil
}

func (e *EmailSender) sendSMTP(ctx context.Context, fromAddr, toAddr string, msg []byte) error {
	host := strings.TrimSpace(e.smtp.Host)
	if host == "" || strings.ContainsAny(host, " \t\r\n") {
		return &DeliveryError{Code: "smtp_unconfigured", Permanent: true}
	}
	port := e.smtp.Port
	if port <= 0 || port > 65535 {
		port = 587
	}
	tlsMode := strings.ToLower(strings.TrimSpace(e.smtp.TLSMode))
	if tlsMode == "" {
		tlsMode = SMTPStartTLS
	}
	switch tlsMode {
	case SMTPStartTLS, SMTPImplicit, SMTPNoTLS:
	default:
		return &DeliveryError{Code: "smtp_invalid_tls", Permanent: true}
	}

	deadline := time.Now().Add(e.timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	dialCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()

	addr := net.JoinHostPort(host, strconv.Itoa(port))
	dialer := &net.Dialer{Timeout: e.timeout}
	rawConn, err := dialer.DialContext(dialCtx, "tcp", addr)
	if err != nil {
		return classifySMTPConnError(err)
	}
	_ = rawConn.SetDeadline(deadline)

	tlsCfg := &tls.Config{
		ServerName: host,
		MinVersion: tls.VersionTLS12,
	}
	if e.tlsConfig != nil {
		tlsCfg = e.tlsConfig.Clone()
		if tlsCfg.ServerName == "" {
			tlsCfg.ServerName = host
		}
		if tlsCfg.MinVersion < tls.VersionTLS12 {
			tlsCfg.MinVersion = tls.VersionTLS12
		}
	}

	var client *smtp.Client
	switch tlsMode {
	case SMTPImplicit:
		tlsConn := tls.Client(rawConn, tlsCfg)
		if err := tlsConn.HandshakeContext(dialCtx); err != nil {
			_ = rawConn.Close()
			return classifySMTPConnError(err)
		}
		client, err = smtp.NewClient(tlsConn, host)
		if err != nil {
			_ = tlsConn.Close()
			return classifySMTPError(err)
		}
	case SMTPStartTLS:
		client, err = smtp.NewClient(rawConn, host)
		if err != nil {
			_ = rawConn.Close()
			return classifySMTPError(err)
		}
		if ok, _ := client.Extension("STARTTLS"); !ok {
			_ = client.Close()
			return &DeliveryError{Code: "smtp_starttls_unsupported", Permanent: true}
		}
		if err := client.StartTLS(tlsCfg); err != nil {
			_ = client.Close()
			return classifySMTPError(err)
		}
	case SMTPNoTLS:
		client, err = smtp.NewClient(rawConn, host)
		if err != nil {
			_ = rawConn.Close()
			return classifySMTPError(err)
		}
	}
	defer func() {
		_ = client.Close()
	}()

	if e.smtp.User != "" {
		auth := smtp.PlainAuth("", e.smtp.User, e.smtp.Pass, host)
		if err := client.Auth(auth); err != nil {
			return classifySMTPError(err)
		}
	}
	if err := client.Mail(fromAddr); err != nil {
		return classifySMTPError(err)
	}
	if err := client.Rcpt(toAddr); err != nil {
		return classifySMTPError(err)
	}
	wc, err := client.Data()
	if err != nil {
		return classifySMTPError(err)
	}
	if _, err := wc.Write(msg); err != nil {
		_ = wc.Close()
		return classifySMTPError(err)
	}
	if err := wc.Close(); err != nil {
		return classifySMTPError(err)
	}
	_ = client.Quit()
	return nil
}

func classifySMTPConnError(err error) *DeliveryError {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return &DeliveryError{Code: "timeout", Permanent: false}
	case errors.Is(err, context.Canceled):
		return &DeliveryError{Code: "cancelled", Permanent: false}
	default:
		return &DeliveryError{Code: "smtp_connect_failed", Permanent: false}
	}
}

func classifySMTPError(err error) *DeliveryError {
	if errors.Is(err, context.DeadlineExceeded) {
		return &DeliveryError{Code: "timeout", Permanent: false}
	}
	if errors.Is(err, context.Canceled) {
		return &DeliveryError{Code: "cancelled", Permanent: false}
	}
	var te *textproto.Error
	if errors.As(err, &te) {
		if te.Code >= 500 && te.Code < 600 {
			return &DeliveryError{Code: fmt.Sprintf("smtp_%d", te.Code), Permanent: true}
		}
		if te.Code >= 400 && te.Code < 500 {
			return &DeliveryError{Code: fmt.Sprintf("smtp_%d", te.Code), Permanent: false}
		}
	}
	return &DeliveryError{Code: "smtp_error", Permanent: false}
}
