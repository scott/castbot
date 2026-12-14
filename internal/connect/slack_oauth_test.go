package connect

import (
	"strings"
	"testing"
	"time"
)

func TestSlackAuthorizeScopes(t *testing.T) {
	spec := slackEntry().OAuth
	if spec == nil || spec.AuthorizeURL != "https://slack.com/oauth/v2/authorize" || spec.TokenURL != "https://slack.com/api/oauth.v2.access" || spec.Auth != "body" || !spec.PKCE || spec.OmitScope {
		t.Fatal("spec")
	}
	host, path, q := authorizeParts(t, spec)
	if host != "slack.com" || path != "/oauth/v2/authorize" {
		t.Fatalf("url %s %s", host, path)
	}
	if q.Get("scope") != "channels:read channels:history groups:read groups:history app_mentions:read chat:write" {
		t.Fatal("scope")
	}
	if q.Get("user_scope") != "" || q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256" {
		t.Fatal("query")
	}
	for _, banned := range []string{"im:read", "im:history", "mpim:read", "mpim:history", "users:read"} {
		if strings.Contains(q.Get("scope"), banned) {
			t.Fatal(banned)
		}
	}
}

func TestSlackExchangeStoresTheBotToken(t *testing.T) {
	const bot = "xoxb-bot-token-0001"
	const user = "xoxp-user-token-0002"
	const refresh = "xoxe-refresh-0003"
	body := `{"ok":true,"access_token":"` + bot + `","refresh_token":"` + refresh + `","expires_in":3600,"authed_user":{"id":"U1","access_token":"` + user + `"}}`
	cap, tok := exchangeGrant(t, slackEntry().OAuth, 200, body)
	if cap.Path != "/token" || cap.Method != "POST" || cap.Accept != "application/json" || cap.Basic || cap.SecretInQuery || !cap.SecretInBody {
		t.Fatal("request")
	}
	if cap.Form.Get("grant_type") != "authorization_code" || cap.Form.Get("client_id") != oauthClientID || cap.Form.Get("code_verifier") != oauthVerifier {
		t.Fatal("form")
	}
	if tok.Access != bot || tok.Refresh != refresh || tok.Expiry.IsZero() || strings.Contains(tok.Access, user) {
		t.Fatal("token")
	}
	packed, ok := JoinOAuth(tok.Access, tok.Refresh, tok.Expiry, "")
	if !ok || VaultSecret(packed) != bot || strings.Contains(VaultSecret(packed), user) || strings.Contains(VaultSecret(packed), refresh) {
		t.Fatal("vault")
	}
}

func TestSlackDoesNotSpendAnotherToken(t *testing.T) {
	const mine = "xoxb-mine-token-0004"
	const other = "xoxb-other-token-0005"
	const refresh = "xoxe-refresh-0006"
	packed, ok := JoinOAuth(mine, refresh, time.Now().Add(time.Hour), "")
	if !ok || VaultSecret(packed) != mine {
		t.Fatal("pack")
	}
	otherPacked, ok := JoinOAuth(other, "xoxe-other-refresh", time.Now().Add(time.Hour), "")
	if !ok || VaultSecret(otherPacked) == mine {
		t.Fatal("other")
	}
	assertBearerSpendsMine(t, Slack, "https://slack.com/api/conversations.list", mine, other, refresh)
	if yml, ok := ShimYAML(Slack); !ok || strings.Contains(yml, mine) || strings.Contains(yml, other) || strings.Contains(yml, refresh) {
		t.Fatal("shim")
	}
}

func TestSlackPastedTokenStillReachesSlack(t *testing.T) {
	const pasted = "xoxb-pasted-token-0007"
	if OAuthVault(pasted) {
		t.Fatal("prefix")
	}
	assertBearerSpendsMine(t, Slack, "https://slack.com/api/conversations.history?channel=C012ABCDEF", pasted, "xoxb-other-token-0008", "")
}
