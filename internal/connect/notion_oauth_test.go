package connect

import (
	"strings"
	"testing"
	"time"
)

func TestNotionAuthorizeHasOwnerAndNoScope(t *testing.T) {
	spec := notionEntry().OAuth
	if spec == nil || spec.AuthorizeURL != "https://api.notion.com/v1/oauth/authorize" || spec.TokenURL != "https://api.notion.com/v1/oauth/token" || spec.Auth != "basic" || spec.PKCE || !spec.OmitScope {
		t.Fatal("spec")
	}
	host, path, q := authorizeParts(t, spec)
	if host != "api.notion.com" || path != "/v1/oauth/authorize" {
		t.Fatalf("url %s %s", host, path)
	}
	if q.Get("owner") != "user" || q.Get("scope") != "" || q.Get("code_challenge") != "" {
		t.Fatal("query")
	}
}

func TestNotionExchangeUsesBasic(t *testing.T) {
	const access = "ntn_access_token_0001"
	cap, tok := exchangeGrant(t, notionEntry().OAuth, 200, `{"access_token":"`+access+`","token_type":"bearer"}`)
	if cap.Path != "/token" || cap.BasicUser != oauthClientID || !cap.Basic || cap.SecretInQuery || cap.SecretInBody || cap.Form.Get("code_verifier") != "" {
		t.Fatal("request")
	}
	if tok.Access != access || tok.Refresh != "" || !tok.Expiry.IsZero() {
		t.Fatal("token")
	}
	packed, ok := JoinOAuth(tok.Access, tok.Refresh, tok.Expiry, "")
	if !ok || VaultSecret(packed) != access {
		t.Fatal("vault")
	}
}

func TestNotionDoesNotSpendAnotherToken(t *testing.T) {
	const mine = "ntn_mine_token_0002"
	const other = "ntn_other_token_0003"
	packed, ok := JoinOAuth(mine, "", time.Time{}, "")
	if !ok || VaultSecret(packed) != mine || strings.Contains(VaultSecret(packed), other) {
		t.Fatal("pack")
	}
	assertBearerSpendsMine(t, Notion, "https://api.notion.com/v1/search", mine, other, "")
	if yml, ok := ShimYAML(Notion); !ok || strings.Contains(yml, mine) || strings.Contains(yml, other) {
		t.Fatal("shim")
	}
}

func TestNotionPastedTokenStillReachesNotion(t *testing.T) {
	const pasted = "ntn_pasted_token_0004"
	if OAuthVault(pasted) {
		t.Fatal("prefix")
	}
	assertBearerSpendsMine(t, Notion, "https://api.notion.com/v1/search", pasted, "ntn_other_token_0005", "")
}
