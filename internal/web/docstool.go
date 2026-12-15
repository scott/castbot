package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/scott/castbot/internal/docs"
	"github.com/scott/castbot/internal/docstool"
	"github.com/scott/castbot/internal/run"
)

type docsArgs struct {
	Category string `json:"category"`
	Query    string `json:"query"`
	Slug     string `json:"slug"`
	Section  string `json:"section"`
	Limit    int    `json:"limit"`
}

// machineDocs serves static CastBot product documentation lookups to agents.
// It never touches user rows or secrets.
func (s *Server) machineDocs(w http.ResponseWriter, name string, raw json.RawMessage) {
	var args docsArgs
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &args); err != nil {
			writeAgentResult(w, "That request was rejected.", true)
			return
		}
	}
	text, failed := runDocsTool(name, args)
	writeAgentResult(w, text, failed)
}

// maybeDocs resolves one castbot-docs fallback fence on older runtime images
// that do not yet expose list_docs, search_docs, and read_doc over MCP.
func (s *Server) maybeDocs(job run.Job) {
	ctx := context.Background()
	if job.UserID == "" || job.RunID == "" || job.AgentID == "" {
		return
	}
	unlock := s.lockCreate(job.RunID)
	defer unlock()
	reply, err := s.store.LatestAgentReply(ctx, job.UserID, job.RunID)
	if err != nil {
		return
	}
	visible, req, ok := docstool.Parse(reply.Body)
	if !ok {
		return
	}
	text, failed := runDocsTool(req.Tool, docsArgs{
		Category: req.Category,
		Query:    req.Query,
		Slug:     req.Slug,
		Section:  req.Section,
		Limit:    req.Limit,
	})
	body := strings.TrimSpace(visible)
	report := strings.TrimSpace(text)
	switch {
	case body == "":
		body = clipBytes(report, 8000)
	case failed || !reportSeen(body, report):
		body = joinLimit(body, report, 8000)
	}
	s.replaceReply(ctx, job.UserID, reply.ID, body)
}

func runDocsTool(name string, args docsArgs) (string, bool) {
	switch name {
	case docstool.ToolList:
		out := docs.FormatCatalog(args.Category)
		return clipBytes(out, 7900), false
	case docstool.ToolSearch:
		q := strings.TrimSpace(args.Query)
		if q == "" {
			return "Pass a non-empty query to search_docs.", true
		}
		limit := args.Limit
		if limit <= 0 {
			limit = 8
		}
		if limit > 20 {
			limit = 20
		}
		out := docs.FormatSearch(q, limit)
		return clipBytes(out, 7900), false
	case docstool.ToolRead:
		slug := strings.TrimSpace(args.Slug)
		if slug == "" {
			return "Pass a documentation slug to read_doc. Call list_docs to see available slugs.", true
		}
		title, content, ok := docs.ReadSection(slug, args.Section)
		if !ok {
			if doc, exists := docs.Get(slug); exists && strings.TrimSpace(args.Section) != "" {
				var heads []string
				for _, sec := range doc.Sections {
					heads = append(heads, sec.Title)
				}
				return fmt.Sprintf("Section %q not found in %s. Available sections: %s.", args.Section, doc.Slug, strings.Join(heads, ", ")), true
			}
			return fmt.Sprintf("Documentation page %q not found. Call list_docs or search_docs to find valid slugs.", slug), true
		}
		header := fmt.Sprintf("# %s (slug: %s, web: /docs/%s)\n\n", title, slug, slug)
		return clipBytes(header+content, docstool.ReadCap-128), false
	default:
		return "That request was rejected.", true
	}
}

func clipBytes(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	cut := max
	if cut > 64 {
		cut -= 48
	}
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return strings.TrimRight(s[:cut], " \t\n") + "\n\n[truncated; pass section to read a specific section]"
}
