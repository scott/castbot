package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	maxTranscribeAudioBytes = 3 << 20 // 3 MiB hard cap for short voice clips
	maxTranscribeDuration   = 60      // 60 seconds max clip duration
	maxTranscribeTextRunes  = 8000
	transcribeRateLimit     = 12
	transcribeRateWindow    = time.Minute
	transcribeTimeout       = 30 * time.Second
	defaultOpenAIWhisperURL = "https://api.openai.com/v1/audio/transcriptions"
	defaultWhisperModel     = "whisper-1"
)

// SetWhisperURL configures an optional local OpenAI-compatible Whisper endpoint
// (for example http://127.0.0.1:8085 or http://127.0.0.1:8085/v1/audio/transcriptions).
func (s *Server) SetWhisperURL(raw string) {
	s.mu.Lock()
	s.whisperURL = normalizeWhisperEndpoint(raw)
	s.mu.Unlock()
}

// SetTranscribeClient overrides the HTTP client and optional endpoint URL used
// by transcription requests in tests.
func (s *Server) SetTranscribeClient(client *http.Client, endpoint string) {
	s.mu.Lock()
	s.transcribeHTTP = client
	if endpoint != "" {
		s.transcribeURL = endpoint
	}
	s.mu.Unlock()
}

func normalizeWhisperEndpoint(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	path := strings.TrimRight(u.Path, "/")
	if path == "" {
		u.Path = "/v1/audio/transcriptions"
	} else if !strings.HasSuffix(path, "/audio/transcriptions") {
		u.Path = path + "/v1/audio/transcriptions"
	}
	return u.String()
}

func (s *Server) transcribeTarget(ctx context.Context, userID string) (endpoint, apiKey string, ok bool) {
	s.mu.Lock()
	override := s.transcribeURL
	local := s.whisperURL
	s.mu.Unlock()

	if local != "" {
		return local, "", true
	}
	if slot, found := slotForModel("openai/gpt-5"); found {
		_, val, _ := s.accountVault(ctx, userID, []string{slot.ID, slot.Manifest})
		val = strings.TrimSpace(val)
		if val == "" {
			val = strings.TrimSpace(providerEnv(slot.Manifest))
		}
		if val != "" {
			if override != "" {
				return override, val, true
			}
			return defaultOpenAIWhisperURL, val, true
		}
	}
	return "", "", false
}

func (s *Server) canTranscribe(ctx context.Context, userID string) bool {
	_, _, ok := s.transcribeTarget(ctx, userID)
	return ok
}

func (s *Server) allowTranscribeRate(userID string) (bool, int) {
	now := s.store.Now()
	cutoff := now.Add(-transcribeRateWindow)
	s.transcribeMu.Lock()
	defer s.transcribeMu.Unlock()
	if s.transcribeByUser == nil {
		s.transcribeByUser = map[string][]time.Time{}
	}
	if len(s.transcribeByUser) > 1000 {
		for k, times := range s.transcribeByUser {
			if kept := trimWindow(times, cutoff); len(kept) == 0 {
				delete(s.transcribeByUser, k)
			} else {
				s.transcribeByUser[k] = kept
			}
		}
	}
	kept := trimWindow(s.transcribeByUser[userID], cutoff)
	if len(kept) >= transcribeRateLimit {
		s.transcribeByUser[userID] = kept
		wait := int(kept[0].Add(transcribeRateWindow).Sub(now).Seconds()) + 1
		if wait < 1 {
			wait = 1
		}
		return false, wait
	}
	s.transcribeByUser[userID] = append(kept, now)
	return true, 0
}

// postAgentTranscribe accepts a short audio clip for an owner's agent chat
// composer, proxies it in memory to the configured transcription provider, and
// returns {"text": "..."}. Audio is never written to disk or SQLite.
func (s *Server) postAgentTranscribe(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	// Owner-only: returns 404 for other users and shared-bot grantees.
	if _, err := s.store.GetAgent(r.Context(), user.ID, r.PathValue("id")); s.missing(w, err) {
		return
	}
	s.handleTranscribe(w, r, user.ID)
}

// postGroupTranscribe accepts a short audio clip for a group member's composer,
// using only that caller's own configured transcription provider or local Whisper.
func (s *Server) postGroupTranscribe(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if _, err := s.store.GroupAccess(r.Context(), user.ID, r.PathValue("id")); s.missing(w, err) {
		return
	}
	s.handleTranscribe(w, r, user.ID)
}

func (s *Server) handleTranscribe(w http.ResponseWriter, r *http.Request, userID string) {
	if allowed, retry := s.allowTranscribeRate(userID); !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(retry))
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many dictation requests. Try again in a moment."})
		return
	}
	endpoint, apiKey, ok := s.transcribeTarget(r.Context(), userID)
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Voice transcription is not configured."})
		return
	}
	if err := r.ParseMultipartForm(maxTranscribeAudioBytes + (64 << 10)); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "Audio clip is too large (max 3 MiB)."})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid audio upload."})
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	if rawDur := strings.TrimSpace(r.FormValue("duration_sec")); rawDur != "" {
		dur, err := strconv.Atoi(rawDur)
		if err != nil || dur < 0 || dur > maxTranscribeDuration {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Audio clip exceeds the 60-second limit."})
			return
		}
	}
	file, hdr, err := r.FormFile("audio")
	if err != nil || file == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Missing audio clip."})
		return
	}
	defer file.Close()

	audioBytes, err := io.ReadAll(io.LimitReader(file, maxTranscribeAudioBytes+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Could not read audio clip."})
		return
	}
	if len(audioBytes) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Audio clip is empty."})
		return
	}
	if len(audioBytes) > maxTranscribeAudioBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "Audio clip is too large (max 3 MiB)."})
		return
	}

	mediaType, ext, valid := normalizeAudioMIME(hdr.Header.Get("Content-Type"), audioBytes)
	if !valid {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Unsupported audio format."})
		return
	}

	text, err := s.proxyTranscribe(r.Context(), endpoint, apiKey, audioBytes, mediaType, ext)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Transcription failed. Try again."})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"text": clipRunes(strings.TrimSpace(text), maxTranscribeTextRunes),
	})
}

func normalizeAudioMIME(rawHeader string, sniff []byte) (mediaType, ext string, ok bool) {
	mt := ""
	if rawHeader != "" {
		if parsed, _, err := mime.ParseMediaType(rawHeader); err == nil {
			mt = strings.ToLower(strings.TrimSpace(parsed))
		}
	}
	if mt == "" || mt == "application/octet-stream" {
		mt = strings.ToLower(http.DetectContentType(sniff))
		if semi := strings.IndexByte(mt, ';'); semi >= 0 {
			mt = strings.TrimSpace(mt[:semi])
		}
	}
	switch mt {
	case "audio/webm", "video/webm":
		return "audio/webm", ".webm", true
	case "audio/ogg", "application/ogg":
		return "audio/ogg", ".ogg", true
	case "audio/mp4", "audio/m4a", "audio/x-m4a":
		return "audio/mp4", ".m4a", true
	case "audio/mpeg", "audio/mp3":
		return "audio/mpeg", ".mp3", true
	case "audio/wav", "audio/x-wav", "audio/wave":
		return "audio/wav", ".wav", true
	case "audio/flac":
		return "audio/flac", ".flac", true
	default:
		return "", "", false
	}
}

func (s *Server) proxyTranscribe(ctx context.Context, endpoint, apiKey string, audio []byte, mediaType, ext string) (string, error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if err := mw.WriteField("model", defaultWhisperModel); err != nil {
		return "", err
	}
	if err := mw.WriteField("response_format", "json"); err != nil {
		return "", err
	}
	partHdr := make(textproto.MIMEHeader)
	partHdr.Set("Content-Disposition", `form-data; name="file"; filename="clip`+ext+`"`)
	partHdr.Set("Content-Type", mediaType)
	part, err := mw.CreatePart(partHdr)
	if err != nil {
		return "", err
	}
	if _, err := part.Write(audio); err != nil {
		return "", err
	}
	if err := mw.Close(); err != nil {
		return "", err
	}

	callCtx, cancel := context.WithTimeout(ctx, transcribeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, endpoint, &body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}

	s.mu.Lock()
	client := s.transcribeHTTP
	s.mu.Unlock()
	if client == nil {
		client = &http.Client{
			Timeout: transcribeTimeout + 2*time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return "", errors.New("upstream transcription error")
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 256<<10))
	if err != nil {
		return "", err
	}
	var out struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	return out.Text, nil
}
