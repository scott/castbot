package connect

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

const (
	googleSheetsReadMaxRows  = 200
	googleSheetsReadMaxCols  = 50
	googleSheetsWriteMaxRows = 50
	googleSheetsWriteMaxCols = 30
	googleSheetsCellMaxLen   = 1000
)

func googleSheetsRead(ctx context.Context, args map[string]any) ([]byte, error) {
	if !OAuthGrant(ctx) {
		return nil, ErrReconnect
	}
	sheetID, ok := argString(args, "spreadsheet_id")
	if !ok {
		return nil, ErrBad
	}
	sheetID, ok = googleDriveID(sheetID)
	if !ok {
		return nil, ErrBad
	}
	rng, ok := argString(args, "range")
	if !ok || !validSheetRange(rng) {
		return nil, ErrBad
	}
	readURL := "https://" + googleSheetsAPI + "/v4/spreadsheets/" + url.PathEscape(sheetID) + "/values/" + url.PathEscape(rng) + "?majorDimension=ROWS"
	raw, err := googleAPI(ctx, http.MethodGet, readURL, "", nil)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Range  string  `json:"range"`
		Values [][]any `json:"values"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return nil, ErrUpstream
	}
	truncated := false
	rows := make([][]string, 0, minInt(len(resp.Values), googleSheetsReadMaxRows))
	totalChars := 0
	for i, rawRow := range resp.Values {
		if i >= googleSheetsReadMaxRows {
			truncated = true
			break
		}
		if len(rawRow) > googleSheetsReadMaxCols {
			truncated = true
			rawRow = rawRow[:googleSheetsReadMaxCols]
		}
		row := make([]string, len(rawRow))
		for j, cell := range rawRow {
			val := clipText(formatSheetCell(cell), googleSheetsCellMaxLen)
			totalChars += len(val)
			row[j] = val
		}
		if totalChars > googleTextCap {
			truncated = true
			break
		}
		rows = append(rows, row)
	}
	secret, _ := VaultFrom(ctx)
	return googleJSON(secret, map[string]any{
		"spreadsheet_id": sheetID,
		"range":          clipText(resp.Range, 160),
		"row_count":      len(rows),
		"truncated":      truncated,
		"values":         rows,
	})
}

func googleSheetsAppend(ctx context.Context, args map[string]any) ([]byte, error) {
	if !OAuthGrant(ctx) {
		return nil, ErrReconnect
	}
	sheetID, rng, values, err := parseSheetWriteArgs(ctx, args)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(map[string]any{
		"majorDimension": "ROWS",
		"values":         values,
	})
	if err != nil {
		return nil, ErrBad
	}
	appendURL := "https://" + googleSheetsAPI + "/v4/spreadsheets/" + url.PathEscape(sheetID) + "/values/" + url.PathEscape(rng) + ":append?valueInputOption=USER_ENTERED&insertDataOption=INSERT_ROWS"
	raw, err := googleAPI(ctx, http.MethodPost, appendURL, "application/json", body)
	if err != nil {
		return nil, err
	}
	var resp struct {
		SpreadsheetID string `json:"spreadsheetId"`
		Updates       struct {
			UpdatedRange string `json:"updatedRange"`
			UpdatedRows  int    `json:"updatedRows"`
			UpdatedCells int    `json:"updatedCells"`
		} `json:"updates"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return nil, ErrUpstream
	}
	secret, _ := VaultFrom(ctx)
	return googleJSON(secret, map[string]any{
		"spreadsheet_id": sheetID,
		"updated_range":  clipText(resp.Updates.UpdatedRange, 160),
		"updated_rows":   resp.Updates.UpdatedRows,
		"updated_cells":  resp.Updates.UpdatedCells,
		"appended":       true,
	})
}

func googleSheetsUpdate(ctx context.Context, args map[string]any) ([]byte, error) {
	if !OAuthGrant(ctx) {
		return nil, ErrReconnect
	}
	sheetID, rng, values, err := parseSheetWriteArgs(ctx, args)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(map[string]any{
		"majorDimension": "ROWS",
		"values":         values,
	})
	if err != nil {
		return nil, ErrBad
	}
	updateURL := "https://" + googleSheetsAPI + "/v4/spreadsheets/" + url.PathEscape(sheetID) + "/values/" + url.PathEscape(rng) + "?valueInputOption=USER_ENTERED"
	raw, err := googleAPI(ctx, http.MethodPut, updateURL, "application/json", body)
	if err != nil {
		return nil, err
	}
	var resp struct {
		SpreadsheetID string `json:"spreadsheetId"`
		UpdatedRange  string `json:"updatedRange"`
		UpdatedRows   int    `json:"updatedRows"`
		UpdatedCells  int    `json:"updatedCells"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return nil, ErrUpstream
	}
	secret, _ := VaultFrom(ctx)
	return googleJSON(secret, map[string]any{
		"spreadsheet_id": sheetID,
		"updated_range":  clipText(resp.UpdatedRange, 160),
		"updated_rows":   resp.UpdatedRows,
		"updated_cells":  resp.UpdatedCells,
		"updated":        true,
	})
}

func parseSheetWriteArgs(ctx context.Context, args map[string]any) (string, string, [][]any, error) {
	sheetID, ok := argString(args, "spreadsheet_id")
	if !ok {
		return "", "", nil, ErrBad
	}
	sheetID, ok = googleDriveID(sheetID)
	if !ok {
		return "", "", nil, ErrBad
	}
	rng, ok := argString(args, "range")
	if !ok || !validSheetRange(rng) {
		return "", "", nil, ErrBad
	}
	rows, err := parseSheetRows(args["rows"])
	if err != nil {
		return "", "", nil, ErrBad
	}
	secret, _ := VaultFrom(ctx)
	if secret != "" {
		for _, row := range rows {
			for _, cell := range row {
				if strings.Contains(formatSheetCell(cell), secret) {
					return "", "", nil, ErrBad
				}
			}
		}
	}
	return sheetID, rng, rows, nil
}

func parseSheetRows(raw any) ([][]any, error) {
	if raw == nil {
		return nil, ErrBad
	}
	var decoded [][]any
	switch v := raw.(type) {
	case string:
		if strings.TrimSpace(v) == "" || len(v) > googleTextCap {
			return nil, ErrBad
		}
		if err := json.Unmarshal([]byte(v), &decoded); err != nil {
			return nil, ErrBad
		}
	case []any:
		decoded = make([][]any, len(v))
		for i, item := range v {
			row, ok := item.([]any)
			if !ok {
				return nil, ErrBad
			}
			decoded[i] = row
		}
	case [][]any:
		decoded = v
	default:
		return nil, ErrBad
	}
	if len(decoded) == 0 || len(decoded) > googleSheetsWriteMaxRows {
		return nil, ErrBad
	}
	out := make([][]any, len(decoded))
	totalChars := 0
	for i, row := range decoded {
		if len(row) == 0 || len(row) > googleSheetsWriteMaxCols {
			return nil, ErrBad
		}
		cleanRow := make([]any, len(row))
		for j, cell := range row {
			switch c := cell.(type) {
			case string:
				if len(c) > googleSheetsCellMaxLen || strings.ContainsRune(c, '\x00') {
					return nil, ErrBad
				}
				totalChars += len(c)
				cleanRow[j] = c
			case float64, int, int64, bool:
				totalChars += 16
				cleanRow[j] = c
			case nil:
				cleanRow[j] = ""
			default:
				return nil, ErrBad
			}
		}
		if totalChars > googleTextCap {
			return nil, ErrBad
		}
		out[i] = cleanRow
	}
	return out, nil
}

func validSheetRange(rng string) bool {
	rng = strings.TrimSpace(rng)
	if rng == "" || len(rng) > 120 {
		return false
	}
	if strings.Contains(rng, "..") || strings.ContainsAny(rng, "/\\?#\r\n\x00") {
		return false
	}
	return true
}

func formatSheetCell(v any) string {
	switch c := v.(type) {
	case nil:
		return ""
	case string:
		return c
	case float64, int, int64, bool:
		return fmt.Sprint(c)
	default:
		return ""
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
