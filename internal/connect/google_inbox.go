package connect

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
)

// GoogleInboxMessage is one recent email fetched host-side for an opt-in
// Google email routine trigger. Credentials never leave the control plane.
type GoogleInboxMessage struct {
	ID          string
	From        string
	To          string
	Subject     string
	Date        string
	Text        string
	Attachments []GoogleInboxAttachment
}

// GoogleInboxAttachment is metadata-only attachment info.
type GoogleInboxAttachment struct {
	Filename    string
	ContentType string
	Size        int
}

// FetchGoogleRecentEmails lists and reads up to limit recent inbox messages
// using an existing GOOGLE_CONNECTION vault value (OAuth Gmail API or App
// Password IMAP). The token stays strictly on the control plane.
func FetchGoogleRecentEmails(ctx context.Context, vaultValue, label string, limit int) ([]GoogleInboxMessage, error) {
	if limit < 1 {
		limit = 5
	}
	if limit > 15 {
		limit = 15
	}
	if OAuthVault(vaultValue) {
		access := VaultSecret(vaultValue)
		if access == "" {
			return nil, ErrReconnect
		}
		gctx := WithOAuthGrant(WithVault(ctx, access, ""))
		return fetchGoogleRecentOAuth(gctx, label, limit)
	}
	secret, email, ok := SplitVault(vaultValue)
	if !ok || secret == "" || email == "" {
		return nil, ErrBad
	}
	gctx := WithVault(ctx, secret, email)
	return fetchGoogleRecentIMAP(gctx, limit)
}

func fetchGoogleRecentOAuth(ctx context.Context, label string, limit int) ([]GoogleInboxMessage, error) {
	q := url.Values{}
	q.Set("maxResults", itoa(limit))
	lbl := strings.TrimSpace(label)
	if lbl == "" {
		lbl = "INBOX"
	}
	q.Set("labelIds", lbl)
	raw, err := googleAPI(ctx, http.MethodGet, "https://"+googleGmailAPI+"/gmail/v1/users/me/messages?"+q.Encode(), "", nil)
	if err != nil {
		return nil, err
	}
	var listed struct {
		Messages []struct {
			ID string `json:"id"`
		} `json:"messages"`
	}
	if json.Unmarshal(raw, &listed) != nil {
		return nil, ErrUpstream
	}
	out := make([]GoogleInboxMessage, 0, len(listed.Messages))
	for _, item := range listed.Messages {
		if len(out) >= limit {
			break
		}
		id, ok := googleAPIID(item.ID)
		if !ok {
			continue
		}
		fullRaw, err := googleAPI(ctx, http.MethodGet, googleGmailMessageURL(id, false), "", nil)
		if err != nil {
			continue
		}
		msg, ok := googleAPIMessage(fullRaw)
		if !ok {
			continue
		}
		var atts []GoogleInboxAttachment
		for _, a := range msg.Attachments {
			atts = append(atts, GoogleInboxAttachment{
				Filename:    a.Filename,
				ContentType: a.Type,
				Size:        a.Size,
			})
		}
		out = append(out, GoogleInboxMessage{
			ID:          id,
			From:        msg.From,
			To:          msg.To,
			Subject:     msg.Subject,
			Date:        msg.Date,
			Text:        msg.Text,
			Attachments: atts,
		})
	}
	return out, nil
}

func fetchGoogleRecentIMAP(ctx context.Context, limit int) ([]GoogleInboxMessage, error) {
	listRaw, err := googleListMessages(ctx, map[string]any{"limit": itoa(limit)})
	if err != nil {
		return nil, err
	}
	var listed struct {
		Messages []googleListed `json:"messages"`
	}
	if json.Unmarshal(listRaw, &listed) != nil {
		return nil, ErrUpstream
	}
	out := make([]GoogleInboxMessage, 0, len(listed.Messages))
	for _, item := range listed.Messages {
		if item.UID == "" {
			continue
		}
		gotRaw, err := googleGetMessage(ctx, map[string]any{"uid": item.UID})
		if err != nil {
			continue
		}
		var got googleGot
		if json.Unmarshal(gotRaw, &got) != nil {
			continue
		}
		var atts []GoogleInboxAttachment
		for _, a := range got.Attachments {
			atts = append(atts, GoogleInboxAttachment{
				Filename:    a.Filename,
				ContentType: a.Type,
				Size:        a.Size,
			})
		}
		out = append(out, GoogleInboxMessage{
			ID:          got.UID,
			From:        got.From,
			To:          got.To,
			Subject:     got.Subject,
			Date:        got.Date,
			Text:        got.Text,
			Attachments: atts,
		})
	}
	return out, nil
}
