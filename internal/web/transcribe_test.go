package web

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"
)

func buildAudioMultipart(t *testing.T, csrf, contentType, duration string, audio []byte) (string, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if csrf != "" {
		_ = mw.WriteField("csrf", csrf)
	}
	if duration != "" {
		_ = mw.WriteField("duration_sec", duration)
	}
	if audio != nil {
		h := make(textproto.MIMEHeader)
		h.Set("Content-Disposition", `form-data; name="audio"; filename="clip.webm"`)
		if contentType != "" {
			h.Set("Content-Type", contentType)
		}
		p, err := mw.CreatePart(h)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = p.Write(audio)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.String(), mw.FormDataContentType()
}

func TestVoiceDictationMarkupAndTranscribeAuthzAndLimits(t *testing.T) {
	clearServerProviderKeys(t)
	h := newHarness(t)
	owner, _ := h.account("voice-owner@example.com", "Ada", "correct-horse-1")
	grantee := acceptMember(t, h, owner, "voice-grantee@example.com", "Bea", "correct-horse-1")
	outsider, _ := h.account("voice-outsider@example.com", "Cal", "correct-horse-1")
	agent := seedCaller(t, h, owner, "Scout")
	agent2 := seedCaller(t, h, owner, "Helper")
	if err := h.st.ShareAgent(context.Background(), owner.ID, agent.ID, grantee.ID); err != nil {
		t.Fatal(err)
	}
	group, err := h.st.CreateGroup(context.Background(), owner.ID, "Voice Room", []string{agent.ID, agent2.ID}, []string{grantee.ID})
	if err != nil {
		t.Fatal(err)
	}
	ip := "203.0.113.245:1"

	// Mock local Whisper endpoint.
	var gotAudio []byte
	var gotAuth string
	whisper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if r.URL.Path != "/v1/audio/transcriptions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f, _, err := r.FormFile("file")
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		defer f.Close()
		gotAudio, _ = io.ReadAll(f)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"text":"Deploy the staging build after tests pass"}`))
	}))
	defer whisper.Close()

	// Before Whisper or OpenAI key is configured, button exists without data-transcribe-url and endpoint returns 503.
	useSession(t, h, owner.ID, ip)
	code, agentHTML, _ := h.do(http.MethodGet, "/agents/"+agent.ID, "", ip, nil)
	if code != http.StatusOK || !strings.Contains(agentHTML, `data-voice-btn`) || !strings.Contains(agentHTML, `aria-label="Dictate message"`) {
		t.Fatalf("agent chat missing voice button: %d", code)
	}
	if strings.Contains(agentHTML, `data-transcribe-url=`) {
		t.Fatal("unexpected data-transcribe-url when no provider configured")
	}

	rawBody, ct := buildAudioMultipart(t, h.csrf, "audio/webm", "5", []byte("webm-demo-audio-bytes"))
	code, _, _ = h.do(http.MethodPost, "/agents/"+agent.ID+"/transcribe", rawBody, ip, map[string]string{"Content-Type": ct})
	if code != http.StatusServiceUnavailable {
		t.Fatalf("transcribe without provider = %d, want 503", code)
	}

	// Configure local Whisper endpoint and verify agent + group composers expose data-transcribe-url.
	h.srv.SetWhisperURL(whisper.URL)
	code, agentHTML, _ = h.do(http.MethodGet, "/agents/"+agent.ID, "", ip, nil)
	if code != http.StatusOK || !strings.Contains(agentHTML, `data-transcribe-url="/agents/`+agent.ID+`/transcribe"`) {
		t.Fatalf("agent chat missing data-transcribe-url: %d", code)
	}
	code, groupHTML, _ := h.do(http.MethodGet, "/groups/"+group.ID, "", ip, nil)
	if code != http.StatusOK || !strings.Contains(groupHTML, `data-transcribe-url="/groups/`+group.ID+`/transcribe"`) {
		t.Fatalf("group chat missing data-transcribe-url: %d", code)
	}

	// CSRF required.
	noCSRFBody, ct := buildAudioMultipart(t, "", "audio/webm", "5", []byte("webm-demo"))
	code, _, _ = h.do(http.MethodPost, "/agents/"+agent.ID+"/transcribe", noCSRFBody, ip, map[string]string{"Content-Type": ct})
	if code != http.StatusForbidden {
		t.Fatalf("transcribe without csrf = %d, want 403", code)
	}

	// Unsupported MIME rejected with 400.
	badMIME, ct := buildAudioMultipart(t, h.csrf, "text/plain", "5", []byte("not audio"))
	code, _, _ = h.do(http.MethodPost, "/agents/"+agent.ID+"/transcribe", badMIME, ip, map[string]string{"Content-Type": ct})
	if code != http.StatusBadRequest {
		t.Fatalf("bad mime = %d, want 400", code)
	}

	// Exceeding 60-second cap rejected with 400.
	longClip, ct := buildAudioMultipart(t, h.csrf, "audio/webm", "95", []byte("webm-demo"))
	code, _, _ = h.do(http.MethodPost, "/agents/"+agent.ID+"/transcribe", longClip, ip, map[string]string{"Content-Type": ct})
	if code != http.StatusBadRequest {
		t.Fatalf("duration > 60s = %d, want 400", code)
	}

	// Exceeding 3 MiB clip cap rejected with 413.
	hugeClip, ct := buildAudioMultipart(t, h.csrf, "audio/webm", "10", bytes.Repeat([]byte("A"), (3<<20)+1024))
	code, _, _ = h.do(http.MethodPost, "/agents/"+agent.ID+"/transcribe", hugeClip, ip, map[string]string{"Content-Type": ct})
	if code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize clip = %d, want 413", code)
	}

	// Valid short clip succeeds and returns JSON transcript.
	validBody, ct := buildAudioMultipart(t, h.csrf, "audio/webm", "4", []byte("webm-demo-audio-bytes"))
	code, respBody, _ := h.do(http.MethodPost, "/agents/"+agent.ID+"/transcribe", validBody, ip, map[string]string{"Content-Type": ct})
	if code != http.StatusOK || !strings.Contains(respBody, "Deploy the staging build after tests pass") || string(gotAudio) != "webm-demo-audio-bytes" || gotAuth != "" {
		t.Fatalf("valid transcribe = %d body=%s gotAudio=%q auth=%q", code, respBody, string(gotAudio), gotAuth)
	}

	// Authorization: shared-bot grantee and outsider get 404 on owner's agent transcribe endpoint.
	useSession(t, h, grantee.ID, "203.0.113.246:1")
	code, sharedHTML, _ := h.do(http.MethodGet, "/agents/"+agent.ID, "", "203.0.113.246:1", nil)
	if code != http.StatusOK || strings.Contains(sharedHTML, `data-transcribe-url=`) {
		t.Fatalf("shared-bot composer exposed owner transcribe URL: %d", code)
	}
	gBody, ct := buildAudioMultipart(t, h.csrf, "audio/webm", "4", []byte("grantee-audio"))
	code, _, _ = h.do(http.MethodPost, "/agents/"+agent.ID+"/transcribe", gBody, "203.0.113.246:1", map[string]string{"Content-Type": ct})
	if code != http.StatusNotFound {
		t.Fatalf("grantee POST agent transcribe = %d, want 404", code)
	}

	useSession(t, h, outsider.ID, "203.0.113.247:1")
	oBody, ct := buildAudioMultipart(t, h.csrf, "audio/webm", "4", []byte("outsider-audio"))
	code, _, _ = h.do(http.MethodPost, "/agents/"+agent.ID+"/transcribe", oBody, "203.0.113.247:1", map[string]string{"Content-Type": ct})
	if code != http.StatusNotFound {
		t.Fatalf("outsider POST agent transcribe = %d, want 404", code)
	}
	code, _, _ = h.do(http.MethodPost, "/groups/"+group.ID+"/transcribe", oBody, "203.0.113.247:1", map[string]string{"Content-Type": ct})
	if code != http.StatusNotFound {
		t.Fatalf("outsider POST group transcribe = %d, want 404", code)
	}

	// Rate limiting enforces 429 after transcribeRateLimit requests per minute.
	useSession(t, h, owner.ID, ip)
	hit429 := false
	for i := 0; i < transcribeRateLimit+3; i++ {
		b, c := buildAudioMultipart(t, h.csrf, "audio/webm", "2", []byte("short"))
		st, _, _ := h.do(http.MethodPost, "/agents/"+agent.ID+"/transcribe", b, ip, map[string]string{"Content-Type": c})
		if st == http.StatusTooManyRequests {
			hit429 = true
			break
		}
	}
	if !hit429 {
		t.Fatal("expected 429 rate limit on transcribe endpoint")
	}
}
