package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/scott/castbot/internal/castcfg"
	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/store"
)

func (s *Server) readyCustomMCPServers(ctx context.Context, userID string) ([]store.CustomMCPServer, error) {
	rows, err := s.store.ConnectedCustomMCPServers(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]store.CustomMCPServer, 0, len(rows))
	for _, srv := range rows {
		if srv.AuthMode != connect.AuthNone {
			has, herr := s.store.HasCustomMCPSecret(ctx, userID, srv.Slug)
			if herr != nil || !has {
				continue
			}
		}
		out = append(out, srv)
	}
	return out, nil
}

func (s *Server) connectedCustomMCPSlugs(ctx context.Context, userID string) ([]string, error) {
	rows, err := s.readyCustomMCPServers(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rows))
	for _, srv := range rows {
		out = append(out, srv.Slug)
	}
	return out, nil
}

func (s *Server) applyCustomMCPPerms(ctx context.Context, userID string, spec *castcfg.Spec, servers []store.CustomMCPServer) {
	if len(servers) == 0 {
		return
	}
	if spec.Permissions == nil {
		spec.Permissions = map[string]string{}
	}
	spec.Permissions["mcp"] = "ask"
	for _, srv := range servers {
		levels, _ := s.store.CustomMCPLevels(ctx, userID, srv.Slug)
		defLevel := srv.DefaultLevel
		if norm, ok := castcfg.NormalizeLevel(defLevel); ok {
			defLevel = castcfg.GuestLevel(norm)
		} else {
			defLevel = "ask"
		}
		for _, tool := range srv.Tools {
			name := strings.TrimSpace(tool.Name)
			if name == "" || castcfg.KnownTool(name) || strings.ContainsAny(name, " \t\r\n") {
				continue
			}
			// Do not overwrite an existing builtin or curated connection permission.
			if _, exists := spec.Permissions[name]; exists {
				continue
			}
			level := defLevel
			if lv := levels[name]; lv != "" {
				if norm, ok := castcfg.NormalizeLevel(lv); ok {
					level = castcfg.GuestLevel(norm)
				}
			}
			spec.Permissions[name] = level
		}
	}
}

// projectCustomMCP refreshes every owned agent's bundle after a custom remote
// MCP server is connected, disconnected, updated, or deleted. No new machine.
func (s *Server) projectCustomMCP(ctx context.Context, user store.User) error {
	agents, err := s.store.ListAgents(ctx, user.ID)
	if err != nil {
		return err
	}
	for _, agent := range agents {
		if err := s.refreshConnectionBundle(ctx, user.ID, agent.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		s.notifyAgent(ctx, user.ID, agent.ID)
	}
	return nil
}

func (s *Server) handleCustomMCP(w http.ResponseWriter, r *http.Request, userID, agentID, slug string, raw json.RawMessage) {
	srv, err := s.store.GetCustomMCPServer(r.Context(), userID, slug)
	if err != nil || !srv.Connected {
		writeEgressFail(w, "not_connected")
		return
	}
	msg, canon, err := connect.CanonicalizeRPC(raw)
	if err != nil {
		writeEgressFail(w, "bad_request")
		return
	}
	toolName := rpcTool(msg)
	if msg.Method == "tools/call" {
		level := s.customMCPToolLevel(r.Context(), userID, srv, toolName)
		if level == "deny" {
			_ = s.store.RecordConnectAudit(r.Context(), userID, "connection.mcp", agentID, map[string]string{
				"connection": srv.Slug, "outcome": connect.OutcomeDenied, "tool": clipAudit(toolName),
			})
			writeMCPFail(w, msg.ID, "bad_request", "")
			return
		}
		if level != "always-allow" {
			args := rpcArgs(msg)
			hash, hashErr := connect.MCPHash(toolName, args)
			if hashErr != nil || toolName == "" {
				writeMCPFail(w, msg.ID, "bad_request", "")
				return
			}
			riskArgs := ""
			if clean, _, scrubErr := castcfg.ScrubJSON(args); scrubErr == nil {
				riskArgs = string(clean)
			}
			call := connect.Call{
				Connection: srv.Slug,
				Method:     http.MethodPost,
				URL:        srv.EndpointURL,
				Tool:       toolName,
				Hash:       hash,
				Summary:    srv.Title + ": " + connect.MCPSummary(toolName, args),
				RiskArgs:   riskArgs,
			}
			if err := s.gateApproval(r.Context(), userID, agentID, call); err != nil {
				outcome := connect.Code(err)
				_ = s.store.RecordConnectAudit(r.Context(), userID, "connection.mcp", agentID, map[string]string{
					"connection": srv.Slug, "outcome": outcome, "tool": clipAudit(toolName),
				})
				writeMCPFail(w, msg.ID, egressCode(outcome), "")
				return
			}
		}
	}
	token := ""
	if srv.AuthMode != connect.AuthNone {
		token, err = s.store.CustomMCPSecretValue(r.Context(), userID, srv.Slug)
		if err != nil || strings.TrimSpace(token) == "" {
			writeMCPFail(w, msg.ID, "not_connected", "")
			return
		}
	}
	target := connect.RemoteTarget{
		ID:         srv.Slug,
		Endpoint:   srv.EndpointURL,
		Auth:       srv.AuthMode,
		HeaderName: srv.HeaderName,
	}
	var out json.RawMessage
	out, err = s.digitalOceanMCP().RoundTripTarget(r.Context(), target, token, canon, s.dial())
	if err != nil {
		_ = s.store.RecordConnectAudit(r.Context(), userID, "connection.mcp", agentID, map[string]string{
			"connection": srv.Slug, "outcome": connect.Code(err), "tool": clipAudit(toolName),
		})
		writeMCPFail(w, msg.ID, egressCode(connect.Code(err)), token)
		return
	}
	if len(out) == 0 || out[0] != '{' {
		out = json.RawMessage(`{"jsonrpc":"2.0"}`)
	}
	if token != "" && bytesContain(out, token) {
		out = json.RawMessage(`{"jsonrpc":"2.0","error":{"code":-32000,"message":"redacted"}}`)
	}
	_ = s.store.RecordConnectAudit(r.Context(), userID, "connection.mcp", agentID, map[string]string{
		"connection": srv.Slug, "outcome": connect.OutcomeOK, "tool": clipAudit(toolName),
	})
	writeJSON(w, http.StatusOK, map[string]any{"message": out})
}

func (s *Server) customMCPToolLevel(ctx context.Context, userID string, srv store.CustomMCPServer, tool string) string {
	// Default fail-closed to ask unless explicitly overridden by the owner.
	level := srv.DefaultLevel
	if norm, ok := castcfg.NormalizeLevel(level); ok {
		level = norm
	} else {
		level = "ask"
	}
	levels, err := s.store.CustomMCPLevels(ctx, userID, srv.Slug)
	if err != nil {
		return "ask"
	}
	if lv := levels[strings.TrimSpace(tool)]; lv != "" {
		if norm, ok := castcfg.NormalizeLevel(lv); ok {
			return norm
		}
	}
	return level
}
