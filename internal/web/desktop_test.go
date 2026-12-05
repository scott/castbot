package web

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/scott/castbot/internal/desksock"
	"github.com/scott/castbot/internal/desktop"
	"github.com/scott/castbot/internal/host"
)

func TestDesktopIsOwnerOnly(t *testing.T) {
	h, user, ip := panelSession(t, "desk-owner@example.com", "Alex Rivera")
	fake := host.NewFake()
	h.srv.SetHost(fake, "example.invalid/castbot-runtime:desk", "https://castbot.example")
	agent := makeAgent(t, h.st, user.ID, "Atlas")
	if err := h.st.SetAgentSize(context.Background(), user.ID, agent.ID, "8:16384"); err != nil {
		t.Fatal(err)
	}
	bare := makeAgent(t, h.st, user.ID, "Bare")
	token := readyMachine(t, h, fake, agent, "vm-desk", "running")

	code, page, _ := h.do(http.MethodGet, "/agents/"+agent.ID+"?panel=computer", "", ip, nil)
	if code != http.StatusOK || !strings.Contains(page, "Take control") || !strings.Contains(page, "Give back") || !strings.Contains(page, "The screen stays on this agent.") {
		t.Fatalf("owner panel %d", code)
	}
	if !strings.Contains(page, ">Computer<") {
		t.Fatal("panel tabs dropped Computer")
	}
	if !strings.Contains(page, `aria-label="Expand computer"`) || !strings.Contains(page, `id="desk-modal"`) || !strings.Contains(page, `id="desk-home"`) || !strings.Contains(page, `data-desk-switch`) {
		t.Fatal("computer modal hooks missing")
	}
	code, barePage, _ := h.do(http.MethodGet, "/agents/"+bare.ID+"?panel=computer", "", ip, nil)
	if code != http.StatusOK || strings.Contains(barePage, ">Computer<") || strings.Contains(barePage, `id="desktop-screen"`) || strings.Contains(barePage, "Take control") {
		t.Fatalf("small machine showed the computer %d", code)
	}
	code, _, _ = h.do(http.MethodGet, "/agents/"+agent.ID+"/desktop/live", "", ip, nil)
	if code != http.StatusBadRequest {
		t.Fatalf("owner live without a socket %d", code)
	}

	other, _ := h.account("desk-other@example.com", "Blair Quinn", "correct-horse-1")
	useSession(t, h, other.ID, ip)
	for _, path := range []string{
		"/agents/" + agent.ID + "?panel=computer",
		"/agents/" + agent.ID + "/desktop/live",
	} {
		code, body, _ := h.do(http.MethodGet, path, "", ip, nil)
		if code != http.StatusNotFound || strings.Contains(body, "Take control") {
			t.Fatalf("other %s %d", path, code)
		}
	}
	code, _, _ = h.do(http.MethodPost, "/agents/"+agent.ID+"/desktop/control", h.form(deskForm("take")), ip, nil)
	if code != http.StatusNotFound {
		t.Fatalf("other control %d", code)
	}
	code, body := machinePost(t, h, ip, "not-the-token", agent.ID, "/desktop/handback", `{"url":"https://secret.example/x"}`)
	if code != http.StatusNotFound || strings.Contains(body, "secret.example") {
		t.Fatalf("other handback %d", code)
	}

	pip := acceptMember(t, h, user, "desk-pip@example.com", "Pip Lane", "correct-horse-1")
	if err := h.st.ShareAgent(context.Background(), user.ID, agent.ID, pip.ID); err != nil {
		t.Fatal(err)
	}
	useSession(t, h, pip.ID, ip)
	code, body, _ = h.do(http.MethodGet, "/agents/"+agent.ID+"?panel=computer", "", ip, nil)
	if code != http.StatusNotFound || strings.Contains(body, "Take control") || strings.Contains(body, "Your sidebar") {
		t.Fatalf("shared computer %d %s", code, body)
	}
	code, _, _ = h.do(http.MethodGet, "/agents/"+agent.ID+"/desktop/live", "", ip, nil)
	if code != http.StatusNotFound {
		t.Fatalf("shared live %d", code)
	}
	code, body = machinePost(t, h, ip, "not-the-token", agent.ID, "/desktop/handback", `{}`)
	if code != http.StatusNotFound {
		t.Fatalf("shared handback %d", code)
	}

	useSession(t, h, user.ID, ip)
	code, note, _ := h.do(http.MethodPost, "/agents/"+agent.ID+"/desktop/control", h.form(deskForm("take")), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusOK || !strings.Contains(note, "You have the computer.") || !fake.DesktopHeld {
		t.Fatalf("take %d held %v", code, fake.DesktopHeld)
	}
	code, note, hdr := h.do(http.MethodPost, "/agents/"+agent.ID+"/desktop/control", h.form(deskForm("release")), ip, nil)
	if code != http.StatusSeeOther || fake.DesktopHeld || !strings.Contains(hdr.Get("Location"), "desk=back") {
		t.Fatalf("release %d held %v %s", code, fake.DesktopHeld, hdr.Get("Location"))
	}
	code, chat, _ := h.do(http.MethodGet, "/agents/"+agent.ID, "", ip, nil)
	if code != http.StatusOK || !strings.Contains(chat, "You gave the computer back.") {
		t.Fatal("give back is not in the thread")
	}

	code, body = machinePost(t, h, ip, token, agent.ID, "/desktop/handback", `{"url":"https://secret.example/x"}`)
	if code != http.StatusOK {
		t.Fatalf("handback %d %s", code, body)
	}
	code, chat, _ = h.do(http.MethodGet, "/agents/"+agent.ID, "", ip, nil)
	if code != http.StatusOK || !strings.Contains(chat, "The computer is yours") || !strings.Contains(chat, "Open the computer") || !strings.Contains(chat, "Do not paste a password into the chat.") || strings.Contains(chat, "secret.example") {
		t.Fatal("handback card missing or it kept the address")
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = desktop.Serve(ctx, ln, desktop.NewSession()) }()
	fake.DesktopDial = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return desksock.Dial(ctx, "http://"+ln.Addr().String()+"/live", nil)
	}
	ts := httptest.NewServer(h.srv.Handler())
	t.Cleanup(ts.Close)
	sess, err := h.st.CreateSession(context.Background(), user.ID, "Mozilla/5.0", true)
	if err != nil {
		t.Fatal(err)
	}
	header := http.Header{}
	header.Set("Cookie", cookieSession+"="+seal("session", sess.ID, h.srv.key))
	conn, err := desksock.Dial(context.Background(), ts.URL+"/agents/"+agent.ID+"/desktop/live", header)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	frame := make([]byte, 2)
	if _, err := io.ReadFull(conn, frame); err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, int(frame[1]&0x7f))
	if _, err := io.ReadFull(conn, payload); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(payload), `"t":"status"`) {
		t.Fatalf("frame %q", payload)
	}
}

func deskForm(action string) url.Values {
	return url.Values{"action": {action}}
}
