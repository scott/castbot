package connect

import (
	"strings"
	"testing"
	"time"
)

func TestCloudflareAuthorizeScopes(t *testing.T) {
	spec := cloudflareEntry().OAuth
	if spec == nil || spec.AuthorizeURL != "https://dash.cloudflare.com/oauth2/auth" || spec.TokenURL != "https://dash.cloudflare.com/oauth2/token" || spec.Auth != "basic" || !spec.PKCE {
		t.Fatal("spec")
	}
	host, path, q := authorizeParts(t, spec)
	if host != "dash.cloudflare.com" || path != "/oauth2/auth" {
		t.Fatalf("url %s %s", host, path)
	}
	if q.Get("scope") != "zone.read dns.read dns.write cache.purge" || q.Get("code_challenge_method") != "S256" {
		t.Fatal(q.Get("scope"))
	}
	for _, banned := range []string{"workers", "account.write", "zone.write", "offline"} {
		if strings.Contains(q.Get("scope"), banned) {
			t.Fatal(banned)
		}
	}
}

func TestCloudflareExchangeUsesBasic(t *testing.T) {
	const access = "cf_access_token_0001"
	const refresh = "cf_refresh_token_0002"
	cap, tok := exchangeGrant(t, cloudflareEntry().OAuth, 200, `{"access_token":"`+access+`","refresh_token":"`+refresh+`","expires_in":3600,"token_type":"bearer"}`)
	if cap.Path != "/token" || !cap.Basic || cap.BasicUser != oauthClientID || cap.SecretInQuery || cap.SecretInBody || cap.Form.Get("code_verifier") != oauthVerifier {
		t.Fatal("request")
	}
	if tok.Access != access || tok.Refresh != refresh || tok.Expiry.IsZero() {
		t.Fatal("token")
	}
}

func TestCloudflareDoesNotSpendAnotherToken(t *testing.T) {
	const mine = "cf_mine_token_0003"
	const other = "cf_other_token_0004"
	const refresh = "cf_refresh_token_0005"
	packed, ok := JoinOAuth(mine, refresh, time.Now().Add(time.Hour), "")
	if !ok || VaultSecret(packed) != mine {
		t.Fatal("pack")
	}
	assertBearerSpendsMine(t, Cloudflare, "https://api.cloudflare.com/client/v4/zones", mine, other, refresh)
	if yml, ok := ShimYAML(Cloudflare); !ok || strings.Contains(yml, mine) || strings.Contains(yml, other) || strings.Contains(yml, refresh) {
		t.Fatal("shim")
	}
}

func TestCloudflarePastedTokenStillReachesCloudflare(t *testing.T) {
	const pasted = "cf_pasted_token_0006"
	if OAuthVault(pasted) {
		t.Fatal("prefix")
	}
	assertBearerSpendsMine(t, Cloudflare, "https://api.cloudflare.com/client/v4/zones", pasted, "cf_other_token_0007", "")
}
