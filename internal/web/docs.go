package web

import (
	"html/template"
	"net/http"
	"strings"

	"github.com/scott/castbot/internal/docs"
)

type docHitView struct {
	Slug         string
	Title        string
	Category     string
	SectionTitle string
	Href         string
	Snippet      string
}

type docsSectionLink struct {
	Level int
	Title string
	ID    string
}

type docsNavItem struct {
	Slug    string
	Title   string
	Summary string
	Href    string
	On      bool
}

type docsNavGroup struct {
	Name  string
	Items []docsNavItem
}

type docsNeighbor struct {
	Title    string
	Category string
	Href     string
}

type docsPageView struct {
	Query      string
	Searched   bool
	Hits       []docHitView
	Groups     []docsNavGroup
	HasDoc     bool
	Slug       string
	Category   string
	Title      string
	Summary    string
	HTML       template.HTML
	TOC        []docsSectionLink
	Prev       *docsNeighbor
	Next       *docsNeighbor
	NotFound   bool
	MissingRef string
}

func buildDocsView(slug, query string) docsPageView {
	q := strings.TrimSpace(query)
	v := docsPageView{
		Query:    q,
		Searched: q != "",
	}
	if q != "" {
		for _, h := range docs.Search(q, 15) {
			v.Hits = append(v.Hits, docHitView{
				Slug:         h.Slug,
				Title:        h.Title,
				Category:     h.Category,
				SectionTitle: h.SectionTitle,
				Href:         h.Href,
				Snippet:      h.Snippet,
			})
		}
	}

	activeSlug := strings.TrimSpace(slug)
	if activeSlug == "" && q == "" {
		activeSlug = "overview"
	}

	if activeSlug != "" {
		if d, ok := docs.Get(activeSlug); ok {
			rendered, _ := docs.RenderHTML(d.Slug)
			v.HasDoc = true
			v.Slug = d.Slug
			v.Category = d.Category
			v.Title = d.Title
			v.Summary = d.Summary
			v.HTML = template.HTML(rendered)
			for _, sec := range d.Sections {
				if sec.ID != "" {
					v.TOC = append(v.TOC, docsSectionLink{
						Level: sec.Level,
						Title: sec.Title,
						ID:    sec.ID,
					})
				}
			}
			if prev, next := docs.Neighbors(d.Slug); prev != nil || next != nil {
				if prev != nil {
					v.Prev = &docsNeighbor{Title: prev.Title, Category: prev.Category, Href: "/docs/" + prev.Slug}
				}
				if next != nil {
					v.Next = &docsNeighbor{Title: next.Title, Category: next.Category, Href: "/docs/" + next.Slug}
				}
			}
		} else {
			v.NotFound = true
			v.MissingRef = activeSlug
		}
	}

	for _, g := range docs.Categories() {
		group := docsNavGroup{Name: g.Name}
		for _, d := range g.Docs {
			group.Items = append(group.Items, docsNavItem{
				Slug:    d.Slug,
				Title:   d.Title,
				Summary: d.Summary,
				Href:    "/docs/" + d.Slug,
				On:      v.HasDoc && d.Slug == v.Slug,
			})
		}
		v.Groups = append(v.Groups, group)
	}
	return v
}

func (s *Server) docsHome(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	dv := buildDocsView("", q)
	p, err := s.shell(r, user)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	p.Page = "docs"
	p.Title = "Documentation"
	if dv.HasDoc && dv.Title != "" && dv.Slug != "overview" {
		p.Title = dv.Title + " · Docs"
	}
	p.Docs = dv
	s.renderDocs(w, r, http.StatusOK, finish(p))
}

func (s *Server) docsSearch(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if r.Header.Get("HX-Request") == "true" {
		dv := docsPageView{Query: q, Searched: q != ""}
		if q != "" {
			for _, h := range docs.Search(q, 15) {
				dv.Hits = append(dv.Hits, docHitView{
					Slug:         h.Slug,
					Title:        h.Title,
					Category:     h.Category,
					SectionTitle: h.SectionTitle,
					Href:         h.Href,
					Snippet:      h.Snippet,
				})
			}
		}
		s.render(w, http.StatusOK, "docsSearchResultsHX", page{Docs: dv})
		return
	}
	dv := buildDocsView("", q)
	p, err := s.shell(r, user)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	p.Page = "docs"
	p.Title = "Search · Docs"
	p.Docs = dv
	s.render(w, http.StatusOK, "app", finish(p))
}

func (s *Server) docsShow(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	rawSlug := strings.TrimSpace(r.PathValue("slug"))
	if strings.Contains(rawSlug, "..") || strings.Contains(rawSlug, "\\") {
		http.NotFound(w, r)
		return
	}
	dv := buildDocsView(rawSlug, r.URL.Query().Get("q"))
	p, err := s.shell(r, user)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	p.Page = "docs"
	p.Docs = dv
	status := http.StatusOK
	if dv.NotFound {
		status = http.StatusNotFound
		p.Title = "Doc not found · Docs"
	} else {
		p.Title = dv.Title + " · Docs"
	}
	s.renderDocs(w, r, status, finish(p))
}

func (s *Server) renderDocs(w http.ResponseWriter, r *http.Request, status int, p page) {
	if r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-Target") == "chat-col" {
		s.render(w, status, "docsMain", p)
		return
	}
	s.render(w, status, "app", p)
}
