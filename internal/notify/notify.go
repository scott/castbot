// Package notify dispatches durable, user-scoped notifications across
// registered delivery channels with bounded concurrency and retries.
package notify

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/scott/castbot/internal/store"
)

// EventKind identifies the type of castbot event that triggered a notification.
type EventKind string

const (
	KindApproval        EventKind = "approval"
	KindConnectApproval EventKind = "connect_approval"
	KindSecretRequest   EventKind = "secret_request"
	KindSecretDelete    EventKind = "secret_delete"
	KindRoutineFailed   EventKind = "routine_failed"
	KindRoutineExpired  EventKind = "routine_expired"
	KindRoutineDone     EventKind = "routine_done"
)

// Channel kinds accepted by RegisterSender.
const (
	ChannelWebPush  = "webpush"
	ChannelSlack    = "slack"
	ChannelTelegram = "telegram"
	ChannelEmail    = "email"
)

const (
	defaultConcurrency    = 4
	defaultAttemptTimeout = 10 * time.Second
	defaultPollInterval   = 5 * time.Second
	defaultBaseBackoff    = 15 * time.Second
	defaultMaxAttempts    = 3
	defaultLease          = 30 * time.Second
)

// Event is an internal notification request emitted by web handlers or hooks.
type Event struct {
	UserID       string
	Kind         EventKind
	EventID      string
	AgentID      string
	AgentName    string
	Title        string
	Body         string
	DeepLink     string
	CreatedAt    string
	SpoofWarning string
	ApproveToken string
	DenyToken    string
}

// Payload is the scrubbed, secret-free notification payload persisted in the
// delivery queue and handed to registered channel senders.
type Payload struct {
	Kind         EventKind `json:"kind"`
	EventID      string    `json:"event_id"`
	AgentID      string    `json:"agent_id,omitempty"`
	AgentName    string    `json:"agent_name,omitempty"`
	Title        string    `json:"title"`
	Body         string    `json:"body"`
	URL          string    `json:"url"`
	CreatedAt    string    `json:"created_at,omitempty"`
	SpoofWarning string    `json:"spoof_warning,omitempty"`
	ApproveToken string    `json:"approve_token,omitempty"`
	DenyToken    string    `json:"deny_token,omitempty"`
}

// DeliveryError lets a Sender classify permanent failures and dead push
// subscriptions without leaking secrets in error strings.
type DeliveryError struct {
	Code      string
	Permanent bool
	Disable   bool
	Err       error
}

func (e *DeliveryError) Error() string {
	if e == nil {
		return ""
	}
	if e.Code != "" {
		return e.Code
	}
	return "delivery_failed"
}

func (e *DeliveryError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// Sender delivers one scrubbed payload to a single channel or subscription target.
type Sender interface {
	Send(ctx context.Context, userID, targetID string, payload Payload) error
}

// SenderFunc adapts a plain function to the Sender interface.
type SenderFunc func(ctx context.Context, userID, targetID string, payload Payload) error

func (f SenderFunc) Send(ctx context.Context, userID, targetID string, payload Payload) error {
	return f(ctx, userID, targetID, payload)
}

// ActionableFunc checks whether an approval or secret request is still pending
// before sending a queued or retried delivery.
type ActionableFunc func(ctx context.Context, userID string, kind EventKind, eventID string) (bool, error)

// Options configures a Dispatcher. Zero values use safe production defaults.
type Options struct {
	PublicURL       func() string
	StillActionable ActionableFunc
	Concurrency     int
	AttemptTimeout  time.Duration
	PollInterval    time.Duration
	BaseBackoff     time.Duration
	MaxAttempts     int
	Lease           time.Duration
	Logger          *slog.Logger
}

// Dispatcher enqueues idempotent notification deliveries and drives background
// delivery workers with bounded concurrency and exponential backoff.
type Dispatcher struct {
	store           *store.Store
	publicURL       func() string
	stillActionable ActionableFunc
	concurrency     int
	attemptTimeout  time.Duration
	pollInterval    time.Duration
	baseBackoff     time.Duration
	maxAttempts     int
	lease           time.Duration
	logger          *slog.Logger

	sendersMu sync.RWMutex
	senders   map[string]Sender

	wake     chan struct{}
	slotFree chan struct{}

	runMu   sync.Mutex
	running bool
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

// New constructs a Dispatcher backed by st. Call Start to run the background worker.
func New(st *store.Store, opt Options) *Dispatcher {
	conc := opt.Concurrency
	if conc <= 0 {
		conc = defaultConcurrency
	}
	timeout := opt.AttemptTimeout
	if timeout <= 0 {
		timeout = defaultAttemptTimeout
	}
	poll := opt.PollInterval
	if poll <= 0 {
		poll = defaultPollInterval
	}
	backoff := opt.BaseBackoff
	if backoff <= 0 {
		backoff = defaultBaseBackoff
	}
	maxAtt := opt.MaxAttempts
	if maxAtt <= 0 {
		maxAtt = defaultMaxAttempts
	}
	lease := opt.Lease
	if lease <= 0 {
		lease = defaultLease
		if timeout >= lease {
			lease = timeout + 10*time.Second
		}
	}
	return &Dispatcher{
		store:           st,
		publicURL:       opt.PublicURL,
		stillActionable: opt.StillActionable,
		concurrency:     conc,
		attemptTimeout:  timeout,
		pollInterval:    poll,
		baseBackoff:     backoff,
		maxAttempts:     maxAtt,
		lease:           lease,
		logger:          opt.Logger,
		senders:         map[string]Sender{},
		wake:            make(chan struct{}, 1),
		slotFree:        make(chan struct{}, 1),
	}
}

// RegisterSender registers or replaces the Sender for a channel kind
// (webpush, slack, telegram, email). Passing nil removes the sender.
func (d *Dispatcher) RegisterSender(kind string, sender Sender) {
	kind = strings.ToLower(strings.TrimSpace(kind))
	if kind == "" {
		return
	}
	d.sendersMu.Lock()
	if sender == nil {
		delete(d.senders, kind)
	} else {
		d.senders[kind] = sender
	}
	d.sendersMu.Unlock()
}

func (d *Dispatcher) sender(kind string) (Sender, bool) {
	d.sendersMu.RLock()
	s, ok := d.senders[kind]
	d.sendersMu.RUnlock()
	return s, ok
}

// SendDirect invokes the currently registered Sender for chKind synchronously.
// Callers must verify user ownership of targetID before calling SendDirect.
func (d *Dispatcher) SendDirect(ctx context.Context, userID, chKind, targetID string, payload Payload) error {
	if d == nil {
		return &DeliveryError{Code: "dispatcher_unavailable", Permanent: true}
	}
	chKind = strings.ToLower(strings.TrimSpace(chKind))
	sender, ok := d.sender(chKind)
	if !ok {
		return &DeliveryError{Code: "sender_unavailable", Permanent: true}
	}
	return sender.Send(ctx, userID, targetID, payload)
}

// Start launches the background worker loop. Calling Start while already
// running is a no-op.
func (d *Dispatcher) Start(ctx context.Context) {
	d.runMu.Lock()
	if d.running {
		d.runMu.Unlock()
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	wctx, cancel := context.WithCancel(ctx)
	d.cancel = cancel
	d.running = true
	d.wg.Add(1)
	d.runMu.Unlock()

	go d.loop(wctx)
}

// Stop cancels the background worker and waits for in-flight deliveries to exit.
// Calling Stop multiple times or before Start is safe.
func (d *Dispatcher) Stop() {
	d.runMu.Lock()
	if !d.running {
		d.runMu.Unlock()
		return
	}
	cancel := d.cancel
	d.cancel = nil
	d.running = false
	d.runMu.Unlock()

	if cancel != nil {
		cancel()
	}
	d.wg.Wait()
}

// Emit checks user preferences, enumerates enabled notification channels and
// active push subscriptions, enqueues idempotent delivery rows with a scrubbed
// payload, and signals the background worker without blocking on delivery I/O.
func (d *Dispatcher) Emit(ctx context.Context, ev Event) error {
	if d == nil || d.store == nil {
		return nil
	}
	ev.UserID = strings.TrimSpace(ev.UserID)
	ev.EventID = strings.TrimSpace(ev.EventID)
	if ev.UserID == "" || ev.Kind == "" || ev.EventID == "" {
		return nil
	}
	prefs, err := d.store.GetNotificationPrefs(ctx, ev.UserID)
	if err != nil {
		return err
	}
	if !prefAllows(prefs, ev.Kind) {
		return nil
	}
	channels, err := d.store.ListEnabledNotificationChannels(ctx, ev.UserID)
	if err != nil {
		return err
	}
	subs, err := d.store.ListActivePushSubscriptions(ctx, ev.UserID)
	if err != nil {
		return err
	}
	if len(channels) == 0 && len(subs) == 0 {
		return nil
	}
	payload := d.buildPayload(ev)
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	payloadJSON := string(raw)

	enqueued := false
	for _, ch := range channels {
		_, inserted, err := d.store.EnqueueNotificationDelivery(ctx, store.EnqueueDeliveryInput{
			UserID:      ev.UserID,
			EventKind:   string(ev.Kind),
			EventID:     ev.EventID,
			ChannelRef:  ch.Kind + ":" + ch.ID,
			PayloadJSON: payloadJSON,
		})
		if err != nil {
			return err
		}
		if inserted {
			enqueued = true
		}
	}
	for _, sub := range subs {
		_, inserted, err := d.store.EnqueueNotificationDelivery(ctx, store.EnqueueDeliveryInput{
			UserID:      ev.UserID,
			EventKind:   string(ev.Kind),
			EventID:     ev.EventID,
			ChannelRef:  ChannelWebPush + ":" + sub.ID,
			PayloadJSON: payloadJSON,
		})
		if err != nil {
			return err
		}
		if inserted {
			enqueued = true
		}
	}
	if enqueued {
		d.signal()
	}
	return nil
}

// Cancel marks any pending deliveries for the given user event as cancelled.
func (d *Dispatcher) Cancel(ctx context.Context, userID string, kind EventKind, eventID string) error {
	if d == nil || d.store == nil || userID == "" || kind == "" || eventID == "" {
		return nil
	}
	_, err := d.store.CancelPendingNotificationDeliveries(ctx, userID, string(kind), eventID)
	return err
}

func (d *Dispatcher) signal() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

func (d *Dispatcher) notifySlotFree() {
	select {
	case d.slotFree <- struct{}{}:
	default:
	}
}

func (d *Dispatcher) loop(ctx context.Context) {
	defer d.wg.Done()
	sem := make(chan struct{}, d.concurrency)
	tick := time.NewTicker(d.pollInterval)
	defer tick.Stop()

	d.drainDue(ctx, sem)
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.wake:
			d.drainDue(ctx, sem)
		case <-tick.C:
			d.drainDue(ctx, sem)
		}
	}
}

func (d *Dispatcher) drainDue(ctx context.Context, sem chan struct{}) {
	for {
		if ctx.Err() != nil {
			return
		}
		avail := cap(sem) - len(sem)
		if avail <= 0 {
			select {
			case <-ctx.Done():
				return
			case <-d.slotFree:
				continue
			}
		}
		rows, err := d.store.ClaimDueNotificationDeliveries(ctx, avail, d.lease)
		if err != nil || len(rows) == 0 {
			return
		}
		for _, row := range rows {
			select {
			case <-ctx.Done():
				return
			case sem <- struct{}{}:
			}
			d.wg.Add(1)
			go func(del store.NotificationDelivery) {
				defer func() {
					<-sem
					d.notifySlotFree()
					d.wg.Done()
				}()
				d.deliverOne(ctx, del)
			}(row)
		}
		if len(rows) < avail {
			return
		}
	}
}

func (d *Dispatcher) deliverOne(ctx context.Context, del store.NotificationDelivery) {
	if ctx.Err() != nil {
		return
	}
	kind := EventKind(del.EventKind)
	if IsActionableKind(kind) && d.stillActionable != nil {
		checkCtx, checkCancel := context.WithTimeout(ctx, 3*time.Second)
		ok, err := d.stillActionable(checkCtx, del.UserID, kind, del.EventID)
		checkCancel()
		if err == nil && !ok {
			_ = d.store.MarkNotificationDeliveryCancelled(ctx, del.UserID, del.ID, "resolved")
			return
		}
	}
	chKind, targetID, ok := ParseChannelRef(del.ChannelRef)
	if !ok {
		d.auditFailure(ctx, del, "", "", "invalid_channel_ref")
		_ = d.store.MarkNotificationDeliveryFailed(ctx, del.UserID, del.ID, "invalid_channel_ref")
		return
	}
	sender, ok := d.sender(chKind)
	if !ok {
		d.auditFailure(ctx, del, chKind, targetID, "sender_unavailable")
		_ = d.store.MarkNotificationDeliveryFailed(ctx, del.UserID, del.ID, "sender_unavailable")
		return
	}
	var payload Payload
	if err := json.Unmarshal([]byte(del.PayloadJSON), &payload); err != nil {
		d.auditFailure(ctx, del, chKind, targetID, "invalid_payload")
		_ = d.store.MarkNotificationDeliveryFailed(ctx, del.UserID, del.ID, "invalid_payload")
		return
	}

	attemptCtx, cancel := context.WithTimeout(ctx, d.attemptTimeout)
	sendErr := sender.Send(attemptCtx, del.UserID, targetID, payload)
	cancel()

	if sendErr == nil {
		_ = d.store.MarkNotificationDeliverySent(ctx, del.UserID, del.ID)
		if chKind == ChannelWebPush {
			_ = d.store.MarkPushSubscriptionOK(ctx, del.UserID, targetID)
		}
		return
	}

	// If parent context was cancelled during shutdown, leave row pending for next startup.
	if ctx.Err() != nil {
		return
	}

	code, permanent, disable := classifyError(sendErr)
	if chKind == ChannelWebPush {
		_, _ = d.store.RecordPushSubscriptionFailure(ctx, del.UserID, targetID, disable)
		if disable {
			_ = d.store.RecordNotifyAudit(ctx, del.UserID, "notify.subscription_disabled", "push_subscription:"+targetID, map[string]string{
				"channel_kind": chKind,
				"target_id":    targetID,
				"event_kind":   del.EventKind,
				"error_code":   code,
			})
		}
	}
	if permanent || del.Attempts >= d.maxAttempts {
		d.auditFailure(ctx, del, chKind, targetID, code)
		_ = d.store.MarkNotificationDeliveryFailed(ctx, del.UserID, del.ID, code)
		return
	}
	delay := d.backoffFor(del.Attempts)
	nextAt := d.store.Now().Add(delay)
	_ = d.store.MarkNotificationDeliveryRetry(ctx, del.UserID, del.ID, nextAt, code)
}

func (d *Dispatcher) backoffFor(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	delay := d.baseBackoff
	for i := 1; i < attempts; i++ {
		delay *= 4
	}
	return delay
}

func (d *Dispatcher) auditFailure(ctx context.Context, del store.NotificationDelivery, chKind, targetID, code string) {
	if ctx.Err() != nil {
		return
	}
	target := "notification_delivery:" + del.ID
	if chKind != "" && targetID != "" {
		target = chKind + ":" + targetID
	}
	_ = d.store.RecordNotifyAudit(ctx, del.UserID, "notify.delivery_failed", target, map[string]string{
		"delivery_id":  del.ID,
		"channel_kind": chKind,
		"target_id":    targetID,
		"event_kind":   del.EventKind,
		"event_id":     del.EventID,
		"attempts":     strconv.Itoa(del.Attempts),
		"error_code":   code,
	})
}

func (d *Dispatcher) buildPayload(ev Event) Payload {
	link := strings.TrimSpace(ev.DeepLink)
	if strings.HasPrefix(link, "/") && d.publicURL != nil {
		if base := strings.TrimRight(strings.TrimSpace(d.publicURL()), "/"); base != "" {
			link = base + link
		}
	}
	if len(link) > 512 {
		link = link[:512]
	}
	return Payload{
		Kind:         ev.Kind,
		EventID:      ev.EventID,
		AgentID:      ev.AgentID,
		AgentName:    scrubText(ev.AgentName, 80),
		Title:        scrubText(ev.Title, 160),
		Body:         scrubText(ev.Body, 400),
		URL:          link,
		CreatedAt:    ev.CreatedAt,
		SpoofWarning: scrubText(ev.SpoofWarning, 240),
		ApproveToken: strings.TrimSpace(ev.ApproveToken),
		DenyToken:    strings.TrimSpace(ev.DenyToken),
	}
}

// ParseChannelRef splits a channel reference ("kind:id") into its kind and target id.
func ParseChannelRef(ref string) (kind, id string, ok bool) {
	k, v, found := strings.Cut(strings.TrimSpace(ref), ":")
	if !found || k == "" || v == "" {
		return "", "", false
	}
	return strings.ToLower(k), v, true
}

// IsActionableKind reports whether the event represents a pending user decision
// whose retry should be cancelled once resolved or expired.
func IsActionableKind(kind EventKind) bool {
	switch kind {
	case KindApproval, KindConnectApproval, KindSecretRequest, KindSecretDelete:
		return true
	default:
		return false
	}
}

func prefAllows(prefs store.NotificationPrefs, kind EventKind) bool {
	switch kind {
	case KindApproval, KindConnectApproval:
		return prefs.OnApproval
	case KindSecretRequest, KindSecretDelete:
		return prefs.OnSecretRequest
	case KindRoutineFailed, KindRoutineExpired:
		return prefs.OnRoutineFailure
	case KindRoutineDone:
		return prefs.OnRoutineSuccess
	default:
		return false
	}
}

func classifyError(err error) (code string, permanent, disable bool) {
	var de *DeliveryError
	if errors.As(err, &de) {
		c := scrubText(de.Code, 80)
		if c == "" {
			c = "delivery_failed"
		}
		return c, de.Permanent, de.Disable
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout", false, false
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled", false, false
	}
	return "delivery_failed", false, false
}

var (
	bearerPattern = regexp.MustCompile(`(?i)\b(bearer|basic|token)\s+[a-z0-9._\-+/=]{8,}`)
	tokenPattern  = regexp.MustCompile(`(?i)(github_pat_|ghp_|gho_|dop_v1_|xoxb-|xoxp-|sk-[a-z0-9_-]{8,})[a-z0-9._\-]*`)
	longOpaque    = regexp.MustCompile(`\b[A-Za-z0-9_\-]{36,}\b`)
)

// scrubText cleans control characters, redacts secret-shaped substrings, and clips length.
func scrubText(s string, maxLen int) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\t", " ")
	s = bearerPattern.ReplaceAllString(s, "[redacted]")
	s = tokenPattern.ReplaceAllString(s, "[redacted]")
	s = longOpaque.ReplaceAllString(s, "[redacted]")
	s = strings.Join(strings.Fields(s), " ")
	if maxLen > 0 && len(s) > maxLen {
		s = strings.TrimSpace(s[:maxLen])
	}
	return s
}
