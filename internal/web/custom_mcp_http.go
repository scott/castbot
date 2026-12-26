package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/scott/castbot/internal/castcfg"
	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/store"
)

type customMCPCard struct {
	Slug, Title, Endpoint, Status, Action, Href string
	ToolCount                                   int
	On                                          bool
}

type customMCPDetail struct {
	Slug, Title, Endpoint, AuthMode, HeaderName, DefaultLevel, TokenMask, LastChecked string
	On, HasSecret, NeedsSecret, EditToken                                             bool
	Tools                                                                             []connTool
}

func (s *Server) customMCPCards(ctx context.Context, userID string) ([]customMCPCard, error) {
	rows, err := s.store.ListCustomMCPServers(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]customMCPCard, 0, len(rows))
	for _, row := range rows {
		status, action := "Not connected", "Configure"
		if row.Connected {
			status = "Connected"
		}
		out = append(out, customMCPCard{
			Slug:      row.Slug,
			Title:     row.Title,
			Endpoint:  row.EndpointURL,
			Status:    status,
			Action:    action,
			Href:      "/settings/connections/custom/" + url.PathEscape(row.Slug),
			ToolCount: len(row.Tools),
			On:        row.Connected,
		})
	}
	return out, nil
}

func (s *Server) customMCPDetailView(ctx context.Context, userID string, srv store.CustomMCPServer, levels map[string]string) (customMCPDetail, error) {
	has, err := s.store.HasCustomMCPSecret(ctx, userID, srv.Slug)
	if err != nil {
		return customMCPDetail{}, err
	}
	mask := ""
	if has {
		if raw, verr := s.store.CustomMCPSecretValue(ctx, userID, srv.Slug); verr == nil {
			mask = tokenMask(raw)
		}
	}
	if levels == nil {
		levels, err = s.store.CustomMCPLevels(ctx, userID, srv.Slug)
		if err != nil {
			return customMCPDetail{}, err
		}
	}
	var tools []connTool
	for _, t := range srv.Tools {
		lv := srv.DefaultLevel
		if lv == "" {
			lv = "ask"
		}
		if cur := levels[t.Name]; cur != "" {
			if norm, ok := castcfg.NormalizeLevel(cur); ok {
				lv = norm
			}
		}
		title := t.Title
		if title == "" {
			title = t.Name
		}
		tools = append(tools, connTool{Name: t.Name, Title: title, Level: lv})
	}
	return customMCPDetail{
		Slug:         srv.Slug,
		Title:        srv.Title,
		Endpoint:     srv.EndpointURL,
		AuthMode:     srv.AuthMode,
		HeaderName:   srv.HeaderName,
		DefaultLevel: srv.DefaultLevel,
		TokenMask:    mask,
		LastChecked:  srv.LastCheckedAt,
		On:           srv.Connected,
		HasSecret:    has,
		NeedsSecret:  srv.AuthMode != connect.AuthNone,
		Tools:        tools,
	}, nil
}

func (s *Server) customMCPCreate(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Error", http.StatusBadRequest)
		return
	}
	title := strings.TrimSpace(r.FormValue("title"))
	slug := normalizeCustomSlug(r.FormValue("slug"), title)
	endpoint := strings.TrimSpace(r.FormValue("endpoint_url"))
	authMode := strings.ToLower(strings.TrimSpace(r.FormValue("auth_mode")))
	if authMode == "" {
		authMode = connect.AuthNone
	}
	headerName := strings.TrimSpace(r.FormValue("header_name"))
	defaultLevel := strings.ToLower(strings.TrimSpace(r.FormValue("default_level")))
	if defaultLevel == "" {
		defaultLevel = "ask"
	}
	token := trimSecretInput(r.FormValue("token"))
	if token != "" && !secretValueOK(token) {
		s.renderCustomListError(w, r, user, "That credential cannot be saved.")
		return
	}
	srv, err := s.store.CreateCustomMCPServer(r.Context(), user.ID, store.CustomMCPInput{
		Slug:         slug,
		Title:        title,
		EndpointURL:  endpoint,
		AuthMode:     authMode,
		HeaderName:   headerName,
		DefaultLevel: defaultLevel,
	})
	if err != nil {
		msg := "Enter a title and a public HTTPS URL (port 443, hostname only)."
		if errors.Is(err, store.ErrConflict) {
			msg = "A custom MCP server with that ID already exists."
		} else if errors.Is(err, store.ErrQuota) {
			msg = fmt.Sprintf("You can add up to %d custom MCP servers.", store.MaxCustomMCPServers)
		}
		s.renderCustomListError(w, r, user, msg)
		return
	}
	if authMode != connect.AuthNone && token != "" {
		if err := s.store.SaveCustomMCPSecret(r.Context(), user.ID, srv.Slug, token); err != nil {
			s.renderCustomListError(w, r, user, "Server created, but the credential could not be saved.")
			return
		}
	}
	s.replyCustomMCP(w, r, user, srv.Slug, "custom-created", true)
}

func (s *Server) customMCPShow(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	srv, err := s.store.GetCustomMCPServer(r.Context(), user.ID, r.PathValue("slug"))
	if s.missing(w, err) {
		return
	}
	detail, err := s.customMCPDetailView(r.Context(), user.ID, srv, nil)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	s.renderConnections(w, r, user, connPage{
		Phone:        srv.Title,
		Back:         true,
		CustomDetail: detail,
		Notice:       customMCPNotice(strings.TrimSpace(r.URL.Query().Get("notice")), len(srv.Tools)),
	}, http.StatusOK)
}

func (s *Server) customMCPSave(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	slug := r.PathValue("slug")
	srv, err := s.store.GetCustomMCPServer(r.Context(), user.ID, slug)
	if s.missing(w, err) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Error", http.StatusBadRequest)
		return
	}
	title := strings.TrimSpace(r.FormValue("title"))
	if title == "" {
		title = srv.Title
	}
	endpoint := strings.TrimSpace(r.FormValue("endpoint_url"))
	if endpoint == "" {
		endpoint = srv.EndpointURL
	}
	authMode := strings.ToLower(strings.TrimSpace(r.FormValue("auth_mode")))
	if authMode == "" {
		authMode = srv.AuthMode
	}
	headerName := strings.TrimSpace(r.FormValue("header_name"))
	defaultLevel := strings.ToLower(strings.TrimSpace(r.FormValue("default_level")))
	if defaultLevel == "" {
		defaultLevel = srv.DefaultLevel
	}
	token := trimSecretInput(r.FormValue("token"))
	if token != "" && !secretValueOK(token) {
		s.renderCustomDetailError(w, r, user, srv, nil, "That credential cannot be saved.", true)
		return
	}
	levels, levelErr := postedCustomLevels(r, srv, defaultLevel)
	if levelErr != "" {
		s.renderCustomDetailError(w, r, user, srv, levels, levelErr, token != "")
		return
	}
	hasSecret, err := s.store.HasCustomMCPSecret(r.Context(), user.ID, srv.Slug)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	if authMode != connect.AuthNone && token == "" && !hasSecret {
		s.renderCustomDetailError(w, r, user, srv, levels, "This auth mode needs a credential before connecting.", true)
		return
	}
	updated, err := s.store.UpdateCustomMCPServer(r.Context(), user.ID, srv.Slug, store.CustomMCPInput{
		Slug:         srv.Slug,
		Title:        title,
		EndpointURL:  endpoint,
		AuthMode:     authMode,
		HeaderName:   headerName,
		DefaultLevel: defaultLevel,
	})
	if err != nil {
		s.renderCustomDetailError(w, r, user, srv, levels, "Enter a valid title, public HTTPS URL (port 443), and auth settings.", token != "")
		return
	}
	if authMode == connect.AuthNone {
		_ = s.store.DeleteCustomMCPSecret(r.Context(), user.ID, updated.Slug)
	} else if token != "" {
		if err := s.store.SaveCustomMCPSecret(r.Context(), user.ID, updated.Slug, token); err != nil {
			s.renderCustomDetailError(w, r, user, updated, levels, "That credential cannot be saved.", true)
			return
		}
	}
	if err := s.store.SaveCustomMCPLevels(r.Context(), user.ID, updated.Slug, levels); err != nil {
		s.renderCustomDetailError(w, r, user, updated, levels, "Could not save tool permissions.", false)
		return
	}
	if err := s.store.SetCustomMCPConnected(r.Context(), user.ID, updated.Slug, true); err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	s.digitalOceanMCP().EvictTarget(updated.Slug)
	if err := s.projectCustomMCP(r.Context(), user); err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	notice := "custom-saved"
	if !srv.Connected {
		notice = "custom-connected"
	}
	s.replyCustomMCP(w, r, user, updated.Slug, notice, true)
}

func (s *Server) customMCPDiscover(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	srv, err := s.store.GetCustomMCPServer(r.Context(), user.ID, r.PathValue("slug"))
	if s.missing(w, err) {
		return
	}
	token := ""
	if srv.AuthMode != connect.AuthNone {
		token, err = s.store.CustomMCPSecretValue(r.Context(), user.ID, srv.Slug)
		if err != nil || strings.TrimSpace(token) == "" {
			s.renderCustomDetailError(w, r, user, srv, nil, "Save a credential first before testing this server.", true)
			return
		}
	}
	target := connect.RemoteTarget{
		ID:         srv.Slug,
		Endpoint:   srv.EndpointURL,
		Auth:       srv.AuthMode,
		HeaderName: srv.HeaderName,
	}
	s.digitalOceanMCP().EvictTarget(srv.Slug)
	out, err := s.digitalOceanMCP().RoundTripTarget(r.Context(), target, token, []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`), s.dial())
	if err != nil {
		s.renderCustomDetailError(w, r, user, srv, nil, "Could not reach the MCP server or authenticate. Check the HTTPS endpoint and credential.", false)
		return
	}
	tools, ok := parseDiscoveredTools(out)
	if !ok {
		s.renderCustomDetailError(w, r, user, srv, nil, "The server replied, but tools/list was not valid MCP JSON.", false)
		return
	}
	if err := s.store.SaveCustomMCPTools(r.Context(), user.ID, srv.Slug, tools); err != nil {
		s.renderCustomDetailError(w, r, user, srv, nil, "Could not store discovered tools.", false)
		return
	}
	if srv.Connected {
		_ = s.projectCustomMCP(r.Context(), user)
	}
	s.replyCustomMCP(w, r, user, srv.Slug, "custom-discovered", true)
}

func (s *Server) customMCPDisconnect(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	srv, err := s.store.GetCustomMCPServer(r.Context(), user.ID, r.PathValue("slug"))
	if s.missing(w, err) {
		return
	}
	if err := s.store.SetCustomMCPConnected(r.Context(), user.ID, srv.Slug, false); err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	s.digitalOceanMCP().EvictTarget(srv.Slug)
	if err := s.projectCustomMCP(r.Context(), user); err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	s.replyCustomMCP(w, r, user, srv.Slug, "custom-disconnected", true)
}

func (s *Server) customMCPDelete(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	srv, err := s.store.GetCustomMCPServer(r.Context(), user.ID, r.PathValue("slug"))
	if s.missing(w, err) {
		return
	}
	s.digitalOceanMCP().EvictTarget(srv.Slug)
	if err := s.store.DeleteCustomMCPServer(r.Context(), user.ID, srv.Slug); err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	if err := s.projectCustomMCP(r.Context(), user); err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	s.replyCustomMCP(w, r, user, "", "custom-deleted", false)
}

func customMCPNotice(kind string, toolCount int) string {
	switch kind {
	case "custom-created":
		return "Custom MCP server added. Test and discover tools or connect when ready."
	case "custom-saved":
		return "Saved. Every agent you own uses these choices."
	case "custom-connected":
		return "Connected. Every agent you own can use this server."
	case "custom-discovered":
		if toolCount == 1 {
			return "Discovered 1 tool."
		}
		return fmt.Sprintf("Discovered %d tools.", toolCount)
	case "custom-disconnected":
		return "Disconnected. Tool choices stay. Every agent you own is off until you connect again."
	default:
		return ""
	}
}

func (s *Server) replyCustomMCP(w http.ResponseWriter, r *http.Request, user store.User, slug, noticeKey string, detail bool) {
	if !wantsFragment(r) {
		target := "/settings/connections"
		if detail && slug != "" {
			target += "/custom/" + url.PathEscape(slug)
		}
		if noticeKey != "" {
			target += "?notice=" + url.QueryEscape(noticeKey)
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}
	push := "/settings/connections"
	view := connPage{Phone: "Connections", Notice: connectionNotice(noticeKey)}
	if detail && slug != "" {
		srv, err := s.store.GetCustomMCPServer(r.Context(), user.ID, slug)
		if s.missing(w, err) {
			return
		}
		row, err := s.customMCPDetailView(r.Context(), user.ID, srv, nil)
		if err != nil {
			http.Error(w, "Error", http.StatusInternalServerError)
			return
		}
		view = connPage{Phone: srv.Title, Back: true, CustomDetail: row, Notice: customMCPNotice(noticeKey, len(srv.Tools))}
		push += "/custom/" + url.PathEscape(slug)
	} else {
		cards, _ := s.connectionCards(r.Context(), user.ID)
		routes, _ := s.chatRoutesSection(r.Context(), user.ID)
		customCards, _ := s.customMCPCards(r.Context(), user.ID)
		view.Cards = cards
		view.Routes = routes
		view.CustomCards = customCards
	}
	w.Header().Set("HX-Push-Url", push)
	s.renderConnections(w, r, user, view, http.StatusOK)
}

func (s *Server) renderCustomListError(w http.ResponseWriter, r *http.Request, user store.User, msg string) {
	cards, _ := s.connectionCards(r.Context(), user.ID)
	routes, _ := s.chatRoutesSection(r.Context(), user.ID)
	customCards, _ := s.customMCPCards(r.Context(), user.ID)
	s.renderConnections(w, r, user, connPage{
		Phone:       "Connections",
		Cards:       cards,
		Routes:      routes,
		CustomCards: customCards,
		Error:       msg,
	}, http.StatusBadRequest)
}

func (s *Server) renderCustomDetailError(w http.ResponseWriter, r *http.Request, user store.User, srv store.CustomMCPServer, levels map[string]string, msg string, editToken bool) {
	detail, err := s.customMCPDetailView(r.Context(), user.ID, srv, levels)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	detail.EditToken = editToken
	s.renderConnections(w, r, user, connPage{
		Phone:        srv.Title,
		Back:         true,
		CustomDetail: detail,
		Error:        msg,
	}, http.StatusBadRequest)
}

func normalizeCustomSlug(rawSlug, title string) string {
	src := strings.ToLower(strings.TrimSpace(rawSlug))
	if src == "" {
		src = strings.ToLower(strings.TrimSpace(title))
	}
	src = strings.TrimPrefix(src, connect.CustomMCPPrefix)
	var b strings.Builder
	b.WriteString(connect.CustomMCPPrefix)
	prevUnder := true
	for _, r := range src {
		if b.Len() >= 32 {
			break
		}
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevUnder = false
		} else if !prevUnder {
			b.WriteByte('_')
			prevUnder = true
		}
	}
	out := strings.TrimRight(b.String(), "_")
	if out == strings.TrimRight(connect.CustomMCPPrefix, "_") {
		return ""
	}
	return out
}

func postedCustomLevels(r *http.Request, srv store.CustomMCPServer, fallback string) (map[string]string, string) {
	allowed := map[string]bool{}
	levels := map[string]string{}
	if _, ok := castcfg.NormalizeLevel(fallback); !ok {
		fallback = "ask"
	}
	for _, tool := range srv.Tools {
		allowed[tool.Name] = true
		raw := strings.TrimSpace(r.FormValue("level_" + tool.Name))
		if raw == "" {
			levels[tool.Name] = fallback
			continue
		}
		norm, good := castcfg.NormalizeLevel(raw)
		if !good {
			return levels, "Choose ask, auto, always allow, or deny."
		}
		levels[tool.Name] = norm
	}
	for key := range r.Form {
		if !strings.HasPrefix(key, "level_") {
			continue
		}
		if !allowed[strings.TrimPrefix(key, "level_")] {
			return levels, "Unknown tool."
		}
	}
	return levels, ""
}

func parseDiscoveredTools(raw []byte) ([]store.CustomMCPTool, bool) {
	var env struct {
		Error  json.RawMessage `json:"error"`
		Result struct {
			Tools []struct {
				Name        string `json:"name"`
				Title       string `json:"title"`
				Description string `json:"description"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &env); err != nil || len(strings.TrimSpace(string(env.Error))) > 0 {
		return nil, false
	}
	out := make([]store.CustomMCPTool, 0, len(env.Result.Tools))
	for _, t := range env.Result.Tools {
		if strings.TrimSpace(t.Name) == "" {
			continue
		}
		out = append(out, store.CustomMCPTool{
			Name:        t.Name,
			Title:       t.Title,
			Description: t.Description,
		})
		if len(out) >= store.MaxCustomMCPTools {
			break
		}
	}
	return out, true
}
