package connect

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
)

const (
	googleDriveListDefault = 20
	googleDriveListMax     = 50
	googleDocMime          = "application/vnd.google-apps.document"
	googleSheetMime        = "application/vnd.google-apps.spreadsheet"
)

type googleDriveFile struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	MimeType     string `json:"mime_type"`
	ModifiedTime string `json:"modified_time,omitempty"`
	Size         string `json:"size,omitempty"`
	WebViewLink  string `json:"web_view_link,omitempty"`
}

func googleDriveList(ctx context.Context, args map[string]any) ([]byte, error) {
	if !OAuthGrant(ctx) {
		return nil, ErrReconnect
	}
	limit, err := googleLimit(args, "limit", googleDriveListDefault, googleDriveListMax)
	if err != nil {
		return nil, err
	}
	clauses := []string{"trashed = false"}
	if rawQ, ok := argString(args, "query"); ok && rawQ != "" {
		if len(rawQ) > 200 || strings.ContainsAny(rawQ, "\r\n\x00") {
			return nil, ErrBad
		}
		clauses = append(clauses, "name contains '"+googleDriveQueryEscape(rawQ)+"'")
	}
	if rawMime, ok := argString(args, "mime_type"); ok && rawMime != "" {
		if !validGoogleMime(rawMime) {
			return nil, ErrBad
		}
		clauses = append(clauses, "mimeType = '"+rawMime+"'")
	}
	q := url.Values{}
	q.Set("pageSize", itoa(limit))
	q.Set("fields", "files(id,name,mimeType,modifiedTime,size,webViewLink)")
	q.Set("orderBy", "modifiedTime desc")
	q.Set("q", strings.Join(clauses, " and "))
	raw, err := googleAPI(ctx, http.MethodGet, "https://"+googleDriveAPI+"/drive/v3/files?"+q.Encode(), "", nil)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Files []struct {
			ID           string `json:"id"`
			Name         string `json:"name"`
			MimeType     string `json:"mimeType"`
			ModifiedTime string `json:"modifiedTime"`
			Size         string `json:"size"`
			WebViewLink  string `json:"webViewLink"`
		} `json:"files"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return nil, ErrUpstream
	}
	files := make([]googleDriveFile, 0, len(resp.Files))
	for _, f := range resp.Files {
		if len(files) >= limit {
			break
		}
		id, ok := googleDriveID(f.ID)
		if !ok {
			continue
		}
		files = append(files, googleDriveFile{
			ID:           id,
			Name:         clipText(f.Name, 300),
			MimeType:     clipText(f.MimeType, 120),
			ModifiedTime: clipText(f.ModifiedTime, 64),
			Size:         clipText(f.Size, 32),
			WebViewLink:  clipText(f.WebViewLink, 300),
		})
	}
	secret, _ := VaultFrom(ctx)
	return googleJSON(secret, map[string]any{"files": files})
}

func googleDriveRead(ctx context.Context, args map[string]any) ([]byte, error) {
	if !OAuthGrant(ctx) {
		return nil, ErrReconnect
	}
	id, ok := argString(args, "file_id")
	if !ok {
		return nil, ErrBad
	}
	id, ok = googleDriveID(id)
	if !ok {
		return nil, ErrBad
	}
	metaURL := "https://" + googleDriveAPI + "/drive/v3/files/" + url.PathEscape(id) + "?fields=id,name,mimeType,modifiedTime,size,webViewLink"
	rawMeta, err := googleAPI(ctx, http.MethodGet, metaURL, "", nil)
	if err != nil {
		return nil, err
	}
	var meta struct {
		ID           string `json:"id"`
		Name         string `json:"name"`
		MimeType     string `json:"mimeType"`
		ModifiedTime string `json:"modifiedTime"`
		Size         string `json:"size"`
		WebViewLink  string `json:"webViewLink"`
	}
	if json.Unmarshal(rawMeta, &meta) != nil {
		return nil, ErrUpstream
	}
	out := map[string]any{
		"id":            id,
		"name":          clipText(meta.Name, 300),
		"mime_type":     clipText(meta.MimeType, 120),
		"modified_time": clipText(meta.ModifiedTime, 64),
		"size":          clipText(meta.Size, 32),
		"web_view_link": clipText(meta.WebViewLink, 300),
	}
	switch {
	case meta.MimeType == googleDocMime:
		exportURL := "https://" + googleDriveAPI + "/drive/v3/files/" + url.PathEscape(id) + "/export?mimeType=text%2Fplain"
		rawText, err := googleAPIWithAccept(ctx, http.MethodGet, exportURL, "", "text/plain", nil)
		if err != nil {
			return nil, err
		}
		text, truncated := capDriveText(string(rawText))
		out["text"] = text
		out["truncated"] = truncated
	case isReadableDriveTextMime(meta.MimeType):
		mediaURL := "https://" + googleDriveAPI + "/drive/v3/files/" + url.PathEscape(id) + "?alt=media"
		rawText, err := googleAPIWithAccept(ctx, http.MethodGet, mediaURL, "", "text/plain, application/json, */*", nil)
		if err != nil {
			return nil, err
		}
		text, truncated := capDriveText(string(rawText))
		out["text"] = text
		out["truncated"] = truncated
	case meta.MimeType == googleSheetMime:
		out["note"] = "Use google_sheets_read with this spreadsheet_id and an A1 range to read cells."
	default:
		out["note"] = "Binary or non-text file metadata only."
	}
	secret, _ := VaultFrom(ctx)
	return googleJSON(secret, out)
}

func googleDriveCreateDoc(ctx context.Context, args map[string]any) ([]byte, error) {
	if !OAuthGrant(ctx) {
		return nil, ErrReconnect
	}
	title, ok := argString(args, "title")
	if !ok || title == "" || len(title) > 200 || strings.ContainsAny(title, "\r\n\x00") {
		return nil, ErrBad
	}
	content, _ := argString(args, "content")
	if len(content) > googleTextCap || strings.ContainsRune(content, '\x00') {
		return nil, ErrBad
	}
	secret, _ := VaultFrom(ctx)
	if secret != "" && (strings.Contains(title, secret) || strings.Contains(content, secret)) {
		return nil, ErrBad
	}
	createBody, err := json.Marshal(map[string]string{"title": title})
	if err != nil {
		return nil, ErrBad
	}
	raw, err := googleAPI(ctx, http.MethodPost, "https://"+googleDocsAPI+"/v1/documents", "application/json", createBody)
	if err != nil {
		return nil, err
	}
	var created struct {
		DocumentID string `json:"documentId"`
		Title      string `json:"title"`
	}
	if json.Unmarshal(raw, &created) != nil {
		return nil, ErrUpstream
	}
	docID, ok := googleDriveID(created.DocumentID)
	if !ok {
		return nil, ErrUpstream
	}
	if content != "" {
		updateBody, err := json.Marshal(map[string]any{
			"requests": []map[string]any{
				{
					"insertText": map[string]any{
						"location": map[string]int{"index": 1},
						"text":     content,
					},
				},
			},
		})
		if err != nil {
			return nil, ErrBad
		}
		updateURL := "https://" + googleDocsAPI + "/v1/documents/" + url.PathEscape(docID) + ":batchUpdate"
		if _, err := googleAPI(ctx, http.MethodPost, updateURL, "application/json", updateBody); err != nil {
			return nil, err
		}
	}
	return googleJSON(secret, map[string]any{
		"document_id": docID,
		"title":       clipText(title, 200),
		"url":         "https://docs.google.com/document/d/" + docID + "/edit",
		"created":     true,
	})
}

func googleDriveID(id string) (string, bool) {
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 128 {
		return "", false
	}
	for _, r := range id {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' && r != '-' {
			return "", false
		}
	}
	return id, true
}

func googleDriveQueryEscape(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `'`, `\'`)
	return s
}

func validGoogleMime(m string) bool {
	if len(m) < 3 || len(m) > 120 || !strings.Contains(m, "/") {
		return false
	}
	for _, r := range m {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '/' && r != '.' && r != '-' && r != '+' {
			return false
		}
	}
	return true
}

func isReadableDriveTextMime(mime string) bool {
	lower := strings.ToLower(strings.TrimSpace(mime))
	if strings.HasPrefix(lower, "text/") {
		return true
	}
	switch lower {
	case "application/json", "application/xml", "application/x-yaml", "application/yaml":
		return true
	default:
		return false
	}
}

func capDriveText(s string) (string, bool) {
	if len(s) <= googleTextCap {
		return s, false
	}
	return clipText(s, googleTextCap), true
}
