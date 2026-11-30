package web

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/store"
)

func (s *Server) connectionOAuthStart(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	entry, found := connect.Lookup(r.PathValue("id"))
	if !found || !connect.OAuthReady(entry, s.publicBase()) {
		s.missing(w, store.ErrNotFound)
		return
	}
	verifier := ""
	if entry.OAuth.PKCE {
		next, err := newOAuthVerifier()
		if err != nil {
			http.Error(w, "Error", http.StatusInternalServerError)
			return
		}
		verifier = next
	}
	state, err := s.store.CreateOAuthState(r.Context(), user.ID, entry.ID, verifier, s.store.Now().Add(10*time.Minute))
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	clientID, _ := connect.OAuthClient(entry.ID)
	loc, err := connect.AuthorizeURL(entry.OAuth, clientID, connect.RedirectURI(s.publicBase()), state, verifier)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, loc, http.StatusSeeOther)
}

func (s *Server) connectionOAuthCallback(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	connection, verifier, err := s.store.TakeOAuthState(r.Context(), user.ID, q.Get("state"))
	if err != nil {
		http.Redirect(w, r, "/settings/connections?error=oauth", http.StatusSeeOther)
		return
	}
	code := strings.TrimSpace(q.Get("code"))
	if code == "" || q.Get("error") != "" {
		http.Redirect(w, r, "/settings/connections?error=oauth", http.StatusSeeOther)
		return
	}
	entry, found := connect.Lookup(connection)
	if !found || !connect.OAuthReady(entry, s.publicBase()) {
		http.Redirect(w, r, "/settings/connections?error=oauth", http.StatusSeeOther)
		return
	}
	clientID, clientSecret := connect.OAuthClient(entry.ID)
	tok, err := connect.Exchange(r.Context(), entry.OAuth, clientID, clientSecret, code, connect.RedirectURI(s.publicBase()), verifier)
	if err != nil {
		http.Redirect(w, r, "/settings/connections?error=oauth", http.StatusSeeOther)
		return
	}
	extra := ""
	if raw, rerr := s.store.ConnectionValue(r.Context(), user.ID, entry.ID); rerr == nil {
		if connect.OAuthVault(raw) {
			_, _, _, extra, _ = connect.ParseOAuth(raw)
		} else if _, kept, okVault := connect.SplitVault(raw); okVault {
			extra = kept
		}
	}
	packed, okPack := connect.JoinOAuth(tok.Access, tok.Refresh, tok.Expiry, extra)
	if !okPack {
		http.Redirect(w, r, "/settings/connections?error=oauth", http.StatusSeeOther)
		return
	}
	if _, err := s.store.SaveConnectionSecret(r.Context(), user.ID, entry.ID, packed); err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	if err := s.turnOnOAuthConnection(r.Context(), user, entry.ID); err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	agents, err := s.store.ResolvePendingSecretRequests(r.Context(), user.ID, entry.ID)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	for _, agentID := range agents {
		s.notifyAgent(r.Context(), user.ID, agentID)
	}
	http.Redirect(w, r, "/settings/connections/"+url.PathEscape(entry.ID)+"?notice=connected", http.StatusSeeOther)
}

// turnOnOAuthConnection matches a settings save after the vault row exists.
// Levels are left as they are. A DigitalOcean account still registers its key.
func (s *Server) turnOnOAuthConnection(ctx context.Context, user store.User, id string) error {
	if err := s.store.SetConnectionSwitch(ctx, user.ID, id, true); err != nil {
		return err
	}
	if err := s.projectConnection(ctx, user, id, true); err != nil {
		return err
	}
	if id == connect.DigitalOcean {
		_, _ = s.ensureDigitalOceanSSH(ctx, user.ID)
	}
	return nil
}

func newOAuthVerifier() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func (s *Server) oauthLock(userID, connection string) *sync.Mutex {
	s.oauthMu.Lock()
	defer s.oauthMu.Unlock()
	if s.oauthGates == nil {
		s.oauthGates = map[string]*sync.Mutex{}
	}
	key := userID + "\n" + connection
	mu := s.oauthGates[key]
	if mu == nil {
		mu = &sync.Mutex{}
		s.oauthGates[key] = mu
	}
	return mu
}

// connectionAccess returns the token to send upstream.
// A pasted value is split. An authorization code grant is refreshed when
// it expires within two minutes. A failed refresh does not call upstream.
func (s *Server) connectionAccess(ctx context.Context, userID, connection, rawVault string) (string, string, error) {
	if !connect.OAuthVault(rawVault) {
		secret, extra, ok := connect.SplitVault(rawVault)
		if !ok || secret == "" {
			return "", "", connect.ErrNoGrant
		}
		return secret, extra, nil
	}
	access, refresh, expiry, extra, ok := connect.ParseOAuth(rawVault)
	if !ok || access == "" {
		return "", "", connect.ErrNoGrant
	}
	if !oauthRefreshDue(s.store.Now(), expiry) {
		return access, extra, nil
	}
	entry, found := connect.Lookup(connection)
	if refresh == "" || !found || !connect.OAuthReady(entry, s.publicBase()) {
		return "", "", connect.ErrReconnect
	}
	mu := s.oauthLock(userID, connection)
	mu.Lock()
	defer mu.Unlock()
	raw, err := s.store.ConnectionValue(ctx, userID, connection)
	if err != nil {
		return "", "", err
	}
	if !connect.OAuthVault(raw) {
		secret, kept, okSplit := connect.SplitVault(raw)
		if !okSplit || secret == "" {
			return "", "", connect.ErrNoGrant
		}
		return secret, kept, nil
	}
	access, refresh, expiry, extra, ok = connect.ParseOAuth(raw)
	if !ok || access == "" {
		return "", "", connect.ErrNoGrant
	}
	if !oauthRefreshDue(s.store.Now(), expiry) {
		return access, extra, nil
	}
	if refresh == "" || !connect.OAuthReady(entry, s.publicBase()) {
		return "", "", connect.ErrReconnect
	}
	clientID, clientSecret := connect.OAuthClient(entry.ID)
	next, err := connect.Refresh(ctx, entry.OAuth, clientID, clientSecret, connect.OAuthToken{
		Access: access, Refresh: refresh, Expiry: expiry, Extra: extra,
	})
	if err != nil {
		return "", "", connect.ErrReconnect
	}
	packed, okPack := connect.JoinOAuth(next.Access, next.Refresh, next.Expiry, extra)
	if !okPack {
		return "", "", connect.ErrReconnect
	}
	if _, err := s.store.SaveConnectionSecret(ctx, userID, connection, packed); err != nil {
		return "", "", connect.ErrReconnect
	}
	return next.Access, extra, nil
}

func oauthRefreshDue(now, expiry time.Time) bool {
	if expiry.IsZero() {
		return false
	}
	return !expiry.After(now.Add(2 * time.Minute))
}
