package connect

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func googleAPIListMessages(ctx context.Context, args map[string]any) ([]byte, error) {
	limit, err := googleLimit(args, "limit", 10, 20)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("maxResults", itoa(limit))
	q.Set("labelIds", "INBOX")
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
	secret, _ := VaultFrom(ctx)
	var ids []string
	for _, item := range listed.Messages {
		if len(ids) >= limit {
			break
		}
		if id, ok := googleAPIID(item.ID); ok {
			ids = append(ids, id)
		}
	}
	msgs := make([]googleListed, len(ids))
	if len(ids) > 0 {
		fctx, cancel := context.WithCancel(ctx)
		defer cancel()
		sem := make(chan struct{}, 6)
		var wg sync.WaitGroup
		var firstErr error
		var errOnce sync.Once
		for i, id := range ids {
			if fctx.Err() != nil {
				break
			}
			wg.Add(1)
			sem <- struct{}{}
			go func(idx int, msgID string) {
				defer wg.Done()
				defer func() { <-sem }()
				meta, err := googleAPI(fctx, http.MethodGet, googleGmailMessageURL(msgID, true), "", nil)
				if err != nil {
					errOnce.Do(func() {
						firstErr = err
						cancel()
					})
					return
				}
				msg, ok := googleAPIMessage(meta)
				if !ok {
					errOnce.Do(func() {
						firstErr = ErrUpstream
						cancel()
					})
					return
				}
				msgs[idx] = googleListed{
					UID: msgID, From: clipText(msg.From, 300), Subject: clipText(msg.Subject, 300), Date: clipText(msg.Date, 120),
				}
			}(i, id)
		}
		wg.Wait()
		if firstErr != nil {
			return nil, firstErr
		}
	}
	return googleJSON(secret, map[string]any{"messages": msgs})
}

func googleAPIGetMessage(ctx context.Context, args map[string]any) ([]byte, error) {
	id, ok := argString(args, "uid")
	if !ok {
		return nil, ErrBad
	}
	id, ok = googleAPIID(id)
	if !ok {
		return nil, ErrBad
	}
	raw, err := googleAPI(ctx, http.MethodGet, googleGmailMessageURL(id, false), "", nil)
	if err != nil {
		return nil, err
	}
	msg, ok := googleAPIMessage(raw)
	if !ok {
		return nil, ErrUpstream
	}
	secret, _ := VaultFrom(ctx)
	return googleJSON(secret, googleGot{
		UID: id, From: clipText(msg.From, 300), To: clipText(msg.To, 300),
		Subject: clipText(msg.Subject, 300), Date: clipText(msg.Date, 120),
		Text: clipText(msg.Text, googleTextCap), Attachments: msg.Attachments,
	})
}

func googleAPICreateDraft(ctx context.Context, args map[string]any) ([]byte, error) {
	raw, err := googleAPIRawMessage(ctx, args)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(map[string]any{"message": map[string]string{"raw": raw}})
	if err != nil {
		return nil, ErrBad
	}
	if _, err := googleAPI(ctx, http.MethodPost, "https://"+googleGmailAPI+"/gmail/v1/users/me/drafts", "application/json", body); err != nil {
		return nil, err
	}
	secret, _ := VaultFrom(ctx)
	return googleJSON(secret, map[string]any{"draft": true})
}

func googleAPISend(ctx context.Context, args map[string]any) ([]byte, error) {
	raw, err := googleAPIRawMessage(ctx, args)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(map[string]string{"raw": raw})
	if err != nil {
		return nil, ErrBad
	}
	if _, err := googleAPI(ctx, http.MethodPost, "https://"+googleGmailAPI+"/gmail/v1/users/me/messages/send", "application/json", body); err != nil {
		return nil, err
	}
	secret, _ := VaultFrom(ctx)
	return googleJSON(secret, map[string]any{"sent": true})
}

func googleAPIListEvents(ctx context.Context, args map[string]any) ([]byte, error) {
	start, end, err := googleRange(args)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("timeMin", start.Format(time.RFC3339))
	q.Set("timeMax", end.Format(time.RFC3339))
	q.Set("singleEvents", "true")
	q.Set("orderBy", "startTime")
	q.Set("maxResults", "40")
	raw, err := googleAPI(ctx, http.MethodGet, "https://"+googleCalendarAPI+"/calendar/v3/calendars/primary/events?"+q.Encode(), "", nil)
	if err != nil {
		return nil, err
	}
	var listed struct {
		Items []struct {
			ID      string `json:"id"`
			Summary string `json:"summary"`
			Start   struct {
				DateTime string `json:"dateTime"`
				Date     string `json:"date"`
			} `json:"start"`
			End struct {
				DateTime string `json:"dateTime"`
				Date     string `json:"date"`
			} `json:"end"`
		} `json:"items"`
	}
	if json.Unmarshal(raw, &listed) != nil {
		return nil, ErrUpstream
	}
	events := []googleEvent{}
	for _, item := range listed.Items {
		if len(events) >= 40 {
			break
		}
		id, ok := googleAPIID(item.ID)
		if !ok {
			continue
		}
		startAt := item.Start.DateTime
		if startAt == "" {
			startAt = item.Start.Date
		}
		endAt := item.End.DateTime
		if endAt == "" {
			endAt = item.End.Date
		}
		events = append(events, googleEvent{
			UID: id, Summary: clipText(item.Summary, 300), Start: clipText(startAt, 80), End: clipText(endAt, 80),
		})
	}
	secret, _ := VaultFrom(ctx)
	return googleJSON(secret, map[string]any{"events": events})
}

func googleAPICreateEvent(ctx context.Context, args map[string]any) ([]byte, error) {
	title, start, end, description, err := googleEventArgs(args)
	if err != nil {
		return nil, err
	}
	payload := map[string]any{
		"summary": title,
		"start":   map[string]string{"dateTime": start.Format(time.RFC3339)},
		"end":     map[string]string{"dateTime": end.Format(time.RFC3339)},
	}
	if description != "" {
		payload["description"] = description
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, ErrBad
	}
	raw, err := googleAPI(ctx, http.MethodPost, "https://"+googleCalendarAPI+"/calendar/v3/calendars/primary/events", "application/json", body)
	if err != nil {
		return nil, err
	}
	var created struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &created) != nil {
		return nil, ErrUpstream
	}
	id, ok := googleAPIID(created.ID)
	if !ok {
		return nil, ErrUpstream
	}
	secret, _ := VaultFrom(ctx)
	return googleJSON(secret, map[string]any{"uid": id, "created": true})
}

func googleAPIRawMessage(ctx context.Context, args map[string]any) (string, error) {
	to, subject, body, err := googleCompose(args)
	if err != nil {
		return "", err
	}
	secret, _ := VaultFrom(ctx)
	msg := googleRFC822("", to, subject, body)
	if strings.Contains(msg, secret) {
		return "", ErrBad
	}
	return base64.RawURLEncoding.EncodeToString([]byte(msg)), nil
}

type googleAPIParsed struct {
	From, To, Subject, Date, Text string
	Attachments                   []googleAtt
}

func googleAPIMessage(raw []byte) (googleAPIParsed, bool) {
	var msg struct {
		Payload googleAPIPart `json:"payload"`
	}
	if json.Unmarshal(raw, &msg) != nil {
		return googleAPIParsed{}, false
	}
	out := googleAPIParsed{
		From:    googleAPIHeader(msg.Payload, "From"),
		To:      googleAPIHeader(msg.Payload, "To"),
		Subject: googleAPIHeader(msg.Payload, "Subject"),
		Date:    googleAPIHeader(msg.Payload, "Date"),
	}
	var text string
	var atts []googleAtt
	googleAPIWalk(msg.Payload, &text, &atts)
	if text == "" {
		text = "No text."
	}
	out.Text = text
	if atts == nil {
		atts = []googleAtt{}
	}
	out.Attachments = atts
	return out, true
}

type googleAPIPart struct {
	MimeType string `json:"mimeType"`
	Filename string `json:"filename"`
	Headers  []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"headers"`
	Body struct {
		Size int    `json:"size"`
		Data string `json:"data"`
	} `json:"body"`
	Parts []googleAPIPart `json:"parts"`
}

func googleAPIWalk(part googleAPIPart, text *string, atts *[]googleAtt) {
	if part.Filename != "" {
		*atts = append(*atts, googleAtt{
			Filename: clipText(part.Filename, 200),
			Type:     clipText(part.MimeType, 80),
			Size:     part.Body.Size,
		})
	} else if *text == "" && strings.EqualFold(part.MimeType, "text/plain") && part.Body.Data != "" {
		decoded, ok := googleAPIDecode(part.Body.Data)
		if ok {
			*text = clipText(decoded, googleTextCap)
		}
	}
	for _, child := range part.Parts {
		googleAPIWalk(child, text, atts)
	}
}

func googleAPIHeader(part googleAPIPart, name string) string {
	for _, header := range part.Headers {
		if strings.EqualFold(header.Name, name) {
			return header.Value
		}
	}
	return ""
}

func googleAPIDecode(data string) (string, bool) {
	if decoded, err := base64.RawURLEncoding.DecodeString(data); err == nil {
		return string(decoded), true
	}
	if decoded, err := base64.URLEncoding.DecodeString(data); err == nil {
		return string(decoded), true
	}
	return "", false
}

func googleGmailMessageURL(id string, metadata bool) string {
	u := "https://" + googleGmailAPI + "/gmail/v1/users/me/messages/" + url.PathEscape(id)
	if !metadata {
		return u + "?format=full"
	}
	q := url.Values{}
	q.Set("format", "metadata")
	q.Add("metadataHeaders", "From")
	q.Add("metadataHeaders", "Subject")
	q.Add("metadataHeaders", "Date")
	return u + "?" + q.Encode()
}

func googleAPIID(id string) (string, bool) {
	if id == "" || len(id) > 64 {
		return "", false
	}
	for _, r := range id {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' && r != '-' {
			return "", false
		}
	}
	return id, true
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [8]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

func googleAPI(ctx context.Context, method, rawURL, contentType string, body []byte) ([]byte, error) {
	return googleAPIWithAccept(ctx, method, rawURL, contentType, "application/json", body)
}

func googleAPIWithAccept(ctx context.Context, method, rawURL, contentType, accept string, body []byte) ([]byte, error) {
	if !OAuthGrant(ctx) {
		return nil, ErrBad
	}
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut:
	default:
		return nil, ErrBad
	}
	secret, _ := VaultFrom(ctx)
	secret = strings.TrimSpace(secret)
	if secret == "" || len(secret) > 4096 || strings.ContainsAny(secret, "\r\n\x00") || strings.Contains(rawURL, secret) {
		return nil, ErrBad
	}
	page, err := CheckURL(Google, rawURL)
	if err != nil {
		return nil, ErrAllow
	}
	switch page.Hostname() {
	case googleGmailAPI, googleCalendarAPI, googleSheetsAPI, googleDocsAPI:
	default:
		return nil, ErrAllow
	}
	var reader io.Reader
	if len(body) > 0 {
		reader = strings.NewReader(string(body))
	}
	req, err := http.NewRequestWithContext(ctx, method, page.String(), reader)
	if err != nil {
		return nil, ErrBad
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	var tr *http.Transport
	if googleRoots == nil {
		tr = sharedGoogleAPITransport
	} else {
		tr = &http.Transport{
			Proxy:               nil,
			DisableKeepAlives:   true,
			IdleConnTimeout:     10 * time.Second,
			TLSHandshakeTimeout: 10 * time.Second,
			ForceAttemptHTTP2:   false,
			TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: googleRoots},
			DialContext:         dialGoogleAPI,
		}
		defer tr.CloseIdleConnections()
	}
	client := &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return ErrRedirect
		},
		Transport: tr,
	}
	res, err := client.Do(req)
	if err != nil {
		if errors.Is(err, ErrRedirect) {
			return nil, ErrRedirect
		}
		if errors.Is(err, ErrAllow) {
			return nil, ErrAllow
		}
		return nil, ErrUpstream
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil, ErrUpstream
	}
	raw = []byte(Redact(secret, string(raw)))
	if res.StatusCode == http.StatusUnauthorized {
		return nil, ErrReconnect
	}
	if res.StatusCode == http.StatusForbidden && googleMissingScope(res.Header, raw) {
		return nil, ErrReconnect
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, ErrUpstream
	}
	return raw, nil
}

func dialGoogleAPI(ctx context.Context, _, addr string) (net.Conn, error) {
	host, port, splitErr := net.SplitHostPort(addr)
	if splitErr != nil {
		return nil, ErrAllow
	}
	if host == googleIMAP || host == googleSMTP {
		return nil, ErrAllow
	}
	return googleTCP(ctx, host, port)
}

var sharedGoogleAPITransport = &http.Transport{
	Proxy:               nil,
	MaxIdleConns:        32,
	MaxIdleConnsPerHost: 16,
	IdleConnTimeout:     60 * time.Second,
	TLSHandshakeTimeout: 10 * time.Second,
	ForceAttemptHTTP2:   true,
	TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
	DialContext:         dialGoogleAPI,
}

func googleMissingScope(hdr http.Header, body []byte) bool {
	if auth := strings.ToLower(hdr.Get("WWW-Authenticate")); strings.Contains(auth, "insufficient_scope") || strings.Contains(auth, "invalid_token") {
		return true
	}
	lower := strings.ToLower(string(body))
	for _, marker := range []string{
		"insufficientpermissions",
		"access_token_scope_insufficient",
		"insufficient permission",
		"insufficient_scope",
		"insufficient authentication scopes",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// ServeGoogleAPIForTest points Gmail, Calendar, Drive, Docs, and Sheets API dials at h.
// The returned function lists host:port values the dial saw, including a
// refused IMAP or SMTP attempt. Production dials stay in place after the test.
func ServeGoogleAPIForTest(t *testing.T, h http.Handler) func() []string {
	t.Helper()
	cert, pool := testCert(t, googleGmailAPI, googleCalendarAPI, googleSheetsAPI, googleDocsAPI)
	ts := httptest.NewUnstartedServer(h)
	ts.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	ts.StartTLS()
	var mu sync.Mutex
	var hosts []string
	prevDial, prevRoots := googleDial, googleRoots
	googleRoots = pool
	googleDial = func(ctx context.Context, host, port string) (net.Conn, error) {
		mu.Lock()
		hosts = append(hosts, host+":"+port)
		mu.Unlock()
		if port != "443" || (host != googleGmailAPI && host != googleCalendarAPI && host != googleSheetsAPI && host != googleDocsAPI) {
			return nil, ErrAllow
		}
		var d net.Dialer
		return d.DialContext(ctx, "tcp", ts.Listener.Addr().String())
	}
	t.Cleanup(func() {
		googleDial = prevDial
		googleRoots = prevRoots
		ts.Close()
	})
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), hosts...)
	}
}
