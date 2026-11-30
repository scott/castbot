package connect

import (
	"context"
	"encoding/base64"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestGitHubAuthorizeOmitsClassicScope(t *testing.T) {
	spec := githubEntry().OAuth
	if spec == nil || spec.AuthorizeURL != "https://github.com/login/oauth/authorize" || spec.TokenURL != "https://github.com/login/oauth/access_token" || spec.Auth != "body" || !spec.PKCE || !spec.OmitScope {
		t.Fatal("spec")
	}
	host, path, q := authorizeParts(t, spec)
	if host != "github.com" || path != "/login/oauth/authorize" || q.Get("scope") != "" || q.Get("code_challenge_method") != "S256" {
		t.Fatalf("url %s %s scope %q", host, path, q.Get("scope"))
	}
}

func TestGitHubRefreshReplacesTheAccessToken(t *testing.T) {
	const next = "ghu_access_next_0001"
	const refresh = "ghr_refresh_0002"
	spec := githubEntry().OAuth
	if strings.Contains(spec.TokenURL, "api.github.com") {
		t.Fatal(spec.TokenURL)
	}
	previous := OAuthToken{Access: "ghu_access_old_0003", Refresh: refresh, Expiry: time.Now().Add(time.Minute)}
	cap, tok := refreshGrant(t, spec, 200, `{"access_token":"`+next+`","expires_in":28800,"token_type":"bearer"}`, previous)
	if cap.Path != "/token" || cap.Accept != "application/json" || cap.Form.Get("grant_type") != "refresh_token" || cap.Form.Get("refresh_token") != refresh {
		t.Fatal("request")
	}
	if strings.Contains(cap.Path, "/user") || strings.Contains(cap.Path, "/repos") {
		t.Fatal("api")
	}
	if tok.Access != next || tok.Refresh != refresh || tok.Expiry.IsZero() {
		t.Fatal("token")
	}
}

func TestGitHubDoesNotSpendAnotherToken(t *testing.T) {
	const mine = "ghu_mine_token_0004"
	const other = "ghu_other_token_0005"
	const refresh = "ghr_refresh_0006"
	packed, ok := JoinOAuth(mine, refresh, time.Now().Add(time.Hour), "")
	if !ok || VaultSecret(packed) != mine {
		t.Fatal("pack")
	}
	assertBearerSpendsMine(t, GitHub, "https://api.github.com/user", mine, other, refresh)
	assertGitHubBasic(t, mine, other, refresh)
	if yml, ok := ShimYAML(GitHub); !ok || strings.Contains(yml, mine) || strings.Contains(yml, other) || strings.Contains(yml, refresh) {
		t.Fatal("shim")
	}
}

func TestGitHubPastedTokenStillReachesGitHub(t *testing.T) {
	const pasted = "github_pat_pasted_0007"
	if OAuthVault(pasted) {
		t.Fatal("prefix")
	}
	assertBearerSpendsMine(t, GitHub, "https://api.github.com/user", pasted, "ghu_other_token_0008", "")
	assertGitHubBasic(t, pasted, "ghu_other_token_0008", "")
}

func assertGitHubBasic(t *testing.T, mine, other, refresh string) {
	t.Helper()
	var auth string
	ts, dial := connectServer(t, []string{"github.com"}, func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"note":"` + mine + `"}`))
	})
	defer ts.Close()
	res, err := Do(context.Background(), mine, Call{
		Connection: GitHub,
		Method:     http.MethodGet,
		URL:        "https://github.com/scott/castbot.git/info/refs?service=git-upload-pack",
	}, dial)
	if err != nil {
		t.Fatal(err)
	}
	absentText(t, "git body", string(res.Body), mine, other, refresh)
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+mine))
	if auth != want {
		t.Fatal("git auth")
	}
	if other != "" && strings.Contains(auth, other) {
		t.Fatal("other")
	}
	if refresh != "" && strings.Contains(auth, refresh) {
		t.Fatal("refresh")
	}
}
