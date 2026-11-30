package connect

import (
	"strings"
	"testing"
	"time"
)

func TestTodoistAuthorizeScope(t *testing.T) {
	spec := todoistEntry().OAuth
	if spec == nil || spec.AuthorizeURL != "https://todoist.com/oauth/authorize" || spec.TokenURL != "https://todoist.com/oauth/access_token" || spec.Auth != "body" || !spec.PKCE {
		t.Fatal("spec")
	}
	host, path, q := authorizeParts(t, spec)
	if host != "todoist.com" || path != "/oauth/authorize" || q.Get("scope") != "data:read_write" {
		t.Fatalf("url %s %s %s", host, path, q.Get("scope"))
	}
	if strings.Contains(q.Get("scope"), " ") || q.Get("code_challenge") == "" {
		t.Fatal("query")
	}
}

func TestTodoistExchangeUsesTheAccessTokenURL(t *testing.T) {
	const access = "td_access_token_0001"
	spec := todoistEntry().OAuth
	if spec.TokenURL != "https://todoist.com/oauth/access_token" {
		t.Fatal(spec.TokenURL)
	}
	cap, tok := exchangeGrantAt(t, spec, "/oauth/access_token", 200, `{"access_token":"`+access+`","token_type":"Bearer"}`)
	if cap.Path != "/oauth/access_token" || cap.Form.Get("grant_type") != "authorization_code" || cap.SecretInQuery || !cap.SecretInBody || cap.Basic {
		t.Fatal("request")
	}
	if tok.Access != access || tok.Refresh != "" || !tok.Expiry.IsZero() {
		t.Fatal("token")
	}
}

func TestTodoistDoesNotSpendAnotherToken(t *testing.T) {
	const mine = "td_mine_token_0002"
	const other = "td_other_token_0003"
	packed, ok := JoinOAuth(mine, "", time.Time{}, "")
	if !ok || VaultSecret(packed) != mine {
		t.Fatal("pack")
	}
	assertBearerSpendsMine(t, Todoist, "https://api.todoist.com/rest/v2/tasks", mine, other, "")
	if yml, ok := ShimYAML(Todoist); !ok || strings.Contains(yml, mine) || strings.Contains(yml, other) {
		t.Fatal("shim")
	}
}

func TestTodoistPastedTokenStillReachesTodoist(t *testing.T) {
	const pasted = "td_pasted_token_0004"
	if OAuthVault(pasted) {
		t.Fatal("prefix")
	}
	assertBearerSpendsMine(t, Todoist, "https://api.todoist.com/rest/v2/tasks", pasted, "td_other_token_0005", "")
}
