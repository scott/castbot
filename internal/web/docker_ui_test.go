package web

import (
	"context"
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/scott/castbot/internal/host"
	"github.com/scott/castbot/internal/machinetool"
)

type dockerMetaFake struct {
	*host.Fake
}

func newDockerMetaFake() *dockerMetaFake {
	return &dockerMetaFake{Fake: host.NewFake()}
}

func (d *dockerMetaFake) HostMeta() host.HostInfo {
	return host.HostInfo{
		Kind:        "docker",
		RegionLabel: "local",
		ShowPricing: false,
	}
}

func TestCastletHandlerIsolation(t *testing.T) {
	h := newHarness(t)
	user, _ := h.account("castlet-iso@example.com", "Ada", "correct-horse-1")
	agent := makeAgent(t, h.st, user.ID, "Atlas")
	if _, err := h.st.BeginVM(context.Background(), user.ID, agent.ID, "castbot-atlas-1", "castbot-runtime:local"); err != nil {
		t.Fatal(err)
	}
	boot, err := h.st.IssueBootstrap(context.Background(), user.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}

	handler := h.srv.CastletHandler()

	// Every non-castlet path and traversal attempt must return 404.
	blocked := []struct {
		method string
		target string
	}{
		{http.MethodGet, "/"},
		{http.MethodGet, "/login"},
		{http.MethodPost, "/login"},
		{http.MethodGet, "/settings"},
		{http.MethodGet, "/agents/" + agent.ID},
		{http.MethodGet, "/hooks/demo"},
		{http.MethodGet, "/static/app.js"},
		{http.MethodGet, "/api/castlet/"},
		{http.MethodGet, "/api/castlet/../login"},
		{http.MethodGet, "/api/castlet/agents/foo/../../../login"},
		{http.MethodGet, "/api/castlet/%2e%2e/login"},
	}
	for _, tc := range blocked {
		req := httptest.NewRequest(tc.method, tc.target, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s = %d, want 404", tc.method, tc.target, rec.Code)
		}
	}

	// /api/castlet/agents/{id}/bootstrap routes normally.
	req := httptest.NewRequest(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/bootstrap", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+boot)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST bootstrap via CastletHandler = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
	}
}

func TestSetPublicURLDecoupledFromDockerControlURL(t *testing.T) {
	h := newHarness(t)
	df := newDockerMetaFake()

	h.srv.SetPublicURL("")
	h.srv.SetHost(df, "castbot-runtime:local", "https://host.docker.internal:8443")

	if got := h.srv.publicBase(); got != "" {
		t.Fatalf("publicBase() = %q, want empty when CASTBOT_PUBLIC_URL unset", got)
	}
	gotHost, gotImg, gotControl := h.srv.hostConfig()
	if gotHost == nil || gotImg != "castbot-runtime:local" || gotControl != "https://host.docker.internal:8443" {
		t.Fatalf("hostConfig() = (%v, %q, %q)", gotHost != nil, gotImg, gotControl)
	}

	// Setting an explicit PublicURL keeps both URLs independent.
	h.srv.SetPublicURL("https://castbot.example/")
	if got := h.srv.publicBase(); got != "https://castbot.example" {
		t.Fatalf("publicBase() = %q, want https://castbot.example", got)
	}
	_, _, gotControl = h.srv.hostConfig()
	if gotControl != "https://host.docker.internal:8443" {
		t.Fatalf("controlURL changed to %q", gotControl)
	}
}

func TestDockerModeUIAndMicroVMCompatibility(t *testing.T) {
	ip := "203.0.113.71:9"

	t.Run("docker mode hides pricing and uses local region", func(t *testing.T) {
		h := newHarness(t)
		df := newDockerMetaFake()
		var gotRegion string
		df.OnCreate = func(spec host.CreateSpec) {
			gotRegion = spec.Region
			guest, err := h.st.ExchangeBootstrap(context.Background(), spec.AgentID, spec.Bootstrap)
			if err == nil {
				_ = h.st.SaveVMToken(context.Background(), spec.AgentID, guest)
			}
		}
		h.srv.SetPublicURL("")
		h.srv.SetHost(df, "castbot-runtime:local", "https://host.docker.internal:8443")
		h.srv.SetDescribe(&countDescribe{})

		user, sess := h.account("docker-ui@example.com", "Ada", "correct-horse-1")
		h.login("docker-ui@example.com", "correct-horse-1", sess, ip, false)
		addModelKey(t, h, user.ID)

		// 1. Create-agent card and edit form omit USD pricing and show clean CPU/RAM size labels.
		code, _, hdr := h.do(http.MethodPost, "/new-agent/describe", h.form(urlValues("Make an agent called Scout that checks docs.")), ip, nil)
		cardBody := html.UnescapeString(follow(t, h, ip, code, hdr))
		for _, banned := range []string{"$0.039", "$0.078", "$0.312", "$0.01", "$0.02", "$0.08", "an hour while running", "a day while paused"} {
			if strings.Contains(cardBody, banned) {
				t.Fatalf("docker setup card leaked pricing copy %q", banned)
			}
		}
		if !strings.Contains(cardBody, "Small, 1 vCPU / 2 GiB") {
			t.Fatalf("docker setup card missing size label")
		}

		code, _, hdr = h.do(http.MethodPost, "/new-agent/edit", h.form(nil), ip, nil)
		editBody := html.UnescapeString(follow(t, h, ip, code, hdr))
		for _, want := range []string{
			"Small · 1 vCPU / 2 GiB",
			"Medium · 2 vCPU / 4 GiB",
			"Large · 8 vCPU / 16 GiB",
		} {
			if !strings.Contains(editBody, want) {
				t.Fatalf("docker edit card missing %q", want)
			}
		}
		for _, banned := range []string{"$0.039/h", "$0.078/h", "$0.312/h"} {
			if strings.Contains(editBody, banned) {
				t.Fatalf("docker edit card leaked pricing %q", banned)
			}
		}

		// 2. Provisioning an agent sends Region="local" to the host.
		agent := makeAgent(t, h.st, user.ID, "Atlas")
		code, _, _ = h.do(http.MethodPost, "/agents/"+agent.ID+"/machine", h.form(nil), ip, nil)
		if code != http.StatusSeeOther && code != http.StatusOK {
			t.Fatalf("provision status = %d", code)
		}
		h.srv.prov.Wait()
		if gotRegion != "local" {
			t.Fatalf("CreateSpec.Region = %q, want local", gotRegion)
		}

		// 3. Running workspace header and machine panel show "local" and omit mkc1 / USD pricing / cloud API.
		when := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
		h.st.SetNow(func() time.Time { return when })
		readyAgent := makeAgent(t, h.st, user.ID, "Beacon")
		readyMachine(t, h, df.Fake, readyAgent, "ctr-beacon", "running")
		h.st.SetNow(func() time.Time { return when.Add(time.Hour) })

		code, body, _ := h.do(http.MethodGet, "/agents/"+readyAgent.ID+"?panel=machine", "", ip, nil)
		if code != http.StatusOK {
			t.Fatalf("machine panel status = %d", code)
		}
		shown := html.UnescapeString(body)
		for _, want := range []string{
			"local · 1 vCPU / 2 GiB",
			`id="machine-region"`,
			">local<",
			"State from the machine host. Checking it does not wake the machine.",
			"Checks the machine with the machine host. This does not wake it.",
		} {
			if !strings.Contains(shown, want) {
				t.Fatalf("docker machine panel missing %q", want)
			}
		}
		for _, banned := range []string{
			"mkc1",
			`id="month-est"`,
			"$0.04",
			"$0.00",
			"An estimate, not a bill.",
			"cloud API",
		} {
			if strings.Contains(shown, banned) {
				t.Fatalf("docker machine panel leaked %q", banned)
			}
		}

		// 4. Settings usage card hides DO cost lines in Docker mode.
		code, setBody, _ := h.do(http.MethodGet, "/settings", "", ip, nil)
		if code != http.StatusOK {
			t.Fatalf("settings status = %d", code)
		}
		for _, banned := range []string{`id="month-total"`, "$0.04", "$0.00", "An estimate, not a bill."} {
			if strings.Contains(setBody, banned) {
				t.Fatalf("docker settings leaked %q", banned)
			}
		}

		// 5. CLI export uses provider "docker".
		code, cliBody, _ := h.do(http.MethodPost, "/agents/"+readyAgent.ID+"/cli", h.form(nil), ip, nil)
		if code != http.StatusOK {
			t.Fatalf("cli export status = %d", code)
		}
		if !strings.Contains(html.UnescapeString(cliBody), `"provider": "docker"`) {
			t.Fatalf("docker cli export missing provider=docker")
		}

		// 6. Machine refresh tool uses neutral wording in Docker mode.
		text, failed := h.srv.runMachineTool(context.Background(), user, readyAgent, machinetool.ToolRefresh, "")
		if failed {
			t.Fatalf("refresh tool failed: %q", text)
		}
		if !strings.Contains(text, "Checks the machine with the machine host. This does not wake it.") || strings.Contains(text, "cloud API") {
			t.Fatalf("docker refresh tool copy = %q", text)
		}

		// 7. Cross-user authorization: another user cannot read user's agent/machine panel.
		_, otherSess := h.account("other-docker@example.com", "Bob", "correct-horse-2")
		h.login("other-docker@example.com", "correct-horse-2", otherSess, "203.0.113.72:9", false)
		code, _, _ = h.do(http.MethodGet, "/agents/"+readyAgent.ID+"?panel=machine", "", "203.0.113.72:9", nil)
		if code != http.StatusNotFound {
			t.Fatalf("cross-user docker machine panel status = %d, want 404", code)
		}
	})

	t.Run("microvm mode preserves mkc1 and pricing", func(t *testing.T) {
		h, fake, _ := createLab(t)
		user, sess := h.account("microvm-ui@example.com", "Ada", "correct-horse-1")
		h.login("microvm-ui@example.com", "correct-horse-1", sess, ip, false)
		addModelKey(t, h, user.ID)

		// Create card and edit form preserve pricing in MicroVM mode.
		code, _, hdr := h.do(http.MethodPost, "/new-agent/describe", h.form(urlValues("Make an agent called Scout that checks docs.")), ip, nil)
		cardBody := html.UnescapeString(follow(t, h, ip, code, hdr))
		if !strings.Contains(cardBody, "$0.039 an hour while running") {
			t.Fatalf("microvm setup card missing pricing copy")
		}
		code, _, hdr = h.do(http.MethodPost, "/new-agent/edit", h.form(nil), ip, nil)
		editBody := html.UnescapeString(follow(t, h, ip, code, hdr))
		if !strings.Contains(editBody, "Small · $0.039/h") {
			t.Fatalf("microvm edit card missing pricing chip")
		}

		// Machine panel preserves mkc1, pricing, cloud API copy, and provider=microvm.
		when := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
		h.st.SetNow(func() time.Time { return when })
		agent := makeAgent(t, h.st, user.ID, "Atlas")
		readyMachine(t, h, fake, agent, "vm-micro", "running")
		h.st.SetNow(func() time.Time { return when.Add(time.Hour) })

		code, body, _ := h.do(http.MethodGet, "/agents/"+agent.ID+"?panel=machine", "", ip, nil)
		if code != http.StatusOK {
			t.Fatalf("microvm machine panel status = %d", code)
		}
		shown := html.UnescapeString(body)
		for _, want := range []string{
			"mkc1 · 1 vCPU / 2 GiB",
			`id="month-est"`,
			"$0.04",
			"An estimate, not a bill.",
			"State from the cloud API. Checking it does not wake the machine.",
			"Checks the machine with the cloud API. This does not wake it.",
		} {
			if !strings.Contains(shown, want) {
				t.Fatalf("microvm machine panel missing %q", want)
			}
		}

		code, cliBody, _ := h.do(http.MethodPost, "/agents/"+agent.ID+"/cli", h.form(nil), ip, nil)
		if code != http.StatusOK {
			t.Fatalf("microvm cli export status = %d", code)
		}
		var blob struct {
			Provider string `json:"provider"`
		}
		// Confirm provider is still "microvm" in exported JSON.
		unesc := html.UnescapeString(cliBody)
		if !strings.Contains(unesc, `"provider": "microvm"`) {
			_ = json.Unmarshal([]byte(unesc), &blob)
			t.Fatalf("microvm cli export missing provider=microvm")
		}
	})
}
