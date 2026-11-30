package connect

import (
	"strings"
	"testing"
	"time"
)

func TestLinearAuthorizeScopes(t *testing.T) {
	spec := linearEntry().OAuth
	if spec == nil || spec.AuthorizeURL != "https://linear.app/oauth/authorize" || spec.TokenURL != "https://api.linear.app/oauth/token" || spec.Auth != "body" || !spec.PKCE {
		t.Fatal("spec")
	}
	host, path, q := authorizeParts(t, spec)
	if host != "linear.app" || path != "/oauth/authorize" || q.Get("scope") != "read write" {
		t.Fatalf("url %s %s %s", host, path, q.Get("scope"))
	}
	if strings.Contains(q.Get("scope"), "admin") || q.Get("code_challenge_method") != "S256" {
		t.Fatal("query")
	}
}

func TestLinearRefreshReplacesTheAccessToken(t *testing.T) {
	const next = "lin_access_next_0001"
	const refresh = "lin_refresh_0002"
	previous := OAuthToken{Access: "lin_access_old_0003", Refresh: refresh, Extra: "desk", Expiry: time.Now().Add(time.Minute)}
	cap, tok := refreshGrant(t, linearEntry().OAuth, 200, `{"access_token":"`+next+`","expires_in":3600}`, previous)
	if cap.Path != "/token" || cap.Form.Get("grant_type") != "refresh_token" || cap.Form.Get("refresh_token") != refresh || cap.SecretInQuery || !cap.SecretInBody {
		t.Fatal("request")
	}
	if tok.Access != next || tok.Refresh != refresh || tok.Extra != "desk" || tok.Expiry.IsZero() || strings.Contains(tok.Access, previous.Access) {
		t.Fatal("token")
	}
}

func TestLinearDoesNotSpendAnotherToken(t *testing.T) {
	const mine = "lin_mine_token_0004"
	const other = "lin_other_token_0005"
	const refresh = "lin_refresh_0006"
	packed, ok := JoinOAuth(mine, refresh, time.Now().Add(time.Hour), "")
	if !ok || VaultSecret(packed) != mine {
		t.Fatal("pack")
	}
	assertBearerSpendsMine(t, Linear, "https://api.linear.app/graphql", mine, other, refresh)
	if yml, ok := ShimYAML(Linear); !ok || strings.Contains(yml, mine) || strings.Contains(yml, other) || strings.Contains(yml, refresh) {
		t.Fatal("shim")
	}
}

func TestLinearPastedKeyStillReachesLinear(t *testing.T) {
	const pasted = "lin_api_pasted_0007"
	if OAuthVault(pasted) {
		t.Fatal("prefix")
	}
	assertBearerSpendsMine(t, Linear, "https://api.linear.app/graphql", pasted, "lin_other_token_0008", "")
}
