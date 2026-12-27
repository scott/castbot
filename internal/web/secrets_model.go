package web

import (
	"context"
	"os"
	"strings"

	"github.com/scott/castbot/internal/castcfg"
	"github.com/scott/castbot/internal/castcfg/modellist"
	"github.com/scott/castbot/internal/store"
)

func providerEnv(manifest string) string {
	if manifest == "" {
		return ""
	}
	return strings.TrimSpace(os.Getenv(castcfg.ProviderKeyEnv(manifest)))
}

// serverKeyLabel is the stand-in note for a key set on the server, shared by every agent.
// Adding a key in the vault overrides it.
const serverKeyLabel = "Server key (set by the admin, shared by all agents). Add your own key to override it."

// serverKeyShort is the row and card label for that same server key.
// The long note is shown once, not repeated as the label.
const serverKeyShort = "Server key"

// accountKeyShort is the label when a member runs on the owner's saved key.
// The owner's label and the value stay off the member's pages.
const accountKeyShort = "Account key"

// localOllamaShort is the label for a keyless local Ollama model configured on
// the server via OLLAMA_BASE_URL.
const localOllamaShort = "Local Ollama"

func isServerKey(label string) bool {
	return strings.TrimSpace(label) == serverKeyLabel
}

// keySlot is one model key row. Title and Letter are what the page shows.
// ID stays a stable letter so saved vault rows and routes keep working.
// Manifest is only used to match an agent model and the process env fallback.
type keySlot struct {
	ID       string
	Title    string
	Letter   string
	Manifest string
	Env      string
}

func modelSlots() []keySlot {
	keyed := castcfg.KeyedProviders()
	var out []keySlot
	for i, p := range keyed {
		id := strings.ToLower(providerLetter(i))
		mark := p.Mark
		if mark == "" {
			mark = strings.ToUpper(id)
		}
		title := p.Name
		if title == "" {
			title = p.Key
		}
		out = append(out, keySlot{
			ID: id, Title: title, Letter: mark,
			Manifest: p.Key, Env: p.EnvVar,
		})
	}
	return out
}

func providerLetter(i int) string {
	if i >= 0 && i < 26 {
		return string(rune('A' + i))
	}
	return "Z"
}

func slotByID(id string) (keySlot, bool) {
	for _, slot := range modelSlots() {
		if slot.ID == id || slot.Manifest == id {
			return slot, true
		}
	}
	return keySlot{}, false
}

func slotForModel(model string) (keySlot, bool) {
	slots := modelSlots()
	inf, ok := castcfg.InferenceFor(model)
	if !ok || inf.Keyless || inf.EnvVar == "" {
		return keySlot{}, false
	}
	for _, slot := range slots {
		if slot.Manifest == inf.Key {
			return slot, true
		}
	}
	return keySlot{}, false
}

// accountVault is the provider key agents in this workspace run with.
// The owner's newest saved key is the one every member uses.
// A member's own key is used only when the owner has not saved one.
// shared is set when the value comes from the owner and the caller is a member.
// The value stays off any page.
func (s *Server) accountVault(ctx context.Context, userID string, ids []string) (label, value string, shared bool) {
	ownerID := userID
	if owner, err := s.store.WorkspaceOwner(ctx, userID); err == nil && owner.ID != "" {
		ownerID = owner.ID
	}
	label, value = providerVault(ctx, s, ownerID, ids)
	if value != "" {
		if ownerID != userID {
			return accountKeyShort, value, true
		}
		return label, value, false
	}
	if ownerID != userID {
		label, value = providerVault(ctx, s, userID, ids)
		return label, value, false
	}
	return "", "", false
}

func providerVault(ctx context.Context, s *Server, userID string, ids []string) (label, value string) {
	rows, err := s.store.ProviderSecrets(ctx, userID, ids)
	if err != nil {
		return "", ""
	}
	for _, row := range rows {
		value = strings.TrimSpace(row.Value)
		if value == "" {
			continue
		}
		label = strings.TrimSpace(row.Label)
		if label == "" {
			label = strings.TrimSpace(row.Name)
		}
		return label, value
	}
	return "", ""
}

// effectiveModelSecret returns the guest env name and value for a model.
// The workspace owner's newest vault row wins, so members share one key.
// Otherwise the caller's own row, then the process env, is used.
func (s *Server) effectiveModelSecret(ctx context.Context, userID, model string) (envName, value, missing string) {
	vault := ""
	slot, slotted := slotForModel(model)
	if slotted {
		_, vault, _ = s.accountVault(ctx, userID, []string{slot.ID, slot.Manifest})
	}
	if inf, ok := castcfg.InferenceFor(model); ok {
		if inf.Keyless && inf.Key == "ollama" {
			if !modellist.OllamaConfigured() && s.modelUpstream() == "" {
				return "", "", "Local Ollama is not configured. Ask the admin to set OLLAMA_BASE_URL."
			}
			return "", "", ""
		}
		envName, value, missing = castcfg.ProviderSecretFrom(model, vault)
		if envName != "" || missing != "" {
			return envName, value, missing
		}
	}
	if slotted {
		if vault != "" {
			return slot.Env, vault, ""
		}
		if v := strings.TrimSpace(providerEnv(slot.Manifest)); v != "" {
			return slot.Env, v, ""
		}
	}
	return castcfg.ProviderSecret(model)
}

func agentsUsingSlotFrom(agents []store.Agent, slot keySlot) []store.Agent {
	var out []store.Agent
	for _, agent := range agents {
		got, ok := slotForModel(agent.Model)
		if ok && got.ID == slot.ID {
			out = append(out, agent)
		}
	}
	return out
}

func (s *Server) agentsUsingSlot(ctx context.Context, userID string, slot keySlot) ([]store.Agent, error) {
	agents, err := s.store.ListAgents(ctx, userID)
	if err != nil {
		return nil, err
	}
	return agentsUsingSlotFrom(agents, slot), nil
}

func missingKeyRest(model string) string {
	if inf, ok := castcfg.InferenceFor(model); ok && inf.Keyless && inf.Key == "ollama" {
		return "Local Ollama is not configured on this server yet. Set OLLAMA_BASE_URL to enable it."
	}
	name := "model"
	if slot, ok := slotForModel(model); ok && slot.Title != "" {
		name = slot.Title
	}
	return "Agents run on your own " + name + " key, and you have not added one yet."
}

func missingModelKeyCopy(model string) string {
	if inf, ok := castcfg.InferenceFor(model); ok && inf.Keyless && inf.Key == "ollama" {
		return "Local Ollama is not configured. Set OLLAMA_BASE_URL on the server first."
	}
	return "Add a model key first. " + missingKeyRest(model)
}

func labelToName(label string) string {
	var b strings.Builder
	prev := false
	for _, r := range strings.ToUpper(strings.TrimSpace(label)) {
		ok := (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
		if ok {
			b.WriteRune(r)
			prev = false
			continue
		}
		if !prev && b.Len() > 0 {
			b.WriteByte('_')
			prev = true
		}
	}
	name := strings.Trim(b.String(), "_")
	if name == "" || name[0] < 'A' || name[0] > 'Z' {
		name = "KEY_" + name
		name = strings.Trim(name, "_")
	}
	if len(name) > 64 {
		name = strings.Trim(name[:64], "_")
	}
	if !store.SecretNameOK(name) {
		return ""
	}
	return name
}
