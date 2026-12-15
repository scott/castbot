package docs

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	repodocs "github.com/scott/castbot/docs"
	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/md"
)

func TestCatalogLoadsAllEmbeddedMarkdown(t *testing.T) {
	idx := getIndex()
	if len(idx.docs) == 0 {
		t.Fatal("catalog is empty")
	}
	err := fs.WalkDir(repodocs.FS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(p, ".md") {
			return nil
		}
		if excludedFiles[p] {
			return nil
		}
		if _, ok := idx.byFile[strings.ToLower(p)]; !ok {
			t.Errorf("docs/%s is not registered in internal/docs/catalog.go", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDocsHaveNoEmDashes(t *testing.T) {
	for _, doc := range All() {
		if strings.Contains(doc.Markdown, "\u2014") {
			t.Errorf("docs/%s contains an em dash; AGENTS.md forbids em dashes", doc.File)
		}
		if strings.Contains(doc.Summary, "\u2014") || strings.Contains(doc.Title, "\u2014") {
			t.Errorf("catalog entry %q contains an em dash", doc.Slug)
		}
	}
}

var mdLinkRe = regexp.MustCompile(`\[[^\]]+\]\(([^)]+)\)`)

func TestInternalDocLinksResolve(t *testing.T) {
	for _, doc := range All() {
		inFence := false
		for _, line := range strings.Split(doc.Markdown, "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
				inFence = !inFence
				continue
			}
			if inFence {
				continue
			}
			for _, m := range mdLinkRe.FindAllStringSubmatch(line, -1) {
				href := strings.TrimSpace(m[1])
				if href == "" || strings.HasPrefix(href, "http://") || strings.HasPrefix(href, "https://") || strings.HasPrefix(href, "mailto:") {
					continue
				}
				if strings.HasPrefix(href, "#") {
					want := md.HeadingID(strings.TrimPrefix(href, "#"))
					if !hasHeadingID(doc, want) {
						t.Errorf("docs/%s has broken local anchor %q", doc.File, href)
					}
					continue
				}
				target := resolveDocLink(doc.File, href)
				if target == "" {
					t.Errorf("docs/%s has broken internal link %q", doc.File, href)
					continue
				}
				slugPart, frag, hasFrag := strings.Cut(strings.TrimPrefix(target, "/docs/"), "#")
				targetDoc, ok := Get(slugPart)
				if !ok {
					t.Errorf("docs/%s link %q resolved to missing slug %q", doc.File, href, slugPart)
					continue
				}
				if hasFrag && frag != "" && !hasHeadingID(targetDoc, frag) {
					t.Errorf("docs/%s link %q points to missing heading #%s in %s", doc.File, href, frag, targetDoc.File)
				}
			}
		}
	}
}

func hasHeadingID(doc Doc, id string) bool {
	for _, s := range doc.Sections {
		if s.ID == id {
			return true
		}
	}
	return false
}

func TestCatalogConnectionsAreDocumented(t *testing.T) {
	connDoc, ok := Get("connections")
	if !ok {
		t.Fatal("missing connections doc")
	}
	connLower := strings.ToLower(connDoc.Markdown)
	for _, spec := range connect.Catalog() {
		if spec.ID == "shell" {
			if !strings.Contains(connLower, "shell actions") {
				t.Error("connections.md does not document Shell Actions")
			}
			continue
		}
		if spec.ID == "github" || spec.ID == "digitalocean" {
			if !strings.Contains(connLower, spec.ID) {
				t.Errorf("connections.md does not document %s", spec.ID)
			}
			continue
		}
		if _, ok := Get(path.Join("connections", spec.ID)); !ok {
			t.Errorf("catalog connection %q is missing docs/connections/%s.md", spec.ID, spec.ID)
		}
	}
}

func TestEnvExampleVarsAreDocumented(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "castbot.env.example"))
	if err != nil {
		t.Fatalf("read castbot.env.example: %v", err)
	}
	installDoc, ok := Get("install")
	if !ok {
		t.Fatal("missing install doc")
	}
	allDocs := installDoc.Markdown
	for _, d := range All() {
		allDocs += "\n" + d.Markdown
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "#"))
		key, _, hasEq := strings.Cut(line, "=")
		if !hasEq {
			continue
		}
		key = strings.TrimSpace(key)
		if !strings.HasPrefix(key, "CASTBOT_") {
			continue
		}
		if strings.HasPrefix(key, "CASTBOT_OAUTH_") {
			if !strings.Contains(allDocs, "CASTBOT_OAUTH_") {
				t.Errorf("OAuth env vars not documented")
			}
			continue
		}
		if !strings.Contains(allDocs, key) {
			t.Errorf("env variable %s from castbot.env.example is not documented in docs/", key)
		}
	}
}

func TestSearchRelevance(t *testing.T) {
	cases := []struct {
		query    string
		wantSlug string
	}{
		{"docker ollama", "install"},
		{"custom remote mcp", "connections"},
		{"spend budget caps", "providers"},
		{"redacted vision snapshot", "computer"},
		{"slack inbound webhook", "inbound-chat"},
		{"replace machine rollback", "machines"},
		{"hosted page visibility", "pages"},
		{"totp two-factor", "security-approvals"},
		{"list_docs search_docs", "agent-skills"},
		{"castbot admin restore", "admin"},
	}
	for _, tc := range cases {
		hits := Search(tc.query, 5)
		if len(hits) == 0 {
			t.Errorf("Search(%q) returned no results", tc.query)
			continue
		}
		found := false
		for i, h := range hits {
			if i < 3 && h.Slug == tc.wantSlug {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("Search(%q) top 3 did not include %q (got %+v)", tc.query, tc.wantSlug, hits)
		}
	}
}

func TestReadSectionAndRenderHTML(t *testing.T) {
	title, body, ok := ReadSection("connections", "Custom remote MCP servers")
	if !ok {
		t.Fatal("ReadSection failed for Custom remote MCP servers")
	}
	if !strings.Contains(title, "Custom remote MCP servers") || !strings.Contains(body, "Test and discover tools") {
		t.Fatalf("unexpected section result: %q\n%s", title, body)
	}
	// Also works via anchor slug.
	_, body2, ok := ReadSection("connections", "custom-remote-mcp-servers")
	if !ok || body2 != body {
		t.Fatal("ReadSection by anchor ID did not match")
	}
	html, ok := RenderHTML("overview")
	if !ok || !strings.Contains(html, `href="/docs/install"`) {
		t.Fatalf("RenderHTML(overview) missing resolved link: %s", html)
	}
}

func TestFormatCatalogAndSearch(t *testing.T) {
	cat := FormatCatalog("")
	if !strings.Contains(cat, "## Setup and Hosting") || !strings.Contains(cat, "install |") {
		t.Fatalf("unexpected catalog output:\n%s", cat)
	}
	filtered := FormatCatalog("Setup")
	if !strings.Contains(filtered, "install |") || strings.Contains(filtered, "connections/stripe |") {
		t.Fatalf("filtered catalog unexpected:\n%s", filtered)
	}
	res := FormatSearch("ollama", 5)
	if !strings.Contains(res, "install") && !strings.Contains(res, "providers") {
		t.Fatalf("unexpected formatted search:\n%s", res)
	}
}
