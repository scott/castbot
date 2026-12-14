package castcfg

import "testing"

func TestAPIModelIDStripsThePrefix(t *testing.T) {
	key, api, ok := APIModelID("digitalocean/deepseek-3.2")
	if !ok || key != "digitalocean" || api != "deepseek-3.2" {
		t.Fatalf("%s %s %v", key, api, ok)
	}
	got, ok := ModelAllowed("digitalocean/deepseek-3.2", "deepseek-3.2")
	if !ok || got != "deepseek-3.2" {
		t.Fatalf("stripped %s %v", got, ok)
	}
	if _, ok := ModelAllowed("digitalocean/deepseek-3.2", "openai-api/gpt-4o"); ok {
		t.Fatal("other provider was allowed")
	}
	key, api, ok = APIModelID("ollama/llama3.1")
	if !ok || key != "ollama" || api != "llama3.1" {
		t.Fatalf("ollama %s %s %v", key, api, ok)
	}
	got, ok = ModelAllowed("ollama/qwen3", "qwen3")
	if !ok || got != "qwen3" {
		t.Fatalf("ollama allowed %s %v", got, ok)
	}
	got, ok = ModelAllowed("ollama/qwen3", "ollama/qwen3")
	if !ok || got != "qwen3" {
		t.Fatalf("ollama prefixed %s %v", got, ok)
	}
	if _, ok := ModelAllowed("ollama/qwen3", "openai-api/gpt-4o"); ok {
		t.Fatal("other provider was allowed for ollama")
	}
	if _, _, ok := APIModelID("bedrock/claude"); ok {
		t.Fatal("reserved provider was proxied")
	}
	var sawOpenRouter, sawOllama bool
	for _, p := range ProxyProviders() {
		if p.Key == "bedrock" {
			t.Fatal(p.Key)
		}
		if p.Key == "openai-api" && p.BaseURLEnv != "" {
			t.Fatal("openai gained a base env")
		}
		if p.Key == "ollama" {
			if !p.Keyless || p.BaseURLEnv != "OLLAMA_BASE_URL" || p.EnvVar != "OLLAMA_API_KEY" {
				t.Fatalf("unexpected ollama proxy config %+v", p)
			}
			sawOllama = true
		}
		sawOpenRouter = sawOpenRouter || p.Key == "openrouter"
	}
	if !sawOpenRouter {
		t.Fatal("openrouter missing")
	}
	if !sawOllama {
		t.Fatal("ollama missing from ProxyProviders")
	}
}
