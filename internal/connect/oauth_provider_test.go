package connect

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

const (
	oauthClientID     = "cid-test"
	oauthClientSecret = "csecret-test"
	oauthVerifier     = "verifier-test-value"
	oauthRedirect     = "https://castbot.example/settings/connections/oauth/callback"
)

// grantCapture is a token-endpoint request with the client secret removed.
type grantCapture struct {
	Method        string
	Path          string
	Accept        string
	Form          url.Values
	Basic         bool
	BasicUser     string
	SecretInQuery bool
	SecretInBody  bool
}

func authorizeParts(t *testing.T, spec *OAuthSpec) (string, string, url.Values) {
	t.Helper()
	loc, err := AuthorizeURL(spec, oauthClientID, oauthRedirect, "state-test", oauthVerifier)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(loc, oauthClientSecret) || strings.Contains(loc, oauthVerifier) {
		t.Fatal("secret in authorize url")
	}
	u, err := url.Parse(loc)
	if err != nil {
		t.Fatal(err)
	}
	return u.Host, u.Path, u.Query()
}

func exchangeGrant(t *testing.T, spec *OAuthSpec, status int, response string) (grantCapture, OAuthToken) {
	t.Helper()
	return exchangeGrantAt(t, spec, "/token", status, response)
}

func exchangeGrantAt(t *testing.T, spec *OAuthSpec, path string, status int, response string) (grantCapture, OAuthToken) {
	t.Helper()
	cap, copy := serveGrant(t, spec, path, status, response)
	tok, err := Exchange(context.Background(), copy, oauthClientID, oauthClientSecret, "code-test", oauthRedirect, oauthVerifier)
	if err != nil {
		t.Fatal("exchange")
	}
	return *cap, tok
}

func refreshGrant(t *testing.T, spec *OAuthSpec, status int, response string, previous OAuthToken) (grantCapture, OAuthToken) {
	t.Helper()
	cap, copy := serveGrant(t, spec, "/token", status, response)
	tok, err := Refresh(context.Background(), copy, oauthClientID, oauthClientSecret, previous)
	if err != nil {
		t.Fatal("refresh")
	}
	return *cap, tok
}

func serveGrant(t *testing.T, spec *OAuthSpec, path string, status int, response string) (*grantCapture, *OAuthSpec) {
	t.Helper()
	cap := &grantCapture{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		form, _ := url.ParseQuery(string(raw))
		cap.Method = r.Method
		cap.Path = r.URL.Path
		cap.Accept = r.Header.Get("Accept")
		cap.SecretInQuery = strings.Contains(r.URL.RawQuery, oauthClientSecret)
		cap.SecretInBody = form.Get("client_secret") != ""
		form.Del("client_secret")
		cap.Form = form
		user, pass, ok := r.BasicAuth()
		cap.Basic = ok && pass == oauthClientSecret
		if ok {
			cap.BasicUser = user
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(response))
	}))
	t.Cleanup(ts.Close)
	copy := *spec
	copy.TokenURL = ts.URL + path
	return cap, &copy
}

func absentText(t *testing.T, label, text string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if secret != "" && strings.Contains(text, secret) {
			t.Fatalf("%s leaked", label)
		}
	}
}

func assertBearerSpendsMine(t *testing.T, id, rawURL, mine, other, refresh string) {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	var auth string
	ts, dial := connectServer(t, []string{u.Hostname()}, func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"note":"` + mine + `"}`))
	})
	defer ts.Close()
	res, err := Do(context.Background(), mine, Call{Connection: id, Method: http.MethodGet, URL: rawURL}, dial)
	if err != nil {
		t.Fatal(err)
	}
	absentText(t, "upstream body", string(res.Body), mine, other, refresh)
	if !strings.Contains(string(res.Body), "[redacted]") {
		t.Fatal("redaction")
	}
	if auth != "Bearer "+mine {
		t.Fatal("auth")
	}
	if other != "" && strings.Contains(auth, other) {
		t.Fatal("other")
	}
	if refresh != "" && strings.Contains(auth, refresh) {
		t.Fatal("refresh")
	}
}
