package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/scott/castbot/internal/castcfg"
	"github.com/scott/castbot/internal/store"
)

const defaultFallbackSlotCount = 3

type fallbackSlotView struct {
	Index    int
	Label    string
	Selected string
	Options  []modelChoice
}

func (s *Server) fallbackOptions(ctx context.Context, userID string, keep []string) []modelChoice {
	seen := map[string]bool{}
	var out []modelChoice
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		label := modelLabel(id)
		if prov := providerOf(id); prov != "" {
			if pname := castcfg.ProviderName(prov); pname != "" {
				label = pname + " · " + label
			}
		}
		out = append(out, modelChoice{ID: id, Label: label})
	}
	for _, p := range s.configuredProviders(ctx, userID) {
		token, _ := s.modelToken(ctx, userID, p.Key)
		list, ok := s.modelsFor(ctx, userID, p.Key, false)
		if !ok {
			continue
		}
		for _, m := range list.Models {
			if token != "" && (strings.Contains(m.ID, token) || strings.Contains(m.Label, token)) {
				continue
			}
			add(m.ID)
		}
	}
	for _, id := range keep {
		add(id)
	}
	return out
}

func (s *Server) buildFallbackSlots(ctx context.Context, userID string, selected []string) []fallbackSlotView {
	count := defaultFallbackSlotCount
	if len(selected) > count {
		count = len(selected)
	}
	if count > store.MaxFallbackModels {
		count = store.MaxFallbackModels
	}
	baseOpts := s.fallbackOptions(ctx, userID, selected)
	slots := make([]fallbackSlotView, 0, count)
	for i := 0; i < count; i++ {
		cur := ""
		if i < len(selected) {
			cur = strings.TrimSpace(selected[i])
		}
		opts := make([]modelChoice, 0, len(baseOpts))
		for _, opt := range baseOpts {
			opt.On = opt.ID == cur
			opts = append(opts, opt)
		}
		slots = append(slots, fallbackSlotView{
			Index:    i + 1,
			Label:    fmt.Sprintf("Fallback %d", i+1),
			Selected: cur,
			Options:  opts,
		})
	}
	return slots
}

func (s *Server) parseAndValidateFallbacks(ctx context.Context, userID string, posted []string, primary string, prev []string) ([]string, string) {
	primary = strings.TrimSpace(primary)
	prevSet := map[string]bool{}
	for _, m := range prev {
		prevSet[strings.TrimSpace(m)] = true
	}
	seen := map[string]bool{}
	var out []string
	for _, raw := range posted {
		m := strings.TrimSpace(raw)
		if m == "" || m == primary || seen[m] {
			continue
		}
		if len(m) > 200 || strings.ContainsAny(m, "\r\n\x00") {
			return nil, "Choose fallback models from your configured providers."
		}
		prevMatch := ""
		if prevSet[m] {
			prevMatch = m
		}
		if !s.AcceptModel(ctx, userID, m, prevMatch) {
			return nil, "Choose fallback models from your configured providers."
		}
		seen[m] = true
		out = append(out, m)
		if len(out) > store.MaxFallbackModels {
			return nil, fmt.Sprintf("Use up to %d fallback models.", store.MaxFallbackModels)
		}
	}
	return out, ""
}

func formatFallbackSummary(models []string) string {
	if len(models) == 0 {
		return ""
	}
	parts := make([]string, 0, len(models))
	for _, id := range models {
		parts = append(parts, modelLabel(id))
	}
	return strings.Join(parts, " -> ")
}

func (s *Server) saveAccountFallbacks(w http.ResponseWriter, r *http.Request) {
	user, sess, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Error", http.StatusBadRequest)
		return
	}
	prev, _ := s.store.GetDefaultFallbackModels(r.Context(), user.ID)
	models, errMsg := s.parseAndValidateFallbacks(r.Context(), user.ID, r.Form["fallback_model"], "", prev)
	if errMsg != "" {
		s.renderSettingsBudget(w, r, user, sess, "", errMsg, http.StatusBadRequest)
		return
	}
	if err := s.store.SetDefaultFallbackModels(r.Context(), user.ID, models); err != nil {
		s.renderSettingsBudget(w, r, user, sess, "", "Could not save default fallback models.", http.StatusBadRequest)
		return
	}
	s.renderSettingsBudget(w, r, user, sess, "Default fallback models saved.", "", http.StatusOK)
}
