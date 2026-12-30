package web

import (
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/scott/castbot/internal/md"
	pagedoc "github.com/scott/castbot/internal/page"
	"github.com/scott/castbot/internal/store"
)

type hostedView struct {
	Title   string
	Missing bool
	Blocks  []hostedBlock
	Notice  string
	Error   string
	Owner   *hostedOwner
	Editing bool
}

// hostedOwner is the signed-in owner's controls. The share link does not get this block.
type hostedOwner struct {
	Token, CSRF, Link, Visibility, Workspace, Base string
	AllowMemberActions                             bool
	Actions                                        []hostedActionMeta
	People                                         []hostedPick
	Agents                                         []hostedPick
}

type hostedActionMeta struct {
	ID, Title, Target string
	FieldCount        int
}

type hostedPick struct {
	ID, Label string
	Checked   bool
}

type hostedBlock struct {
	Kind    string
	Label   string
	Text    string
	Tone    string
	HTML    template.HTML
	SVG     template.HTML
	Caption string
	When    string
	Hidden  bool
	Columns []string
	Items   []hostedStat
	Rows    []hostedRow
	Options []hostedOption
	Action  *hostedActionBlock
}

type hostedActionBlock struct {
	ID, Title, Description, Submit, Target, ActionURL, CSRF string
	Fields                                                  []hostedActionField
}

type hostedActionField struct {
	ID, Name, Label, Kind, Placeholder string
	Required                           bool
	MaxLength                          int
	Options                            []string
}

type hostedStat struct {
	Label, Value, Note string
}

type hostedRow struct {
	Cells  []string
	When   string
	Hidden bool
}

type hostedOption struct {
	Name, Value string
	Checked     bool
}

func (s *Server) hostedPage(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	st := from(r)
	// A link page is readable without an account. This response is the share
	// link, so it never includes share or delete.
	if row, err := s.store.PageByLink(r.Context(), token); err == nil {
		s.writeHosted(w, r, row, st.User, http.StatusOK, hostedNotice(r), "")
		return
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	need, err := s.store.PageRequiresSignIn(r.Context(), token)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	if !need {
		s.renderHosted(w, http.StatusNotFound, hostedView{Title: "Page", Missing: true})
		return
	}
	if st.User == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	row, err := s.store.PageForUser(r.Context(), st.User.ID, token)
	if errors.Is(err, store.ErrNotFound) {
		s.renderHosted(w, http.StatusNotFound, hostedView{Title: "Page", Missing: true})
		return
	}
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	s.writeHosted(w, r, row, st.User, http.StatusOK, hostedNotice(r), "")
}

func (s *Server) appPage(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	row, err := s.store.PageForUser(r.Context(), user.ID, r.PathValue("token"))
	if errors.Is(err, store.ErrNotFound) {
		s.renderAppMissing(w, r, user)
		return
	}
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	open := r.URL.Query().Get("edit") == "1" && user.ID == row.UserID
	s.writeAppPage(w, r, user, row, http.StatusOK, hostedNotice(r), "", open)
}

func (s *Server) hostedShare(w http.ResponseWriter, r *http.Request) {
	s.savePageShare(w, r, false)
}

func (s *Server) appPageShare(w http.ResponseWriter, r *http.Request) {
	s.savePageShare(w, r, true)
}

func (s *Server) savePageShare(w http.ResponseWriter, r *http.Request, inApp bool) {
	user, row, ok := s.ownerPage(w, r)
	if !ok {
		return
	}
	vis, visOK := pageVisStore(r.FormValue("visibility"))
	if !visOK {
		s.failPageEdit(w, r, user, row, "Choose who can view this page.", inApp)
		return
	}
	var userIDs, agentIDs []string
	if vis == store.PageInvited {
		var errText string
		var matched bool
		userIDs, errText, matched = s.matchPagePeople(r.Context(), user.ID, r.Form["person"])
		if !matched {
			s.failPageEdit(w, r, user, row, errText, inApp)
			return
		}
		agentIDs, errText, matched = s.matchPageAgents(r.Context(), user.ID, r.Form["agent"])
		if !matched {
			s.failPageEdit(w, r, user, row, errText, inApp)
			return
		}
		if len(userIDs)+len(agentIDs) == 0 {
			s.failPageEdit(w, r, user, row, pageWho, inApp)
			return
		}
	}
	updated, err := s.store.SharePage(r.Context(), user.ID, "", row.ID, vis, userIDs, agentIDs)
	if errors.Is(err, store.ErrInvalid) {
		s.failPageEdit(w, r, user, row, pageWho, inApp)
		return
	}
	if errors.Is(err, store.ErrNotFound) {
		if _, look := s.store.PageForUser(r.Context(), user.ID, row.ID); errors.Is(look, store.ErrNotFound) {
			s.missingPageEdit(w, r, user, inApp)
			return
		}
		s.failPageEdit(w, r, user, row, "Choose people in this workspace.", inApp)
		return
	}
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	if _, posted := r.Form["allow_member_actions_present"]; posted {
		allow := r.FormValue("allow_member_actions") == "1"
		if next, aerr := s.store.SetPageMemberActions(r.Context(), user.ID, updated.ID, allow); aerr == nil {
			updated = next
		}
	}
	s.donePageEdit(w, r, updated.Token, "shared", inApp)
}

func (s *Server) hostedDelete(w http.ResponseWriter, r *http.Request) {
	s.deleteOwnedPage(w, r, false)
}

func (s *Server) appPageDelete(w http.ResponseWriter, r *http.Request) {
	s.deleteOwnedPage(w, r, true)
}

func (s *Server) deleteOwnedPage(w http.ResponseWriter, r *http.Request, inApp bool) {
	user, row, ok := s.ownerPage(w, r)
	if !ok {
		return
	}
	if r.FormValue("confirm") != "yes" {
		s.failPageEdit(w, r, user, row, "Confirm the delete.", inApp)
		return
	}
	if err := s.store.DeletePage(r.Context(), user.ID, "", row.ID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.missingPageEdit(w, r, user, inApp)
			return
		}
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	s.donePageEdit(w, r, row.Token, "", inApp)
}

func (s *Server) failPageEdit(w http.ResponseWriter, r *http.Request, user store.User, row store.Page, msg string, inApp bool) {
	if inApp {
		s.writeAppPage(w, r, user, row, http.StatusBadRequest, "", msg, true)
		return
	}
	s.writeHosted(w, r, row, &user, http.StatusBadRequest, "", msg)
}

func (s *Server) missingPageEdit(w http.ResponseWriter, r *http.Request, user store.User, inApp bool) {
	if inApp {
		s.renderAppMissing(w, r, user)
		return
	}
	s.renderHosted(w, http.StatusNotFound, hostedView{Title: "Page", Missing: true})
}

func (s *Server) donePageEdit(w http.ResponseWriter, r *http.Request, token, notice string, inApp bool) {
	path := "/p/" + token
	if inApp && notice != "" {
		path = "/pages/" + token
	}
	if notice != "" {
		path += "?notice=" + notice
	}
	http.Redirect(w, r, path, http.StatusSeeOther)
}

// ownerPage loads a page and refuses anyone except its owner.
// PageForUser also returns a workspace or link page to other people, so the
// owner check is separate. The response matches a missing page.
func (s *Server) ownerPage(w http.ResponseWriter, r *http.Request) (store.User, store.Page, bool) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return store.User{}, store.Page{}, false
	}
	row, err := s.store.PageForUser(r.Context(), user.ID, r.PathValue("token"))
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		http.Error(w, "Error", http.StatusInternalServerError)
		return store.User{}, store.Page{}, false
	}
	if err != nil || row.UserID != user.ID {
		s.renderHosted(w, http.StatusNotFound, hostedView{Title: "Page", Missing: true})
		return store.User{}, store.Page{}, false
	}
	return user, row, true
}

func (s *Server) writeHosted(w http.ResponseWriter, r *http.Request, row store.Page, user *store.User, status int, notice, formErr string) {
	doc, err := pagedoc.Parse(row.Body)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	// Public /p/{token} links are strictly read-only and never render or execute actions.
	v := hostedView{Title: row.Title, Blocks: hostedBlocks(doc, "", "", false)}
	if user != nil && user.ID == row.UserID {
		v.Notice = notice
		v.Error = formErr
	}
	s.renderHosted(w, status, v)
}

func (s *Server) writeAppPage(w http.ResponseWriter, r *http.Request, user store.User, row store.Page, status int, notice, formErr string, open bool) {
	doc, err := pagedoc.Parse(row.Body)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	p, err := s.shell(r, user)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	canInvoke := user.ID == row.UserID || (row.AllowMemberActions && user.WorkspaceID == row.WorkspaceID)
	v := hostedView{Title: row.Title, Blocks: hostedBlocks(doc, row.Token, from(r).CSRF, canInvoke), Notice: notice, Error: formErr}
	if user.ID == row.UserID {
		owner, err := s.hostedOwner(r, user, row, doc)
		if err != nil {
			http.Error(w, "Error", http.StatusInternalServerError)
			return
		}
		v.Owner = &owner
		if formErr != "" {
			open = true
		}
		v.Editing = open
	}
	p.Page = "page"
	p.Title = row.Title
	p.Doc = v
	_ = s.render(w, status, "app", finish(p))
}

func (s *Server) renderAppMissing(w http.ResponseWriter, r *http.Request, user store.User) {
	p, err := s.shell(r, user)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	p.Page = "page"
	p.Title = "Page"
	p.Doc = hostedView{Title: "Page", Missing: true}
	_ = s.render(w, http.StatusNotFound, "app", finish(p))
}

func (s *Server) hostedOwner(r *http.Request, user store.User, row store.Page, doc pagedoc.Document) (hostedOwner, error) {
	ctx := r.Context()
	members, err := s.store.ListMembers(ctx, user.ID)
	if err != nil {
		return hostedOwner{}, err
	}
	grants, err := s.store.PageGrants(ctx, user.ID, row.ID)
	if err != nil {
		return hostedOwner{}, err
	}
	on := map[string]bool{}
	for _, grant := range grants {
		on[grant.Kind+"/"+grant.GranteeID] = true
	}
	var people []hostedPick
	for _, member := range members {
		if member.ID != user.ID {
			people = append(people, hostedPick{
				ID: member.ID, Label: personLabel(member), Checked: on["user/"+member.ID],
			})
		}
	}
	shareable, err := s.store.PageShareableAgents(ctx, user.ID)
	if err != nil {
		return hostedOwner{}, err
	}
	var agents []hostedPick
	for _, agent := range shareable {
		agents = append(agents, hostedPick{
			ID: agent.ID, Label: agent.Name, Checked: on["agent/"+agent.ID],
		})
	}
	workspace := strings.TrimSpace(user.WorkspaceName)
	if workspace == "" {
		workspace = "Workspace"
	}
	var actions []hostedActionMeta
	for _, b := range doc.Blocks {
		if b.Type == "action" {
			actions = append(actions, hostedActionMeta{
				ID: b.ID, Title: b.Title, Target: b.Target, FieldCount: len(b.Fields),
			})
		}
	}
	return hostedOwner{
		Token: row.Token, CSRF: from(r).CSRF,
		Link: pageURL(r, row.Token), Visibility: row.Visibility, Workspace: workspace,
		AllowMemberActions: row.AllowMemberActions,
		Actions:            actions,
		Base:               "/pages",
		People:             people, Agents: agents,
	}, nil
}

func personLabel(user store.User) string {
	name := strings.TrimSpace(user.DisplayName)
	email := strings.TrimSpace(user.Email)
	if name == "" {
		return email
	}
	if email == "" {
		return name
	}
	return name + " · " + email
}

func pageURL(r *http.Request, token string) string {
	scheme := "https"
	if r.TLS == nil && !strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "http"
	}
	return scheme + "://" + r.Host + "/p/" + token
}

func hostedNotice(r *http.Request) string {
	switch r.URL.Query().Get("notice") {
	case "shared":
		return "Sharing saved."
	case "action":
		return "Action submitted."
	default:
		return ""
	}
}

func (s *Server) renderHosted(w http.ResponseWriter, status int, v hostedView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Robots-Tag", "noindex")
	w.WriteHeader(status)
	if err := views.ExecuteTemplate(w, "hosted", v); err != nil {
		s.logger().Error("render hosted failed",
			"exception.type", "RenderError",
			"exception.message", "render hosted failed",
		)
	}
}

func hostedBlocks(doc pagedoc.Document, token, csrf string, allowActions bool) []hostedBlock {
	defaults := map[string]string{}
	for _, block := range doc.Blocks {
		if block.Type == "control" && len(block.Options) > 0 {
			defaults[block.ID] = block.Options[0]
		}
	}
	out := make([]hostedBlock, 0, len(doc.Blocks))
	for _, block := range doc.Blocks {
		switch block.Type {
		case "markdown":
			out = append(out, hostedBlock{
				Kind: "markdown", HTML: template.HTML(md.Render(block.Text)),
				When: whenAttr(block.When), Hidden: hideWhen(block.When, defaults),
			})
		case "callout":
			out = append(out, hostedBlock{
				Kind: "callout", Tone: block.Tone, Text: block.Text,
				When: whenAttr(block.When), Hidden: hideWhen(block.When, defaults),
			})
		case "stats":
			items := make([]hostedStat, len(block.Items))
			for i, item := range block.Items {
				items[i] = hostedStat{Label: item.Label, Value: item.Value, Note: item.Note}
			}
			out = append(out, hostedBlock{
				Kind: "stats", Items: items,
				When: whenAttr(block.When), Hidden: hideWhen(block.When, defaults),
			})
		case "table":
			rows := make([]hostedRow, len(block.Rows))
			for i, row := range block.Rows {
				rows[i] = hostedRow{Cells: row.Cells, When: whenAttr(row.When), Hidden: hideWhen(row.When, defaults)}
			}
			out = append(out, hostedBlock{
				Kind: "table", Caption: block.Caption, Columns: block.Columns, Rows: rows,
				When: whenAttr(block.When), Hidden: hideWhen(block.When, defaults),
			})
		case "chart":
			out = append(out, hostedBlock{
				Kind: "chart", Caption: block.Title, SVG: chartSVG(block),
				When: whenAttr(block.When), Hidden: hideWhen(block.When, defaults),
			})
		case "control":
			options := make([]hostedOption, len(block.Options))
			for i, option := range block.Options {
				options[i] = hostedOption{Name: block.ID, Value: option, Checked: i == 0}
			}
			out = append(out, hostedBlock{Kind: "control", Label: block.Label, Options: options})
		case "action":
			if !allowActions || token == "" || csrf == "" {
				continue
			}
			fields := make([]hostedActionField, len(block.Fields))
			for i, f := range block.Fields {
				fields[i] = hostedActionField{
					ID:          f.ID,
					Name:        "f_" + f.ID,
					Label:       f.Label,
					Kind:        f.Kind,
					Placeholder: f.Placeholder,
					Required:    f.Required,
					MaxLength:   f.MaxLength,
					Options:     f.Options,
				}
			}
			out = append(out, hostedBlock{
				Kind:   "action",
				When:   whenAttr(block.When),
				Hidden: hideWhen(block.When, defaults),
				Action: &hostedActionBlock{
					ID:          block.ID,
					Title:       block.Title,
					Description: block.Description,
					Submit:      block.Submit,
					Target:      block.Target,
					ActionURL:   "/pages/" + token + "/action/" + block.ID,
					CSRF:        csrf,
					Fields:      fields,
				},
			})
		}
	}
	return out
}

func whenAttr(when map[string]string) string {
	if len(when) == 0 {
		return ""
	}
	raw, err := json.Marshal(when)
	if err != nil {
		return ""
	}
	return string(raw)
}

func hideWhen(when map[string]string, defaults map[string]string) bool {
	for key, want := range when {
		if defaults[key] != want {
			return true
		}
	}
	return false
}

func chartSVG(block pagedoc.Block) template.HTML {
	const (
		width  = 640
		height = 240
		left   = 44
		right  = 12
		top    = 16
		bottom = 36
	)
	cats := chartCats(block.Series)
	if len(cats) == 0 {
		return ""
	}
	minY, maxY := 0.0, 0.0
	seen := false
	for _, series := range block.Series {
		for _, pt := range series.Points {
			if !seen || pt.Y < minY {
				minY = pt.Y
			}
			if !seen || pt.Y > maxY {
				maxY = pt.Y
			}
			seen = true
		}
	}
	if minY > 0 {
		minY = 0
	}
	if maxY < 0 {
		maxY = 0
	}
	if maxY == minY {
		maxY = minY + 1
	}
	plotW := float64(width - left - right)
	plotH := float64(height - top - bottom)
	yAt := func(y float64) float64 {
		return float64(top) + (maxY-y)/(maxY-minY)*plotH
	}
	base := yAt(0)
	label := block.Title
	if label == "" {
		label = "Chart"
	}
	var b strings.Builder
	b.WriteString(`<svg viewBox="0 0 640 240" role="img" aria-label="`)
	b.WriteString(template.HTMLEscapeString(label))
	b.WriteString(`">`)
	fills := []string{"var(--acc)", "var(--start)", "var(--ok)", "var(--warn)"}
	slot := plotW / float64(len(cats))
	if block.Kind == "bar" {
		inner := slot / float64(len(block.Series)+1)
		for si, series := range block.Series {
			vals := map[string]float64{}
			for _, pt := range series.Points {
				vals[pt.X] = pt.Y
			}
			fill := fills[si%len(fills)]
			for ci, cat := range cats {
				y, ok := vals[cat]
				if !ok {
					continue
				}
				y1 := yAt(y)
				y0 := base
				if y1 > y0 {
					y0, y1 = y1, y0
				}
				x := float64(left) + float64(ci)*slot + inner*float64(si+1)
				h := y0 - y1
				if h < 1 {
					h = 1
				}
				b.WriteString(`<rect x="`)
				b.WriteString(strconv.FormatFloat(x, 'f', 1, 64))
				b.WriteString(`" y="`)
				b.WriteString(strconv.FormatFloat(y1, 'f', 1, 64))
				b.WriteString(`" width="`)
				b.WriteString(strconv.FormatFloat(inner*0.8, 'f', 1, 64))
				b.WriteString(`" height="`)
				b.WriteString(strconv.FormatFloat(h, 'f', 1, 64))
				b.WriteString(`" fill="`)
				b.WriteString(fill)
				b.WriteString(`"></rect>`)
			}
		}
	} else {
		for si, series := range block.Series {
			vals := map[string]float64{}
			for _, pt := range series.Points {
				vals[pt.X] = pt.Y
			}
			b.WriteString(`<polyline fill="none" stroke="`)
			b.WriteString(fills[si%len(fills)])
			b.WriteString(`" stroke-width="2" points="`)
			first := true
			for ci, cat := range cats {
				y, ok := vals[cat]
				if !ok {
					continue
				}
				if !first {
					b.WriteByte(' ')
				}
				first = false
				x := float64(left) + float64(ci)*slot + slot/2
				b.WriteString(strconv.FormatFloat(x, 'f', 1, 64))
				b.WriteByte(',')
				b.WriteString(strconv.FormatFloat(yAt(y), 'f', 1, 64))
			}
			b.WriteString(`"></polyline>`)
		}
	}
	for ci, cat := range cats {
		x := float64(left) + float64(ci)*slot + slot/2
		b.WriteString(`<text x="`)
		b.WriteString(strconv.FormatFloat(x, 'f', 1, 64))
		b.WriteString(`" y="`)
		b.WriteString(strconv.Itoa(height - 12))
		b.WriteString(`" text-anchor="middle" fill="currentColor" font-size="12">`)
		b.WriteString(template.HTMLEscapeString(chartLabel(cat)))
		b.WriteString(`</text>`)
	}
	b.WriteString(`</svg>`)
	return template.HTML(b.String())
}

func chartCats(series []pagedoc.Series) []string {
	var cats []string
	seen := map[string]bool{}
	for _, series := range series {
		for _, pt := range series.Points {
			if seen[pt.X] {
				continue
			}
			seen[pt.X] = true
			cats = append(cats, pt.X)
		}
	}
	return cats
}

func chartLabel(s string) string {
	if utf8.RuneCountInString(s) <= 12 {
		return s
	}
	n := 0
	for i := range s {
		if n == 12 {
			return s[:i]
		}
		n++
	}
	return s
}
