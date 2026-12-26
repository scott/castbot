package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/notify"
	"github.com/scott/castbot/internal/store"
)

type notifyPage struct {
	Phone      string
	Notice     string
	Error      string
	Prefs      store.NotificationPrefs
	Push       []notifyPushView
	Slack      notifySlackView
	Telegram   notifyTelegramView
	Email      notifyEmailView
	TestBanner notifyTestBanner
}

type notifyPushView struct {
	ID       string
	Label    string
	Created  string
	Status   string
	Disabled bool
}

type notifySlackView struct {
	ID         string
	Configured bool
	Enabled    bool
	Mode       string
	ChannelID  string
	HasSecret  bool
	Connected  bool
	Status     string
}

type notifyTelegramView struct {
	ID         string
	Configured bool
	Enabled    bool
	ChatID     string
	Connected  bool
	Status     string
}

type notifyEmailView struct {
	ID             string
	Configured     bool
	Enabled        bool
	Address        string
	SMTPConfigured bool
	Status         string
}

type notifyTestBanner struct {
	Show    bool
	OK      bool
	Message string
}

func (s *Server) notificationsShow(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	view, err := s.buildNotifyPage(r.Context(), user)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	view.Notice = notifyNoticeText(r.URL.Query().Get("notice"))
	s.renderNotifications(w, r, user, view, http.StatusOK)
}

func (s *Server) notificationsSavePrefs(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	_, err := s.store.UpsertNotificationPrefs(r.Context(), user.ID, store.NotificationPrefs{
		OnApproval:       r.FormValue("on_approval") == "1",
		OnSecretRequest:  r.FormValue("on_secret_request") == "1",
		OnRoutineFailure: r.FormValue("on_routine_failure") == "1",
		OnRoutineSuccess: r.FormValue("on_routine_success") == "1",
	})
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	s.replyNotifications(w, r, user, "prefs")
}

func (s *Server) notificationsRemovePush(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.FormValue("id"))
	if id == "" {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	err := s.store.DeletePushSubscription(r.Context(), user.ID, id)
	if s.missing(w, err) {
		return
	}
	s.replyNotifications(w, r, user, "push-removed")
}

func (s *Server) notificationsSaveSlack(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	enabled := r.FormValue("enabled") == "1"
	mode := strings.ToLower(strings.TrimSpace(r.FormValue("mode")))
	if mode != "webhook" {
		mode = "connection"
	}
	channelID := strings.TrimSpace(r.FormValue("channel_id"))
	webhookURL := strings.TrimSpace(r.FormValue("webhook_url"))

	existing, found, err := s.findNotificationChannel(r.Context(), user.ID, store.NotifyKindSlack)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}

	var cfg notify.SlackConfig
	cfg.Mode = mode
	var secret string
	updateSecret := false

	switch mode {
	case "connection":
		if enabled || channelID != "" {
			validID, verr := notify.ValidateSlackChannelID(channelID)
			if verr != nil {
				s.renderNotificationsError(w, r, user, "Enter a valid Slack channel ID starting with C or G.", http.StatusBadRequest)
				return
			}
			cfg.ChannelID = validID
		}
		if found && existing.HasSecret {
			// Clear unused webhook secret when switching back to connection mode.
			updateSecret = true
			secret = ""
		}
	case "webhook":
		if webhookURL != "" {
			validURL, verr := notify.ValidateSlackWebhookURL(webhookURL)
			if verr != nil {
				s.renderNotificationsError(w, r, user, "Enter a valid Slack incoming webhook URL (https://hooks.slack.com/services/...).", http.StatusBadRequest)
				return
			}
			secret = validURL.String()
			updateSecret = true
		} else if enabled && (!found || !existing.HasSecret) {
			s.renderNotificationsError(w, r, user, "Paste a Slack incoming webhook URL to enable webhook alerts.", http.StatusBadRequest)
			return
		}
	}

	cfgBytes, err := json.Marshal(cfg)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	in := store.NotificationChannelInput{
		Kind:       store.NotifyKindSlack,
		Enabled:    enabled,
		ConfigJSON: string(cfgBytes),
		Secret:     secret,
	}
	if found {
		_, err = s.store.UpdateNotificationChannel(r.Context(), user.ID, existing.ID, in, updateSecret)
	} else {
		_, err = s.store.CreateNotificationChannel(r.Context(), user.ID, in)
	}
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	s.replyNotifications(w, r, user, "slack")
}

func (s *Server) notificationsSaveTelegram(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	enabled := r.FormValue("enabled") == "1"
	chatID := strings.TrimSpace(r.FormValue("chat_id"))
	var cfg notify.TelegramConfig
	if chatID != "" {
		validID, verr := notify.ValidateTelegramChatID(chatID)
		if verr != nil {
			s.renderNotificationsError(w, r, user, "Enter a numeric Telegram chat ID (use a leading minus for groups).", http.StatusBadRequest)
			return
		}
		cfg.ChatID = validID
	}
	cfgBytes, err := json.Marshal(cfg)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	existing, found, err := s.findNotificationChannel(r.Context(), user.ID, store.NotifyKindTelegram)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	in := store.NotificationChannelInput{
		Kind:       store.NotifyKindTelegram,
		Enabled:    enabled,
		ConfigJSON: string(cfgBytes),
	}
	if found {
		_, err = s.store.UpdateNotificationChannel(r.Context(), user.ID, existing.ID, in, false)
	} else {
		_, err = s.store.CreateNotificationChannel(r.Context(), user.ID, in)
	}
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	s.replyNotifications(w, r, user, "telegram")
}

func (s *Server) notificationsSaveEmail(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	enabled := r.FormValue("enabled") == "1"
	existing, found, err := s.findNotificationChannel(r.Context(), user.ID, store.NotifyKindEmail)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	in := store.NotificationChannelInput{
		Kind:       store.NotifyKindEmail,
		Enabled:    enabled,
		ConfigJSON: "{}",
	}
	if found {
		_, err = s.store.UpdateNotificationChannel(r.Context(), user.ID, existing.ID, in, false)
	} else {
		_, err = s.store.CreateNotificationChannel(r.Context(), user.ID, in)
	}
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	s.replyNotifications(w, r, user, "email")
}

func (s *Server) notificationsDeleteChannel(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		s.missing(w, store.ErrNotFound)
		return
	}
	err := s.store.DeleteNotificationChannel(r.Context(), user.ID, id)
	if s.missing(w, err) {
		return
	}
	s.replyNotifications(w, r, user, "removed")
}

func (s *Server) notificationsSendTest(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	kind, targetID, valid := notify.ParseChannelRef(r.FormValue("target"))
	if !valid {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	switch kind {
	case notify.ChannelWebPush:
		if _, err := s.store.GetPushSubscription(r.Context(), user.ID, targetID); s.missing(w, err) {
			return
		}
	case notify.ChannelSlack, notify.ChannelTelegram, notify.ChannelEmail:
		ch, err := s.store.GetNotificationChannel(r.Context(), user.ID, targetID)
		if s.missing(w, err) {
			return
		}
		if ch.Kind != kind {
			s.missing(w, store.ErrNotFound)
			return
		}
	default:
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	link := "/settings/notifications"
	if base := s.publicBase(); base != "" {
		link = base + link
	}
	payload := notify.Payload{
		Kind:      notify.KindApproval,
		EventID:   "test-" + strconv.FormatInt(s.store.Now().Unix(), 10),
		Title:     "Test notification from castbot",
		Body:      "Your notification channel is working.",
		URL:       link,
		CreatedAt: s.store.Now().UTC().Format(time.RFC3339),
	}
	testCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	sendErr := s.notify.SendDirect(testCtx, user.ID, kind, targetID, payload)
	cancel()

	banner := notifyTestBanner{Show: true, OK: true, Message: "Test notification sent."}
	if sendErr == nil {
		if kind == notify.ChannelWebPush {
			_ = s.store.MarkPushSubscriptionOK(r.Context(), user.ID, targetID)
		}
	} else {
		banner.OK = false
		banner.Message = notifyTestErrorText(sendErr)
	}

	if wantsFragment(r) && r.Header.Get("HX-Target") == "notify-test-result" {
		s.render(w, http.StatusOK, "notifyTestBannerHX", page{Notifications: notifyPage{TestBanner: banner}})
		return
	}
	if !wantsFragment(r) && banner.OK {
		http.Redirect(w, r, "/settings/notifications?notice=test-ok", http.StatusSeeOther)
		return
	}
	view, err := s.buildNotifyPage(r.Context(), user)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	view.TestBanner = banner
	s.renderNotifications(w, r, user, view, http.StatusOK)
}

func (s *Server) findNotificationChannel(ctx context.Context, userID, kind string) (store.NotificationChannel, bool, error) {
	channels, err := s.store.ListNotificationChannels(ctx, userID)
	if err != nil {
		return store.NotificationChannel{}, false, err
	}
	for _, ch := range channels {
		if ch.Kind == kind {
			return ch, true, nil
		}
	}
	return store.NotificationChannel{}, false, nil
}

func (s *Server) buildNotifyPage(ctx context.Context, user store.User) (notifyPage, error) {
	prefs, err := s.store.GetNotificationPrefs(ctx, user.ID)
	if err != nil {
		return notifyPage{}, err
	}
	subs, err := s.store.ListPushSubscriptions(ctx, user.ID)
	if err != nil {
		return notifyPage{}, err
	}
	channels, err := s.store.ListNotificationChannels(ctx, user.ID)
	if err != nil {
		return notifyPage{}, err
	}
	slackConnected, err := s.store.ConnectionSwitchedOn(ctx, user.ID, connect.Slack)
	if err != nil {
		return notifyPage{}, err
	}
	telegramConnected, err := s.store.ConnectionSwitchedOn(ctx, user.ID, connect.Telegram)
	if err != nil {
		return notifyPage{}, err
	}

	loc := userLocation(user.Timezone)
	pushViews := make([]notifyPushView, 0, len(subs))
	for _, sub := range subs {
		label := strings.TrimSpace(sub.Label)
		if label == "" {
			if sub.UserAgent != "" {
				label = deviceLabel(sub.UserAgent)
			} else {
				label = "Browser device"
			}
		}
		created := monthDay(sub.CreatedAt, loc)
		if created == "" {
			created = "Added"
		} else {
			created = "Added " + created
		}
		status := "Active"
		disabled := sub.DisabledAt != ""
		if disabled {
			status = "Disabled"
		} else if sub.LastOKAt != "" {
			if okLabel := clockStamp(sub.LastOKAt, loc); okLabel != "" {
				status = "Last sent " + okLabel
			}
		}
		pushViews = append(pushViews, notifyPushView{
			ID:       sub.ID,
			Label:    label,
			Created:  created,
			Status:   status,
			Disabled: disabled,
		})
	}

	slackView := notifySlackView{
		Mode:      "connection",
		Connected: slackConnected,
		Status:    "Not configured",
	}
	tgView := notifyTelegramView{
		Connected: telegramConnected,
		Status:    "Not configured",
	}
	smtpOK := s.smtpConfig().Configured()
	emailView := notifyEmailView{
		Address:        user.Email,
		SMTPConfigured: smtpOK,
		Status:         "Not configured",
	}
	if !smtpOK {
		emailView.Status = "SMTP not configured"
	}

	for _, ch := range channels {
		switch ch.Kind {
		case store.NotifyKindSlack:
			if slackView.Configured {
				continue
			}
			var cfg notify.SlackConfig
			_ = json.Unmarshal([]byte(ch.ConfigJSON), &cfg)
			mode := strings.ToLower(strings.TrimSpace(cfg.Mode))
			if mode != "webhook" {
				if mode == "" && ch.HasSecret {
					mode = "webhook"
				} else {
					mode = "connection"
				}
			}
			status := "Off"
			if ch.Enabled {
				status = "Enabled"
			}
			slackView = notifySlackView{
				ID:         ch.ID,
				Configured: true,
				Enabled:    ch.Enabled,
				Mode:       mode,
				ChannelID:  cfg.ChannelID,
				HasSecret:  ch.HasSecret,
				Connected:  slackConnected,
				Status:     status,
			}
		case store.NotifyKindTelegram:
			if tgView.Configured {
				continue
			}
			var cfg notify.TelegramConfig
			_ = json.Unmarshal([]byte(ch.ConfigJSON), &cfg)
			status := "Off"
			if ch.Enabled {
				status = "Enabled"
			}
			tgView = notifyTelegramView{
				ID:         ch.ID,
				Configured: true,
				Enabled:    ch.Enabled,
				ChatID:     cfg.ChatID,
				Connected:  telegramConnected,
				Status:     status,
			}
		case store.NotifyKindEmail:
			if emailView.Configured {
				continue
			}
			status := "Off"
			if ch.Enabled {
				if smtpOK {
					status = "Enabled"
				} else {
					status = "SMTP not configured"
				}
			}
			emailView = notifyEmailView{
				ID:             ch.ID,
				Configured:     true,
				Enabled:        ch.Enabled,
				Address:        user.Email,
				SMTPConfigured: smtpOK,
				Status:         status,
			}
		}
	}

	return notifyPage{
		Phone:    "Notifications",
		Prefs:    prefs,
		Push:     pushViews,
		Slack:    slackView,
		Telegram: tgView,
		Email:    emailView,
	}, nil
}

func (s *Server) replyNotifications(w http.ResponseWriter, r *http.Request, user store.User, noticeCode string) {
	if !wantsFragment(r) {
		target := "/settings/notifications"
		if noticeCode != "" {
			target += "?notice=" + noticeCode
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}
	view, err := s.buildNotifyPage(r.Context(), user)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	view.Notice = notifyNoticeText(noticeCode)
	w.Header().Set("HX-Push-Url", "/settings/notifications")
	s.renderNotifications(w, r, user, view, http.StatusOK)
}

func (s *Server) renderNotificationsError(w http.ResponseWriter, r *http.Request, user store.User, msg string, status int) {
	view, err := s.buildNotifyPage(r.Context(), user)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	view.Error = msg
	s.renderNotifications(w, r, user, view, status)
}

func (s *Server) renderNotifications(w http.ResponseWriter, r *http.Request, user store.User, view notifyPage, status int) {
	p, err := s.shellOrLite(r, user)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	p.Page = "notifications"
	p.Title = "Notifications"
	p.Notifications = view
	p.Notice = view.Notice
	if view.Error != "" {
		p.FormError = view.Error
	}
	s.writePage(w, r, status, "notificationsMainHX", p)
}

func notifyNoticeText(code string) string {
	switch code {
	case "prefs":
		return "Notification preferences saved."
	case "slack":
		return "Slack alert settings saved."
	case "telegram":
		return "Telegram alert settings saved."
	case "email":
		return "Email alert settings saved."
	case "removed":
		return "Notification channel removed."
	case "push-removed":
		return "Push device removed."
	case "test-ok":
		return "Test notification sent."
	default:
		return ""
	}
}

func notifyTestErrorText(err error) string {
	var de *notify.DeliveryError
	if !errors.As(err, &de) || de == nil {
		return "Test notification failed."
	}
	switch de.Code {
	case "smtp_unconfigured":
		return "Instance SMTP is not configured."
	case "slack_not_connected":
		return "Connect Slack in Settings, Connections first."
	case "telegram_not_connected":
		return "Connect Telegram in Settings, Connections first."
	case "invalid_channel":
		return "Enter a valid Slack channel ID starting with C or G."
	case "invalid_webhook_url":
		return "The saved Slack webhook URL is invalid."
	case "invalid_chat_id":
		return "Telegram chat ID is missing or invalid."
	case "gone":
		return "This browser push subscription expired. Re-enable push notifications on that device."
	case "timeout":
		return "Delivery timed out. Check network connectivity and try again."
	case "sender_unavailable":
		return "This notification channel is not available on this server."
	default:
		if de.Code != "" {
			return "Test notification failed (" + de.Code + ")."
		}
		return "Test notification failed."
	}
}
