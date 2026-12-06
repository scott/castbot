package risk

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestJudgeLowOnlyWhenRulesAreAmbiguous(t *testing.T) {
	var hits int
	var sawBody string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer judge-owner-key" {
			t.Errorf("auth %q", r.Header.Get("Authorization"))
		}
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		sawBody = string(body)
		if strings.Contains(sawBody, "judge-owner-key") || strings.Contains(sawBody, `"tools"`) {
			t.Errorf("request %s", sawBody)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"risk\":\"low\",\"reason\":\"local script\"}"}}]}`)
	}))
	defer ts.Close()
	judge := ModelJudge{Endpoint: ts.URL + "/v1/chat/completions", APIModel: "demo", Key: "judge-owner-key"}
	low := DecideWith(context.Background(), Call{Tool: "bash", Args: "python workspace-marker.py"}, judge)
	if low.Verdict != Low || low.Source != SourceModel || low.Reason != "local script" || strings.Contains(low.Reason, "workspace-marker") {
		t.Fatalf("%#v", low)
	}
	if hits != 1 || !strings.Contains(sawBody, "python workspace-marker.py") || !strings.Contains(sawBody, `"response_format"`) {
		t.Fatalf("hits %d body %s", hits, sawBody)
	}
	high := DecideWith(context.Background(), Call{Tool: "bash", Args: "rm -rf /tmp/demo"}, judge)
	if high.Verdict != High || high.Source != SourceRule || hits != 1 {
		t.Fatalf("rules %#v hits %d", high, hits)
	}
}

func TestJudgeFailClosed(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"risk\":\"low\",\"reason\":\"local script\"}"}}]}`)
	}))
	defer ts.Close()
	judge := ModelJudge{Endpoint: ts.URL + "/v1/chat/completions", APIModel: "demo", Key: "judge-owner-key"}
	call := Call{Tool: "bash", Args: "python workspace-marker.py"}
	got := DecideWith(context.Background(), call, judge)
	if got.Verdict != Ambiguous || got.Source != SourceRule {
		t.Fatalf("status %#v", got)
	}
	okServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"risk\":\"maybe\",\"reason\":\"local script\"}"}}]}`)
	}))
	defer okServer.Close()
	judge.Endpoint = okServer.URL + "/v1/chat/completions"
	if got = DecideWith(context.Background(), call, judge); got.Verdict != Ambiguous {
		t.Fatalf("maybe %#v", got)
	}
	copied := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"risk\":\"low\",\"reason\":\"python workspace-marker.py\"}"}}]}`)
	}))
	defer copied.Close()
	judge.Endpoint = copied.URL + "/v1/chat/completions"
	if got = DecideWith(context.Background(), call, judge); got.Verdict != Ambiguous || strings.Contains(got.Reason, "workspace-marker") {
		t.Fatalf("copied %#v", got)
	}
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"risk\":\"low\",\"reason\":\"local script\"}"}}]}`)
	}))
	defer slow.Close()
	judge.Endpoint = slow.URL + "/v1/chat/completions"
	judge.Client = &http.Client{Timeout: 30 * time.Millisecond}
	if got = DecideWith(context.Background(), call, judge); got.Verdict != Ambiguous {
		t.Fatalf("timeout %#v", got)
	}
	if got = DecideWith(context.Background(), call, nil); got.Verdict != Ambiguous {
		t.Fatalf("nil %#v", got)
	}
}

func TestJudgeAcceptsASentenceReason(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"risk\":\"low\",\"reason\":\"Lists files.\"}"}}]}`)
	}))
	defer ts.Close()
	judge := ModelJudge{Endpoint: ts.URL + "/v1/chat/completions", APIModel: "demo", Key: "judge-owner-key"}
	got := DecideWith(context.Background(), Call{Tool: "bash", Args: "python workspace-marker.py"}, judge)
	if got.Verdict != Low || got.Source != SourceModel || got.Reason != "Lists files." || strings.Contains(got.Reason, "workspace-marker") {
		t.Fatalf("%#v", got)
	}
}

func TestJudgeReadsAContentArray(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":[{"type":"text","text":"{\"risk\":\"low\",\"reason\":\"Lists files.\"}"}]}}]}`)
	}))
	defer ts.Close()
	judge := ModelJudge{Endpoint: ts.URL + "/v1/chat/completions", APIModel: "demo", Key: "judge-owner-key"}
	got := DecideWith(context.Background(), Call{Tool: "bash", Args: "python workspace-marker.py"}, judge)
	if got.Verdict != Low || got.Source != SourceModel || got.Reason != "Lists files." {
		t.Fatalf("%#v", got)
	}
}

func TestJudgeRetriesWithoutResponseFormat(t *testing.T) {
	var hits int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if hits == 1 {
			if !strings.Contains(string(body), `"response_format"`) {
				t.Errorf("first %s", body)
			}
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if strings.Contains(string(body), `"response_format"`) {
			t.Errorf("retry %s", body)
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"risk\":\"low\",\"reason\":\"Lists files.\"}"}}]}`)
	}))
	defer ts.Close()
	judge := ModelJudge{Endpoint: ts.URL + "/v1/chat/completions", APIModel: "demo", Key: "judge-owner-key"}
	got := DecideWith(context.Background(), Call{Tool: "bash", Args: "python workspace-marker.py"}, judge)
	if hits != 2 || got.Verdict != Low || got.Source != SourceModel || got.Reason != "Lists files." {
		t.Fatalf("hits %d %#v", hits, got)
	}
}

func TestJudgeKeepsASentenceAfterDroppingOtherMarks(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "{\"choices\":[{\"message\":{\"content\":\"{\\\"risk\\\":\\\"low\\\",\\\"reason\\\":\\\"Lists files \\u2014 locally.\\\"}\"}}]}")
	}))
	defer ts.Close()
	judge := ModelJudge{Endpoint: ts.URL + "/v1/chat/completions", APIModel: "demo", Key: "judge-owner-key"}
	got := DecideWith(context.Background(), Call{Tool: "bash", Args: "python workspace-marker.py"}, judge)
	if got.Verdict != Low || got.Reason != "Lists files locally." || strings.Contains(got.Reason, "workspace-marker") {
		t.Fatalf("%#v", got)
	}
}
