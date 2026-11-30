package connect

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

// oauthPrefix marks an authorization code grant in the vault.
// A pasted token never uses this prefix.
const oauthPrefix = "oauth.v1\n"

type oauthWire struct {
	Access  string `json:"access"`
	Refresh string `json:"refresh,omitempty"`
	Expiry  string `json:"expiry,omitempty"`
	Extra   string `json:"extra,omitempty"`
}

type vaultKey struct{}

type vaultParts struct {
	Secret string
	Extra  string
}

// JoinVault packs a token and an optional second field into one vault value.
// The second field is separated by a tab. Neither side may contain a tab
// or a line break. An empty extra stores the token alone.
func JoinVault(secret, extra string) (string, bool) {
	if secret == "" || strings.ContainsAny(secret, "\t\n\r\x00") {
		return "", false
	}
	if extra == "" {
		return secret, true
	}
	if strings.ContainsAny(extra, "\t\n\r\x00") {
		return "", false
	}
	return secret + "\t" + extra, true
}

// JoinOAuth packs an authorization code grant. expiry is omitted when zero.
// A pasted token does not use this packing.
func JoinOAuth(access, refresh string, expiry time.Time, extra string) (string, bool) {
	if !oauthFieldOK(access) || !oauthFieldOKOptional(refresh) || !oauthFieldOKOptional(extra) {
		return "", false
	}
	wire := oauthWire{Access: access, Refresh: refresh, Extra: extra}
	if !expiry.IsZero() {
		wire.Expiry = expiry.UTC().Format(time.RFC3339)
	}
	raw, err := json.Marshal(wire)
	if err != nil {
		return "", false
	}
	return oauthPrefix + string(raw), true
}

// ParseOAuth unpacks an authorization code grant. A broken payload returns ok false.
func ParseOAuth(value string) (access, refresh string, expiry time.Time, extra string, ok bool) {
	if !strings.HasPrefix(value, oauthPrefix) {
		return "", "", time.Time{}, "", false
	}
	var wire oauthWire
	if err := json.Unmarshal([]byte(strings.TrimPrefix(value, oauthPrefix)), &wire); err != nil {
		return "", "", time.Time{}, "", false
	}
	if !oauthFieldOK(wire.Access) || !oauthFieldOKOptional(wire.Refresh) || !oauthFieldOKOptional(wire.Extra) {
		return "", "", time.Time{}, "", false
	}
	if wire.Expiry != "" {
		parsed, err := time.Parse(time.RFC3339, wire.Expiry)
		if err != nil {
			return "", "", time.Time{}, "", false
		}
		expiry = parsed
	}
	return wire.Access, wire.Refresh, expiry, wire.Extra, true
}

// OAuthVault reports the authorization code prefix. A broken payload is still
// reported so a caller does not treat the JSON as a pasted token.
func OAuthVault(value string) bool {
	return strings.HasPrefix(value, oauthPrefix)
}

func oauthFieldOK(value string) bool {
	return value != "" && oauthFieldOKOptional(value)
}

func oauthFieldOKOptional(value string) bool {
	if strings.ContainsAny(value, "\t\r\n\x00") {
		return false
	}
	return true
}

// SplitVault unpacks a vault value. A value with no tab has an empty extra.
// An authorization code grant yields the access token and the extra field.
// A broken packing returns ok false.
func SplitVault(value string) (secret, extra string, ok bool) {
	if strings.HasPrefix(value, oauthPrefix) {
		access, _, _, extra, ok := ParseOAuth(value)
		if !ok {
			return "", "", false
		}
		return access, extra, true
	}
	secret, extra, found := strings.Cut(value, "\t")
	if !found {
		if value == "" || strings.ContainsAny(value, "\n\r\x00") {
			return "", "", false
		}
		return value, "", true
	}
	if secret == "" || extra == "" || strings.ContainsAny(secret, "\t\n\r\x00") || strings.ContainsAny(extra, "\t\n\r\x00") {
		return "", "", false
	}
	return secret, extra, true
}

// VaultSecret is the token half of a vault value. A broken value is empty.
func VaultSecret(value string) string {
	secret, _, ok := SplitVault(value)
	if !ok {
		return ""
	}
	return secret
}

type oauthGrantKey struct{}

// WithOAuthGrant marks the vault value as an authorization code grant.
// The access token is still attached with WithVault.
func WithOAuthGrant(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, oauthGrantKey{}, true)
}

// OAuthGrant reports the mark set by WithOAuthGrant.
func OAuthGrant(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	on, _ := ctx.Value(oauthGrantKey{}).(bool)
	return on
}

// WithVault attaches the secret and the extra field for a tool builder.
func WithVault(ctx context.Context, secret, extra string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, vaultKey{}, vaultParts{Secret: secret, Extra: extra})
}

// VaultFrom returns the secret and extra attached by WithVault.
func VaultFrom(ctx context.Context) (secret, extra string) {
	if ctx == nil {
		return "", ""
	}
	parts, _ := ctx.Value(vaultKey{}).(vaultParts)
	return parts.Secret, parts.Extra
}
