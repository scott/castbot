package web

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scott/castbot/internal/bundle"
	"github.com/scott/castbot/internal/desktoptool"
	"github.com/scott/castbot/internal/host"
)

func TestMediumBrowserTierLiveControlHandbackAndVision(t *testing.T) {
	h, owner, ip := panelSession(t, "med-owner@example.com", "Alex Rivera")
	fake := host.NewFake()
	h.srv.SetHost(fake, "example.invalid/castbot-runtime:browser", "https://castbot.example")

	med := makeAgent(t, h.st, owner.ID, "Scout")
	if err := h.st.SetAgentSize(context.Background(), owner.ID, med.ID, host.MediumSize); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.PutBundle(context.Background(), owner.ID, med.ID, "1", "name: Scout\n", "Help with web tasks.\n"); err != nil {
		t.Fatal(err)
	}
	small := makeAgent(t, h.st, owner.ID, "Tiny")
	token := readyMachine(t, h, fake, med, "vm-med", "running")

	// Medium VM shows Browser tab, browser copy, and vision toggle.
	code, page, _ := h.do(http.MethodGet, "/agents/"+med.ID+"?panel=computer", "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("medium panel status %d", code)
	}
	for _, want := range []string{
		">Browser<",
		"Take control",
		"Give back",
		"Lightweight browser session on this agent.",
		"Redacted vision snapshots",
		"Allow vision snapshots",
		`aria-label="Expand browser"`,
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("medium browser panel missing %q", want)
		}
	}
	if strings.Contains(page, ">Computer<") {
		t.Fatal("medium browser panel must not label the tab Computer")
	}

	// Small VM still rejects browser endpoints with 404.
	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodGet, "/agents/" + small.ID + "/desktop/live", ""},
		{http.MethodPost, "/agents/" + small.ID + "/desktop/control", h.form(deskForm("take"))},
		{http.MethodPost, "/agents/" + small.ID + "/desktop/vision", h.form(url.Values{"enabled": {"1"}})},
	} {
		code, _, _ := h.do(tc.method, tc.path, tc.body, ip, nil)
		if code != http.StatusNotFound {
			t.Fatalf("small %s %s = %d, want 404", tc.method, tc.path, code)
		}
	}

	// Medium VM allows owner live websocket check, take/release control, and handback card.
	code, _, _ = h.do(http.MethodGet, "/agents/"+med.ID+"/desktop/live", "", ip, nil)
	if code != http.StatusBadRequest {
		t.Fatalf("medium live without upgrade = %d, want 400", code)
	}
	code, note, _ := h.do(http.MethodPost, "/agents/"+med.ID+"/desktop/control", h.form(deskForm("take")), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusOK || !strings.Contains(note, "You have the browser.") || !fake.DesktopHeld {
		t.Fatalf("medium take = %d held=%v note=%s", code, fake.DesktopHeld, note)
	}
	code, _, hdr := h.do(http.MethodPost, "/agents/"+med.ID+"/desktop/control", h.form(deskForm("release")), ip, nil)
	if code != http.StatusSeeOther || fake.DesktopHeld || !strings.Contains(hdr.Get("Location"), "desk=back") {
		t.Fatalf("medium release = %d held=%v loc=%s", code, fake.DesktopHeld, hdr.Get("Location"))
	}
	code, body := machinePost(t, h, ip, token, med.ID, "/desktop/handback", `{"url":"https://secret.example/login"}`)
	if code != http.StatusOK {
		t.Fatalf("medium handback = %d %s", code, body)
	}
	code, chat, _ := h.do(http.MethodGet, "/agents/"+med.ID, "", ip, nil)
	if code != http.StatusOK || !strings.Contains(chat, "The browser is yours") || !strings.Contains(chat, "Open the browser") || !strings.Contains(chat, "You gave the browser back.") || strings.Contains(chat, "secret.example") {
		t.Fatalf("medium handback card missing or leaked url")
	}

	// Vision snapshots toggle via /desktop/vision updates store and served bundle permission.
	pullBundleYAML := func() string {
		t.Helper()
		code, raw, _ := h.do(http.MethodGet, "/api/castlet/agents/"+med.ID+"/bundle", "", ip, map[string]string{"Authorization": "Bearer " + token})
		if code != http.StatusOK {
			t.Fatalf("pull bundle = %d", code)
		}
		dir := t.TempDir()
		if err := bundle.Install(dir, []byte(raw)); err != nil {
			t.Fatalf("install bundle: %v", err)
		}
		data, err := os.ReadFile(filepath.Join(dir, "agent.yaml"))
		if err != nil {
			t.Fatalf("read agent.yaml: %v", err)
		}
		return string(data)
	}
	if y := pullBundleYAML(); !strings.Contains(y, desktoptool.ToolVisionSnapshot+": deny") {
		t.Fatalf("expected default deny in bundle:\n%s", y)
	}

	code, _, hdr = h.do(http.MethodPost, "/agents/"+med.ID+"/desktop/vision", h.form(url.Values{"enabled": {"1"}}), ip, nil)
	if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "panel=computer") {
		t.Fatalf("enable vision = %d %s", code, hdr.Get("Location"))
	}
	if on, err := h.st.AgentVisionSnapshots(context.Background(), owner.ID, med.ID); err != nil || !on {
		t.Fatalf("vision flag not enabled: %v %v", on, err)
	}
	if y := pullBundleYAML(); !strings.Contains(y, desktoptool.ToolVisionSnapshot+": ask") {
		t.Fatalf("expected ask in bundle after opt-in:\n%s", y)
	}

	// Edit form shows vision toggle for Medium (checked) and hides it for Small.
	code, editBody, _ := h.do(http.MethodGet, "/agents/"+med.ID+"/edit", "", ip, nil)
	if code != http.StatusOK || !strings.Contains(editBody, `name="vision_snapshots" value="1" checked`) {
		t.Fatalf("medium edit missing checked vision toggle (%d)", code)
	}
	code, smallEdit, _ := h.do(http.MethodGet, "/agents/"+small.ID+"/edit", "", ip, nil)
	if code != http.StatusOK || strings.Contains(smallEdit, `name="vision_snapshots"`) {
		t.Fatalf("small edit should not show vision toggle (%d)", code)
	}

	// Authorization: another user cannot access browser live, control, or vision toggle.
	other, _ := h.account("med-other@example.com", "Blair Quinn", "correct-horse-1")
	useSession(t, h, other.ID, ip)
	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodGet, "/agents/" + med.ID + "?panel=computer", ""},
		{http.MethodGet, "/agents/" + med.ID + "/desktop/live", ""},
		{http.MethodPost, "/agents/" + med.ID + "/desktop/control", h.form(deskForm("take"))},
		{http.MethodPost, "/agents/" + med.ID + "/desktop/vision", h.form(url.Values{"enabled": {"0"}})},
	} {
		code, resp, _ := h.do(tc.method, tc.path, tc.body, ip, nil)
		if code != http.StatusNotFound || strings.Contains(resp, "Take control") || strings.Contains(resp, "vision") {
			t.Fatalf("other user %s %s = %d", tc.method, tc.path, code)
		}
	}

	// Authorization: shared workspace member cannot access browser live, control, or vision toggle.
	pip := acceptMember(t, h, owner, "med-pip@example.com", "Pip Lane", "correct-horse-1")
	if err := h.st.ShareAgent(context.Background(), owner.ID, med.ID, pip.ID); err != nil {
		t.Fatal(err)
	}
	useSession(t, h, pip.ID, ip)
	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodGet, "/agents/" + med.ID + "?panel=computer", ""},
		{http.MethodGet, "/agents/" + med.ID + "/desktop/live", ""},
		{http.MethodPost, "/agents/" + med.ID + "/desktop/control", h.form(deskForm("take"))},
		{http.MethodPost, "/agents/" + med.ID + "/desktop/vision", h.form(url.Values{"enabled": {"0"}})},
	} {
		code, resp, _ := h.do(tc.method, tc.path, tc.body, ip, nil)
		if code != http.StatusNotFound || strings.Contains(resp, "Take control") {
			t.Fatalf("shared member %s %s = %d", tc.method, tc.path, code)
		}
	}

	// Vision flag stayed untouched by unauthorized callers; owner can disable it.
	if on, err := h.st.AgentVisionSnapshots(context.Background(), owner.ID, med.ID); err != nil || !on {
		t.Fatalf("vision flag changed by unauthorized caller: %v %v", on, err)
	}
	useSession(t, h, owner.ID, ip)
	code, _, _ = h.do(http.MethodPost, "/agents/"+med.ID+"/desktop/vision", h.form(url.Values{"enabled": {"0"}}), ip, nil)
	if code != http.StatusSeeOther {
		t.Fatalf("disable vision = %d", code)
	}
	if y := pullBundleYAML(); !strings.Contains(y, desktoptool.ToolVisionSnapshot+": deny") {
		t.Fatalf("expected deny in bundle after turning off:\n%s", y)
	}
}
