package store

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestModelFallbackChainsScopedByUser(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	ada := testUser(t, st)
	bea := testUser(t, st)
	sec, err := st.SystemSection(ctx, ada.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	agent, _, err := st.CreateAgent(ctx, ada.ID, AgentInput{
		SectionID:      sec.ID,
		Name:           "Atlas",
		Model:          "digitalocean/deepseek-v4.1-flash",
		FallbackModels: []string{"openai-api/gpt-4o", "openai-api/gpt-4o", "anthropic-api/claude-sonnet-5-5"},
	})
	if err != nil {
		t.Fatal(err)
	}
	wantAgent := []string{"openai-api/gpt-4o", "anthropic-api/claude-sonnet-5-5"}
	if !reflect.DeepEqual(agent.FallbackModels, wantAgent) {
		t.Fatalf("got %v want %v", agent.FallbackModels, wantAgent)
	}

	// Cross-user cannot overwrite Ada's agent fallbacks.
	if err := st.SetAgentFallbackModels(ctx, bea.ID, agent.ID, []string{"xai/grok-4.7"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user update got %v want ErrNotFound", err)
	}

	// Account defaults are isolated per user.
	if err := st.SetDefaultFallbackModels(ctx, ada.ID, []string{"anthropic-api/claude-sonnet-5-5", "openrouter/openai/gpt-4o-mini"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetDefaultFallbackModels(ctx, bea.ID, []string{"xai/grok-4.7"}); err != nil {
		t.Fatal(err)
	}
	adaDef, err := st.GetDefaultFallbackModels(ctx, ada.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(adaDef, []string{"anthropic-api/claude-sonnet-5-5", "openrouter/openai/gpt-4o-mini"}) {
		t.Fatalf("ada defaults %v", adaDef)
	}
	beaDef, err := st.GetDefaultFallbackModels(ctx, bea.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(beaDef, []string{"xai/grok-4.7"}) {
		t.Fatalf("bea defaults %v", beaDef)
	}

	// Effective chain deduplicates primary -> agent fallbacks -> account defaults.
	chain := st.EffectiveModelChain(ctx, ada.ID, agent)
	wantChain := []string{
		"digitalocean/deepseek-v4.1-flash",
		"openai-api/gpt-4o",
		"anthropic-api/claude-sonnet-5-5",
		"openrouter/openai/gpt-4o-mini",
	}
	if !reflect.DeepEqual(chain, wantChain) {
		t.Fatalf("chain %v want %v", chain, wantChain)
	}

	// Reject more than MaxFallbackModels.
	tooMany := []string{"a/1", "a/2", "a/3", "a/4", "a/5", "a/6"}
	if err := st.SetAgentFallbackModels(ctx, ada.ID, agent.ID, tooMany); !errors.Is(err, ErrInvalid) {
		t.Fatalf("too many agent fallbacks: %v", err)
	}
	if err := st.SetDefaultFallbackModels(ctx, ada.ID, tooMany); !errors.Is(err, ErrInvalid) {
		t.Fatalf("too many default fallbacks: %v", err)
	}

	// Clearing fallbacks works.
	if err := st.SetAgentFallbackModels(ctx, ada.ID, agent.ID, nil); err != nil {
		t.Fatal(err)
	}
	fresh, err := st.GetAgent(ctx, ada.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(fresh.FallbackModels) != 0 {
		t.Fatalf("expected cleared fallbacks, got %v", fresh.FallbackModels)
	}
}
