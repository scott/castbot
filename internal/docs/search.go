package docs

import (
	"fmt"
	"sort"
	"strings"
	"unicode"

	"github.com/scott/castbot/internal/md"
)

// SearchHit is one ranked documentation search result.
type SearchHit struct {
	Slug         string
	Title        string
	Category     string
	SectionTitle string
	SectionID    string
	Href         string
	Snippet      string
	Score        int
}

// Search searches across all documentation titles, summaries, keywords, section
// headings, and body text. Multi-word queries require all terms to match (with
// graceful partial fallback when no page matches every term).
func Search(query string, limit int) []SearchHit {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil
	}
	if limit <= 0 {
		limit = 10
	}
	if limit > 30 {
		limit = 30
	}
	terms := tokenize(q)
	if len(terms) == 0 {
		return nil
	}
	lowQuery := strings.ToLower(q)
	idx := getIndex()

	var exactAll []SearchHit
	var partial []SearchHit

	for _, doc := range idx.docs {
		score, matchedTerms, bestSec := scoreDoc(doc, lowQuery, terms)
		if matchedTerms == 0 || score <= 0 {
			continue
		}
		href := "/docs/" + doc.Slug
		secTitle := ""
		secID := ""
		snippetSource := doc.Plain
		if bestSec != nil {
			secTitle = bestSec.Title
			secID = bestSec.ID
			if secID != "" {
				href += "#" + secID
			}
			if bestSec.plainBody != "" {
				snippetSource = bestSec.plainBody
			} else if _, bodyAfterHeading, hasBody := strings.Cut(bestSec.Content, "\n"); hasBody && strings.TrimSpace(bodyAfterHeading) != "" {
				snippetSource = stripMarkdown(bodyAfterHeading)
			} else {
				snippetSource = stripMarkdown(bestSec.Content)
			}
		}
		hit := SearchHit{
			Slug:         doc.Slug,
			Title:        doc.Title,
			Category:     doc.Category,
			SectionTitle: secTitle,
			SectionID:    secID,
			Href:         href,
			Snippet:      buildSnippet(snippetSource, doc.Summary, terms, 190),
			Score:        score,
		}
		if matchedTerms == len(terms) {
			exactAll = append(exactAll, hit)
		} else {
			partial = append(partial, hit)
		}
	}

	sortHits := func(hits []SearchHit) {
		sort.SliceStable(hits, func(i, j int) bool {
			if hits[i].Score != hits[j].Score {
				return hits[i].Score > hits[j].Score
			}
			return hits[i].Title < hits[j].Title
		})
	}
	sortHits(exactAll)
	sortHits(partial)

	out := exactAll
	if len(out) == 0 {
		out = partial
	} else if len(out) < limit && len(partial) > 0 {
		out = append(out, partial...)
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func scoreDoc(doc Doc, lowQuery string, terms []string) (score int, matched int, bestSec *Section) {
	titleLow := doc.titleLow
	if titleLow == "" && doc.Title != "" {
		titleLow = strings.ToLower(doc.Title)
	}
	slugLow := doc.slugLow
	if slugLow == "" && doc.Slug != "" {
		slugLow = strings.ToLower(doc.Slug)
	}
	catLow := doc.catLow
	if catLow == "" && doc.Category != "" {
		catLow = strings.ToLower(doc.Category)
	}
	sumLow := doc.sumLow
	if sumLow == "" && doc.Summary != "" {
		sumLow = strings.ToLower(doc.Summary)
	}
	kwLow := doc.kwLow
	if kwLow == "" && len(doc.Keywords) > 0 {
		kwLow = strings.ToLower(strings.Join(doc.Keywords, " "))
	}
	bodyLow := doc.bodyLow
	if bodyLow == "" && doc.Plain != "" {
		bodyLow = strings.ToLower(doc.Plain)
	}

	if slugLow == lowQuery || titleLow == lowQuery {
		score += 120
	} else if strings.Contains(titleLow, lowQuery) {
		score += 65
	} else if strings.Contains(sumLow, lowQuery) || strings.Contains(kwLow, lowQuery) {
		score += 40
	} else if strings.Contains(bodyLow, lowQuery) {
		score += 20
	}

	for _, term := range terms {
		termMatched := false
		if strings.Contains(titleLow, term) || strings.Contains(slugLow, term) {
			score += 30
			termMatched = true
		}
		if strings.Contains(kwLow, term) {
			score += 22
			termMatched = true
		}
		if strings.Contains(sumLow, term) || strings.Contains(catLow, term) {
			score += 14
			termMatched = true
		}
		if count := strings.Count(bodyLow, term); count > 0 {
			if count > 8 {
				count = 8
			}
			score += 5 + count*2
			termMatched = true
		}
		if termMatched {
			matched++
		}
	}

	if matched == 0 {
		return 0, 0, nil
	}

	// Find the highest-scoring section so users and agents jump straight to it.
	bestSecScore := 0
	for i := range doc.Sections {
		sec := &doc.Sections[i]
		stLow := sec.titleLow
		if stLow == "" && sec.Title != "" {
			stLow = strings.ToLower(sec.Title)
		}
		scLow := sec.contentLow
		if scLow == "" && sec.Content != "" {
			scLow = strings.ToLower(sec.Content)
		}
		secScore := 0
		if strings.Contains(stLow, lowQuery) {
			secScore += 50
		}
		for _, term := range terms {
			if strings.Contains(stLow, term) {
				secScore += 24
			}
			if c := strings.Count(scLow, term); c > 0 {
				if c > 5 {
					c = 5
				}
				secScore += 4 + c
			}
		}
		if secScore > bestSecScore {
			bestSecScore = secScore
			bestSec = sec
		}
	}
	if bestSec != nil {
		score += min(bestSecScore/3, 25)
	}
	return score, matched, bestSec
}

func tokenize(s string) []string {
	seen := map[string]struct{}{}
	var out []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() == 0 {
			return
		}
		tok := cur.String()
		cur.Reset()
		if len(tok) < 2 && len(s) >= 2 {
			return
		}
		if _, dup := seen[tok]; dup {
			return
		}
		seen[tok] = struct{}{}
		out = append(out, tok)
	}
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '/' || r == '.' {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	if len(out) == 0 && strings.TrimSpace(s) != "" {
		return []string{strings.ToLower(strings.TrimSpace(s))}
	}
	return out
}

func buildSnippet(plain, fallback string, terms []string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = 190
	}
	lines := strings.Split(plain, "\n")
	bestLine := ""
	bestHits := -1
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		low := strings.ToLower(line)
		hits := 0
		for _, t := range terms {
			if strings.Contains(low, t) {
				hits++
			}
		}
		if hits > bestHits {
			bestHits = hits
			bestLine = line
		}
	}
	if bestHits <= 0 {
		bestLine = strings.TrimSpace(fallback)
	}
	if bestLine == "" {
		bestLine = strings.TrimSpace(plain)
	}
	runes := []rune(bestLine)
	if len(runes) <= maxRunes {
		return bestLine
	}
	// Center window around the first matched term when possible.
	low := strings.ToLower(bestLine)
	pos := -1
	for _, t := range terms {
		if p := strings.Index(low, t); p >= 0 && (pos < 0 || p < pos) {
			pos = p
		}
	}
	start := 0
	if pos > 0 {
		runePos := len([]rune(bestLine[:pos]))
		if runePos > maxRunes/3 {
			start = runePos - maxRunes/3
		}
	}
	if start+maxRunes > len(runes) {
		start = len(runes) - maxRunes
	}
	if start < 0 {
		start = 0
	}
	chunk := strings.TrimSpace(string(runes[start : start+maxRunes]))
	if start > 0 {
		chunk = "..." + chunk
	}
	if start+maxRunes < len(runes) {
		chunk += "..."
	}
	return chunk
}

// ReadSection returns the markdown for an entire doc (when section is empty)
// or one specific h2/h3 section matching title or anchor ID.
func ReadSection(slug, section string) (title, content string, ok bool) {
	doc, found := Get(slug)
	if !found {
		return "", "", false
	}
	secQuery := strings.TrimSpace(section)
	if secQuery == "" {
		return doc.Title, doc.Markdown, true
	}
	secID := md.HeadingID(secQuery)
	secLow := strings.ToLower(secQuery)
	for _, s := range doc.Sections {
		if strings.EqualFold(s.Title, secQuery) || (secID != "" && s.ID == secID) {
			return doc.Title + " > " + s.Title, s.Content, true
		}
	}
	for _, s := range doc.Sections {
		if strings.Contains(strings.ToLower(s.Title), secLow) || (secID != "" && strings.Contains(s.ID, secID)) {
			return doc.Title + " > " + s.Title, s.Content, true
		}
	}
	return "", "", false
}

// FormatCatalog returns a compact, token-efficient table of contents for agents.
func FormatCatalog(category string) string {
	filter := strings.ToLower(strings.TrimSpace(category))
	var b strings.Builder
	matchedAny := false
	for _, group := range Categories() {
		if filter != "" && !strings.Contains(strings.ToLower(group.Name), filter) {
			continue
		}
		matchedAny = true
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("## ")
		b.WriteString(group.Name)
		b.WriteByte('\n')
		for _, d := range group.Docs {
			b.WriteString("- ")
			b.WriteString(d.Slug)
			b.WriteString(" | ")
			b.WriteString(d.Title)
			b.WriteString(": ")
			b.WriteString(d.Summary)
			if len(d.Sections) > 0 {
				var heads []string
				for _, s := range d.Sections {
					if s.Level == 2 {
						heads = append(heads, s.Title)
					}
				}
				if len(heads) > 0 {
					b.WriteString(" [sections: ")
					b.WriteString(strings.Join(heads, ", "))
					b.WriteByte(']')
				}
			}
			b.WriteByte('\n')
		}
	}
	if !matchedAny {
		var cats []string
		for _, g := range Categories() {
			cats = append(cats, g.Name)
		}
		return fmt.Sprintf("No documentation category matched %q. Available categories: %s.", category, strings.Join(cats, ", "))
	}
	return strings.TrimSpace(b.String())
}

// FormatSearch formats ranked search hits concisely for an agent tool response.
func FormatSearch(query string, limit int) string {
	hits := Search(query, limit)
	if len(hits) == 0 {
		return fmt.Sprintf("No documentation matched %q. Call list_docs to browse all topics.", strings.TrimSpace(query))
	}
	var b strings.Builder
	for i, h := range hits {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(fmt.Sprintf("%d. %s", i+1, h.Slug))
		if h.SectionTitle != "" {
			b.WriteString(" # ")
			b.WriteString(h.SectionTitle)
		}
		b.WriteString(" (")
		b.WriteString(h.Title)
		b.WriteString(")\n   ")
		b.WriteString(h.Snippet)
	}
	return b.String()
}
