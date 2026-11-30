package connect

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// OAuthToken is an authorization code grant held in memory.
// It is not logged and it is not sent to the guest.
type OAuthToken struct {
	Access  string
	Refresh string
	Expiry  time.Time
	Extra   string
}

var errOAuth = errors.New("oauth")

// AuthorizeURL builds the authorization redirect. PKCE uses S256.
// scope is space-joined unless the spec omits it.
func AuthorizeURL(spec *OAuthSpec, clientID, redirectURI, state, verifier string) (string, error) {
	if spec == nil || clientID == "" || redirectURI == "" || state == "" {
		return "", errOAuth
	}
	u, err := url.Parse(strings.TrimSpace(spec.AuthorizeURL))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return "", errOAuth
	}
	q := u.Query()
	for key, val := range spec.ExtraAuthorize {
		if key == "" || strings.ContainsAny(key, "\r\n") || strings.ContainsAny(val, "\r\n") {
			return "", errOAuth
		}
		q.Set(key, val)
	}
	q.Set("response_type", "code")
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("state", state)
	if !spec.OmitScope && len(spec.Scopes) > 0 {
		q.Set("scope", strings.Join(spec.Scopes, " "))
	}
	if spec.PKCE {
		if verifier == "" {
			return "", errOAuth
		}
		sum := sha256.Sum256([]byte(verifier))
		q.Set("code_challenge", base64.RawURLEncoding.EncodeToString(sum[:]))
		q.Set("code_challenge_method", "S256")
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// Exchange posts an authorization code to the spec token URL only.
// A redirect is not followed. http is allowed only for 127.0.0.1 and ::1.
func Exchange(ctx context.Context, spec *OAuthSpec, clientID, clientSecret, code, redirectURI, verifier string) (OAuthToken, error) {
	if code == "" || redirectURI == "" {
		return OAuthToken{}, errOAuth
	}
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", redirectURI)
	if spec != nil && spec.PKCE {
		if verifier == "" {
			return OAuthToken{}, errOAuth
		}
		form.Set("code_verifier", verifier)
	}
	return postToken(ctx, spec, clientID, clientSecret, form, OAuthToken{})
}

// Refresh posts a refresh grant to the spec token URL.
// A missing refresh_token in the response keeps the previous one.
// Extra is always the previous extra. A failure does not invent a token.
func Refresh(ctx context.Context, spec *OAuthSpec, clientID, clientSecret string, previous OAuthToken) (OAuthToken, error) {
	if previous.Refresh == "" {
		return OAuthToken{}, errOAuth
	}
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", previous.Refresh)
	tok, err := postToken(ctx, spec, clientID, clientSecret, form, previous)
	if err != nil {
		return OAuthToken{}, err
	}
	if tok.Refresh == "" {
		tok.Refresh = previous.Refresh
	}
	tok.Extra = previous.Extra
	return tok, nil
}

func postToken(ctx context.Context, spec *OAuthSpec, clientID, clientSecret string, form url.Values, previous OAuthToken) (OAuthToken, error) {
	if spec == nil || clientID == "" || clientSecret == "" {
		return OAuthToken{}, errOAuth
	}
	endpoint, err := tokenEndpoint(spec.TokenURL)
	if err != nil {
		return OAuthToken{}, err
	}
	auth := spec.Auth
	if auth == "" {
		auth = "body"
	}
	switch auth {
	case "basic":
	case "body":
		form.Set("client_id", clientID)
		form.Set("client_secret", clientSecret)
	default:
		return OAuthToken{}, errOAuth
	}
	body := form.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), strings.NewReader(body))
	if err != nil {
		return OAuthToken{}, errOAuth
	}
	if req.URL.Scheme != endpoint.Scheme || req.URL.Host != endpoint.Host || req.URL.EscapedPath() != endpoint.EscapedPath() {
		return OAuthToken{}, errOAuth
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if auth == "basic" {
		req.SetBasicAuth(clientID, clientSecret)
	}
	client := &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	res, err := client.Do(req)
	if err != nil {
		return OAuthToken{}, errOAuth
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
		return OAuthToken{}, errOAuth
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil || len(raw) == 0 || len(raw) >= 1<<20 {
		return OAuthToken{}, errOAuth
	}
	return decodeToken(raw, previous.Extra)
}

func tokenEndpoint(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" || u.User != nil {
		return nil, errOAuth
	}
	host := u.Hostname()
	switch u.Scheme {
	case "https":
		return u, nil
	case "http":
		if host == "127.0.0.1" || host == "::1" {
			return u, nil
		}
	}
	return nil, errOAuth
}

func decodeToken(raw []byte, extra string) (OAuthToken, error) {
	var payload struct {
		AccessToken  string          `json:"access_token"`
		RefreshToken string          `json:"refresh_token"`
		ExpiresIn    json.RawMessage `json:"expires_in"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return OAuthToken{}, errOAuth
	}
	if !oauthFieldOK(payload.AccessToken) || !oauthFieldOKOptional(payload.RefreshToken) {
		return OAuthToken{}, errOAuth
	}
	expiry, ok := tokenExpiry(payload.ExpiresIn, time.Now().UTC())
	if !ok {
		return OAuthToken{}, errOAuth
	}
	return OAuthToken{
		Access:  payload.AccessToken,
		Refresh: payload.RefreshToken,
		Expiry:  expiry,
		Extra:   extra,
	}, nil
}

func tokenExpiry(raw json.RawMessage, now time.Time) (time.Time, bool) {
	if len(bytesTrim(raw)) == 0 || string(raw) == "null" {
		return time.Time{}, true
	}
	var n float64
	if err := json.Unmarshal(raw, &n); err != nil || n < 0 {
		return time.Time{}, false
	}
	if n == 0 {
		return time.Time{}, true
	}
	secs := time.Duration(n * float64(time.Second))
	if secs <= 0 || secs > 10*365*24*time.Hour {
		return time.Time{}, false
	}
	return now.Add(secs), true
}

func bytesTrim(raw []byte) []byte {
	return []byte(strings.TrimSpace(string(raw)))
}
