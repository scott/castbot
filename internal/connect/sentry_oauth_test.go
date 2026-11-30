package connect

import (
	"strings"
	"testing"
	"time"
)

func TestSentryAuthorizeScopes(t *testing.T) {
	spec := sentryEntry().OAuth
	if spec == nil || spec.AuthorizeURL != "https://sentry.io/oauth/authorize/" || spec.TokenURL != "https://sentry.io/oauth/token/" || spec.Auth != "body" || !spec.PKCE {
		t.Fatal("spec")
	}
	host, path, q := authorizeParts(t, spec)
	if host != "sentry.io" || path != "/oauth/authorize/" {
		t.Fatalf("url %s %s", host, path)
	}
	// event:write is the resolve scope. event:admin deletes.
	if q.Get("scope") != "org:read project:read event:read event:write" {
		t.Fatal(q.Get("scope"))
	}
	for _, banned := range []string{"org:write", "project:write", "project:admin", "event:admin"} {
		if strings.Contains(q.Get("scope"), banned) {
			t.Fatal(banned)
		}
	}
	if q.Get("code_challenge_method") != "S256" {
		t.Fatal("pkce")
	}
}

func TestSentryExchangeStoresRefresh(t *testing.T) {
	const access = "sntry_access_0001"
	const refresh = "sntry_refresh_0002"
	cap, tok := exchangeGrant(t, sentryEntry().OAuth, 200, `{"access_token":"`+access+`","refresh_token":"`+refresh+`","expires_in":3600,"token_type":"bearer"}`)
	if cap.Path != "/token" || cap.SecretInQuery || !cap.SecretInBody || cap.Form.Get("code_verifier") != oauthVerifier {
		t.Fatal("request")
	}
	if tok.Access != access || tok.Refresh != refresh || tok.Expiry.IsZero() {
		t.Fatal("token")
	}
}

func TestSentryDoesNotSpendAnotherToken(t *testing.T) {
	const mine = "sntry_mine_0003"
	const other = "sntry_other_0004"
	const refresh = "sntry_refresh_0005"
	packed, ok := JoinOAuth(mine, refresh, time.Now().Add(time.Hour), "")
	if !ok || VaultSecret(packed) != mine {
		t.Fatal("pack")
	}
	assertBearerSpendsMine(t, Sentry, "https://sentry.io/api/0/organizations/", mine, other, refresh)
	if yml, ok := ShimYAML(Sentry); !ok || strings.Contains(yml, mine) || strings.Contains(yml, other) || strings.Contains(yml, refresh) {
		t.Fatal("shim")
	}
}

func TestSentryPastedTokenStillReachesSentry(t *testing.T) {
	const pasted = "sntry_pasted_0006"
	if OAuthVault(pasted) {
		t.Fatal("prefix")
	}
	assertBearerSpendsMine(t, Sentry, "https://sentry.io/api/0/organizations/", pasted, "sntry_other_0007", "")
}
