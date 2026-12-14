package web

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/store"
)

type chatRoutesSection struct {
	Routes            []chatRouteView
	Agents            []chatRouteAgentOption
	SlackConnected    bool
	TelegramConnected bool
	PublicBaseHTTPS   bool
	PublicBase        string
	FlashSecret       string
	FlashURL          string
	FlashNote         string
}

type chatRouteAgentOption struct {
	ID   string
	Name string
}

type chatRouteView struct {
	ID               string
	Provider         string
	ProviderLabel    string
	AgentID          string
	AgentName        string
	ExternalScopeID  string
	AllowedSenders   string
	ReplyMode        string
	ReplyModeLabel   string
	ApprovalPolicy   string
	ApprovalLabel    string
	Enabled          bool
	Status           string
	WebhookURL       string
	HasSigningSecret bool
	HasWebhookSecret bool
	CanRegTelegram   bool
}

func (s *Server) chatRouteWebhookURL(provider, routeKey string) string {
	path := "/hooks/" + provider + "/" + routeKey
	base := s.publicBase()
	if base == "" {
		return path
	}
	return base + path
}

func (s *Server) chatRoutesSection(ctx context.Context, userID string) (chatRoutesSection, error) {
	routes, err := s.store.ListChatRoutes(ctx, userID)
	if err != nil {
		return chatRoutesSection{}, err
	}
	agents, err := s.store.ListAgents(ctx, userID)
	if err != nil {
		return chatRoutesSection{}, err
	}
	slackOn, err := s.store.ConnectionSwitchedOn(ctx, userID, connect.Slack)
	if err != nil {
		return chatRoutesSection{}, err
	}
	tgOn, err := s.store.ConnectionSwitchedOn(ctx, userID, connect.Telegram)
	if err != nil {
		return chatRoutesSection{}, err
	}
	base := s.publicBase()
	baseHTTPS := strings.HasPrefix(strings.ToLower(base), "https://")

	agentNames := make(map[string]string, len(agents))
	agentOpts := make([]chatRouteAgentOption, 0, len(agents))
	for _, ag := range agents {
		agentNames[ag.ID] = ag.Name
		agentOpts = append(agentOpts, chatRouteAgentOption{ID: ag.ID, Name: ag.Name})
	}

	views := make([]chatRouteView, 0, len(routes))
	for _, rt := range routes {
		agentName := agentNames[rt.AgentID]
		if agentName == "" {
			agentName = "Unknown agent"
		}
		provLabel := "Slack"
		if rt.Provider == store.ChatProviderTelegram {
			provLabel = "Telegram"
		}
		replyLabel := "Thread"
		if rt.ReplyMode == store.ChatReplyModeChannel {
			replyLabel = "Channel"
		}
		approvalLabel := "Wait (10 min)"
		if rt.ApprovalPolicy == store.ApprovalDeny {
			approvalLabel = "Deny immediately"
		}
		status := "Paused"
		if rt.Enabled {
			status = "Enabled"
		}
		views = append(views, chatRouteView{
			ID:               rt.ID,
			Provider:         rt.Provider,
			ProviderLabel:    provLabel,
			AgentID:          rt.AgentID,
			AgentName:        agentName,
			ExternalScopeID:  rt.ExternalScopeID,
			AllowedSenders:   strings.Join(rt.AllowedSenders, ", "),
			ReplyMode:        rt.ReplyMode,
			ReplyModeLabel:   replyLabel,
			ApprovalPolicy:   rt.ApprovalPolicy,
			ApprovalLabel:    approvalLabel,
			Enabled:          rt.Enabled,
			Status:           status,
			WebhookURL:       s.chatRouteWebhookURL(rt.Provider, rt.RouteKey),
			HasSigningSecret: rt.HasSigningSecret,
			HasWebhookSecret: rt.HasWebhookSecret,
			CanRegTelegram:   rt.Provider == store.ChatProviderTelegram && tgOn && baseHTTPS,
		})
	}

	return chatRoutesSection{
		Routes:            views,
		Agents:            agentOpts,
		SlackConnected:    slackOn,
		TelegramConnected: tgOn,
		PublicBaseHTTPS:   baseHTTPS,
		PublicBase:        base,
	}, nil
}

func (s *Server) renderConnectionsWithRoutes(w http.ResponseWriter, r *http.Request, user store.User, notice, errMsg string, flashURL, flashSecret, flashNote string, status int) {
	cards, err := s.connectionCards(r.Context(), user.ID)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	routes, err := s.chatRoutesSection(r.Context(), user.ID)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	routes.FlashURL = flashURL
	routes.FlashSecret = flashSecret
	routes.FlashNote = flashNote
	s.renderConnections(w, r, user, connPage{
		Phone:  "Connections",
		Cards:  cards,
		Routes: routes,
		Notice: notice,
		Error:  errMsg,
	}, status)
}

func (s *Server) replyChatRoutes(w http.ResponseWriter, r *http.Request, user store.User, noticeCode string) {
	if !wantsFragment(r) {
		target := "/settings/connections"
		if noticeCode != "" {
			target += "?notice=" + noticeCode
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}
	w.Header().Set("HX-Push-Url", "/settings/connections")
	s.renderConnectionsWithRoutes(w, r, user, connectionNotice(noticeCode), "", "", "", "", http.StatusOK)
}

func (s *Server) chatRouteCreate(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	provider := strings.ToLower(strings.TrimSpace(r.FormValue("provider")))
	if provider != store.ChatProviderSlack && provider != store.ChatProviderTelegram {
		s.renderConnectionsWithRoutes(w, r, user, "", "Choose Slack or Telegram as the inbound provider.", "", "", "", http.StatusBadRequest)
		return
	}
	agentID := strings.TrimSpace(r.FormValue("agent_id"))
	if agentID == "" {
		s.renderConnectionsWithRoutes(w, r, user, "", "Choose a target agent for this inbound route.", "", "", "", http.StatusBadRequest)
		return
	}
	scopeID := strings.TrimSpace(r.FormValue("external_scope_id"))
	senders := parseAllowedSendersInput(r.FormValue("allowed_senders"))
	replyMode := strings.ToLower(strings.TrimSpace(r.FormValue("reply_mode")))
	if replyMode == "" {
		replyMode = store.ChatReplyModeThread
	}
	approvalPolicy := strings.ToLower(strings.TrimSpace(r.FormValue("approval_policy")))
	if approvalPolicy == "" {
		approvalPolicy = store.ApprovalWait
	}

	in := store.ChatRouteInput{
		Provider:        provider,
		AgentID:         agentID,
		ExternalScopeID: scopeID,
		AllowedSenders:  senders,
		ReplyMode:       replyMode,
		ApprovalPolicy:  approvalPolicy,
		Transport:       store.ChatTransportWebhook,
		Enabled:         true,
	}

	var generatedSecret string
	if provider == store.ChatProviderSlack {
		secret := strings.TrimSpace(r.FormValue("signing_secret"))
		if secret == "" {
			s.renderConnectionsWithRoutes(w, r, user, "", "Enter your Slack app signing secret to create a Slack inbound route.", "", "", "", http.StatusBadRequest)
			return
		}
		in.SigningSecret = secret
	} else {
		secret, err := newTelegramWebhookSecret()
		if err != nil {
			http.Error(w, "Error", http.StatusInternalServerError)
			return
		}
		generatedSecret = secret
		in.WebhookSecret = secret
	}

	created, err := s.store.CreateChatRoute(r.Context(), user.ID, in)
	if errors.Is(err, store.ErrNotFound) {
		s.renderConnectionsWithRoutes(w, r, user, "", "Selected target agent was not found.", "", "", "", http.StatusBadRequest)
		return
	}
	if errors.Is(err, store.ErrInvalid) {
		s.renderConnectionsWithRoutes(w, r, user, "", "Check the inbound route fields and try again.", "", "", "", http.StatusBadRequest)
		return
	}
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}

	if provider == store.ChatProviderTelegram {
		webhookURL := s.chatRouteWebhookURL(created.Provider, created.RouteKey)
		if wantsFragment(r) {
			w.Header().Set("HX-Push-Url", "/settings/connections")
		}
		s.renderConnectionsWithRoutes(
			w, r, user,
			connectionNotice("route-created"),
			"",
			webhookURL,
			generatedSecret,
			"Copy this Telegram webhook secret token now. It is shown once. You can also click Register webhook below if Telegram is connected and your public URL uses HTTPS.",
			http.StatusOK,
		)
		return
	}
	s.replyChatRoutes(w, r, user, "route-created")
}

func (s *Server) chatRouteToggle(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	route, err := s.store.GetChatRoute(r.Context(), user.ID, id)
	if s.missing(w, err) {
		return
	}
	_, err = s.store.UpdateChatRoute(r.Context(), user.ID, route.ID, store.ChatRouteInput{
		Provider:        route.Provider,
		AgentID:         route.AgentID,
		ExternalScopeID: route.ExternalScopeID,
		AllowedSenders:  route.AllowedSenders,
		ReplyMode:       route.ReplyMode,
		ApprovalPolicy:  route.ApprovalPolicy,
		Transport:       route.Transport,
		Enabled:         !route.Enabled,
	})
	if s.missing(w, err) {
		return
	}
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	s.replyChatRoutes(w, r, user, "route-toggled")
}

func (s *Server) chatRouteUpdate(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	route, err := s.store.GetChatRoute(r.Context(), user.ID, id)
	if s.missing(w, err) {
		return
	}
	agentID := strings.TrimSpace(r.FormValue("agent_id"))
	if agentID == "" {
		agentID = route.AgentID
	}
	scopeID := strings.TrimSpace(r.FormValue("external_scope_id"))
	senders := parseAllowedSendersInput(r.FormValue("allowed_senders"))
	replyMode := strings.ToLower(strings.TrimSpace(r.FormValue("reply_mode")))
	if replyMode == "" {
		replyMode = route.ReplyMode
	}
	approvalPolicy := strings.ToLower(strings.TrimSpace(r.FormValue("approval_policy")))
	if approvalPolicy == "" {
		approvalPolicy = route.ApprovalPolicy
	}
	in := store.ChatRouteInput{
		Provider:        route.Provider,
		AgentID:         agentID,
		ExternalScopeID: scopeID,
		AllowedSenders:  senders,
		ReplyMode:       replyMode,
		ApprovalPolicy:  approvalPolicy,
		Transport:       route.Transport,
		Enabled:         route.Enabled,
	}
	if route.Provider == store.ChatProviderSlack {
		if rotated := strings.TrimSpace(r.FormValue("signing_secret")); rotated != "" {
			in.SigningSecret = rotated
		}
	}
	_, err = s.store.UpdateChatRoute(r.Context(), user.ID, route.ID, in)
	if errors.Is(err, store.ErrNotFound) {
		s.renderConnectionsWithRoutes(w, r, user, "", "Selected target agent was not found.", "", "", "", http.StatusBadRequest)
		return
	}
	if errors.Is(err, store.ErrInvalid) {
		s.renderConnectionsWithRoutes(w, r, user, "", "Check the inbound route fields and try again.", "", "", "", http.StatusBadRequest)
		return
	}
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	s.replyChatRoutes(w, r, user, "route-updated")
}

func (s *Server) chatRouteDelete(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if err := s.store.DeleteChatRoute(r.Context(), user.ID, id); s.missing(w, err) {
		return
	}
	s.replyChatRoutes(w, r, user, "route-deleted")
}

func (s *Server) chatRouteTelegramWebhook(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	route, err := s.store.GetChatRoute(r.Context(), user.ID, id)
	if s.missing(w, err) {
		return
	}
	if route.Provider != store.ChatProviderTelegram {
		s.renderConnectionsWithRoutes(w, r, user, "", "Webhook registration is available only for Telegram routes.", "", "", "", http.StatusBadRequest)
		return
	}
	tgOn, err := s.store.ConnectionSwitchedOn(r.Context(), user.ID, connect.Telegram)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	if !tgOn {
		s.renderConnectionsWithRoutes(w, r, user, "", "Connect Telegram in Connections before registering a webhook.", "", "", "", http.StatusBadRequest)
		return
	}
	rawVault, err := s.store.ConnectionValue(r.Context(), user.ID, connect.Telegram)
	if err != nil {
		s.renderConnectionsWithRoutes(w, r, user, "", "Telegram bot token is missing. Save your Telegram connection first.", "", "", "", http.StatusBadRequest)
		return
	}
	botToken, _, okVault := connect.SplitVault(rawVault)
	botToken = strings.TrimSpace(botToken)
	if !okVault || botToken == "" {
		s.renderConnectionsWithRoutes(w, r, user, "", "Telegram bot token is invalid. Re-save your Telegram connection.", "", "", "", http.StatusBadRequest)
		return
	}

	action := strings.ToLower(strings.TrimSpace(r.FormValue("action")))
	if action == "" {
		action = "register"
	}
	apiBase, customBase := s.telegramAPIBaseURL()
	callCtx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()

	switch action {
	case "register":
		base := s.publicBase()
		if !strings.HasPrefix(strings.ToLower(base), "https://") {
			s.renderConnectionsWithRoutes(w, r, user, "", "Telegram requires an HTTPS public URL (CASTBOT_PUBLIC_URL) to register a webhook.", "", "", "", http.StatusBadRequest)
			return
		}
		secretToken, serr := newTelegramWebhookSecret()
		if serr != nil {
			http.Error(w, "Error", http.StatusInternalServerError)
			return
		}
		webhookURL := s.chatRouteWebhookURL(route.Provider, route.RouteKey)
		var callErr error
		if customBase {
			callErr = connect.TelegramSetWebhookAt(callCtx, apiBase, botToken, webhookURL, secretToken, nil)
		} else {
			callErr = connect.TelegramSetWebhook(callCtx, botToken, webhookURL, secretToken, s.dial())
		}
		if callErr != nil {
			s.renderConnectionsWithRoutes(w, r, user, "", "Could not register Telegram webhook: "+connect.Redact(botToken, connect.Redact(secretToken, callErr.Error())), "", "", "", http.StatusBadGateway)
			return
		}
		if _, uerr := s.store.UpdateChatRoute(r.Context(), user.ID, route.ID, store.ChatRouteInput{
			Provider:        route.Provider,
			AgentID:         route.AgentID,
			ExternalScopeID: route.ExternalScopeID,
			AllowedSenders:  route.AllowedSenders,
			ReplyMode:       route.ReplyMode,
			ApprovalPolicy:  route.ApprovalPolicy,
			Transport:       route.Transport,
			Enabled:         route.Enabled,
			WebhookSecret:   secretToken,
		}); uerr != nil {
			http.Error(w, "Error", http.StatusInternalServerError)
			return
		}
		s.replyChatRoutes(w, r, user, "tg-webhook-set")

	case "remove":
		var callErr error
		if customBase {
			callErr = connect.TelegramDeleteWebhookAt(callCtx, apiBase, botToken, nil)
		} else {
			callErr = connect.TelegramDeleteWebhook(callCtx, botToken, s.dial())
		}
		if callErr != nil {
			s.renderConnectionsWithRoutes(w, r, user, "", "Could not remove Telegram webhook: "+connect.Redact(botToken, callErr.Error()), "", "", "", http.StatusBadGateway)
			return
		}
		s.replyChatRoutes(w, r, user, "tg-webhook-removed")

	default:
		s.renderConnectionsWithRoutes(w, r, user, "", "Unsupported Telegram webhook action.", "", "", "", http.StatusBadRequest)
	}
}

func parseAllowedSendersInput(raw string) []string {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r' || r == ';'
	})
	var out []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func newTelegramWebhookSecret() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}
