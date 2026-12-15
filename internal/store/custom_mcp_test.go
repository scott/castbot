package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/scott/castbot/internal/connect"
)

func TestCustomMCPStoreVaultAndIsolation(t *testing.T) {
	st := testStore(t)
	if err := st.SetSecretsKey([]byte("0123456789abcdef0123456789abcdef")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	var n int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = 49`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("version 49 count = %d, err = %v", n, err)
	}

	owner := testUser(t, st)
	other := testUser(t, st)

	// Invalid slugs, HTTP endpoints, and IP literals are rejected.
	for _, bad := range []CustomMCPInput{
		{Slug: "github", Title: "Bad", EndpointURL: "https://mcp.acme.example/mcp"},
		{Slug: "custom_bad", Title: "Bad", EndpointURL: "http://mcp.acme.example/mcp"},
		{Slug: "custom_ip", Title: "Bad", EndpointURL: "https://10.0.0.1/mcp"},
		{Slug: "custom_hdr", Title: "Bad", EndpointURL: "https://mcp.acme.example/mcp", AuthMode: connect.AuthHeader, HeaderName: "Authorization"},
	} {
		if _, err := st.CreateCustomMCPServer(ctx, owner.ID, bad); err != ErrInvalid {
			t.Fatalf("CreateCustomMCPServer(%+v) got %v, want ErrInvalid", bad, err)
		}
	}

	// Create valid server.
	srv, err := st.CreateCustomMCPServer(ctx, owner.ID, CustomMCPInput{
		Slug:         "custom_acme",
		Title:        "Acme Docs",
		EndpointURL:  "https://mcp.acme.example/mcp",
		AuthMode:     connect.AuthBearer,
		DefaultLevel: "ask",
	})
	if err != nil {
		t.Fatal(err)
	}
	if srv.Connected || srv.DefaultLevel != "ask" {
		t.Fatalf("unexpected created server: %+v", srv)
	}

	// Duplicate slug fails with ErrConflict.
	if _, err := st.CreateCustomMCPServer(ctx, owner.ID, CustomMCPInput{
		Slug: "custom_acme", Title: "Dup", EndpointURL: "https://mcp.acme.example/mcp",
	}); err != ErrConflict {
		t.Fatalf("duplicate slug got %v, want ErrConflict", err)
	}

	// Save secret into NaCl vault and verify blocked from env secrets.
	const secretVal = "fixture-custom-secret-val"
	if err := st.SaveCustomMCPSecret(ctx, owner.ID, srv.Slug, secretVal); err != nil {
		t.Fatal(err)
	}
	if SecretNameOK(connect.CustomVaultName(srv.Slug)) {
		t.Fatal("custom MCP vault name must not be accepted as a guest env secret")
	}
	has, err := st.HasCustomMCPSecret(ctx, owner.ID, srv.Slug)
	if err != nil || !has {
		t.Fatalf("HasCustomMCPSecret = (%v, %v)", has, err)
	}
	gotVal, err := st.CustomMCPSecretValue(ctx, owner.ID, srv.Slug)
	if err != nil || gotVal != secretVal {
		t.Fatalf("CustomMCPSecretValue = (%q, %v)", gotVal, err)
	}

	// Save tools, levels, and toggle connected.
	if err := st.SaveCustomMCPTools(ctx, owner.ID, srv.Slug, []CustomMCPTool{
		{Name: "search_docs", Title: "Search docs", Description: "Find pages"},
		{Name: "create_doc", Title: "Create doc", Description: "Write page"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveCustomMCPLevels(ctx, owner.ID, srv.Slug, map[string]string{
		"search_docs": "always-allow",
		"create_doc":  "ask",
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetCustomMCPConnected(ctx, owner.ID, srv.Slug, true); err != nil {
		t.Fatal(err)
	}

	// Cross-user isolation: other user cannot read, decrypt, edit, or delete owner's server.
	if _, err := st.GetCustomMCPServer(ctx, other.ID, srv.Slug); err != ErrNotFound {
		t.Fatalf("other GetCustomMCPServer got %v, want ErrNotFound", err)
	}
	if _, err := st.CustomMCPSecretValue(ctx, other.ID, srv.Slug); err != ErrNotFound {
		t.Fatalf("other CustomMCPSecretValue got %v, want ErrNotFound", err)
	}
	if err := st.SetCustomMCPConnected(ctx, other.ID, srv.Slug, false); err != ErrNotFound {
		t.Fatalf("other SetCustomMCPConnected got %v, want ErrNotFound", err)
	}
	if err := st.DeleteCustomMCPServer(ctx, other.ID, srv.Slug); err != ErrNotFound {
		t.Fatalf("other DeleteCustomMCPServer got %v, want ErrNotFound", err)
	}
	if list, err := st.ListCustomMCPServers(ctx, other.ID); err != nil || len(list) != 0 {
		t.Fatalf("other ListCustomMCPServers = %+v, err = %v", list, err)
	}

	// Delete cascades server, policies, and vault secret.
	if err := st.DeleteCustomMCPServer(ctx, owner.ID, srv.Slug); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetCustomMCPServer(ctx, owner.ID, srv.Slug); err != ErrNotFound {
		t.Fatalf("deleted server still found: %v", err)
	}
	if _, err := st.SecretByName(ctx, owner.ID, connect.CustomVaultName(srv.Slug)); err != ErrNotFound {
		t.Fatalf("deleted server vault secret still exists: %v", err)
	}

	// Verify per-user cap (MaxCustomMCPServers).
	for i := 0; i < MaxCustomMCPServers; i++ {
		if _, err := st.CreateCustomMCPServer(ctx, owner.ID, CustomMCPInput{
			Slug:        fmt.Sprintf("custom_srv_%d", i),
			Title:       fmt.Sprintf("Server %d", i),
			EndpointURL: "https://mcp.acme.example/mcp",
		}); err != nil {
			t.Fatalf("create %d: %v", i, err)
		}
	}
	if _, err := st.CreateCustomMCPServer(ctx, owner.ID, CustomMCPInput{
		Slug:        "custom_over_cap",
		Title:       "Over cap",
		EndpointURL: "https://mcp.acme.example/mcp",
	}); err != ErrQuota {
		t.Fatalf("over cap got %v, want ErrQuota", err)
	}
}
