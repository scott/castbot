package md

import (
	"html"
	"strconv"
	"strings"
	"unicode"

	"github.com/microcosm-cc/bluemonday"
	nethtml "golang.org/x/net/html"
)

var docPolicy = newDocPolicy()

func newDocPolicy() *bluemonday.Policy {
	p := newPolicy()
	p.AllowRelativeURLs(true)
	return p
}

// HeadingID turns heading text into a stable lowercase anchor slug matching
// GitHub-style markdown anchor conventions.
func HeadingID(text string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(text)) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
			prevDash = false
		case r == '-' || unicode.IsSpace(r):
			if b.Len() > 0 && !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	return strings.Trim(b.String(), "-")
}

// RenderDoc renders trusted repository documentation markdown into safe HTML.
// Relative markdown links are rewritten via resolveLink (returning "" unwraps
// the link), and h2/h3 headings receive stable id attributes for in-page TOCs.
func RenderDoc(src string, resolveLink func(string) string) string {
	raw, err := goldmarkHTML(src)
	if err != nil {
		return "<p>" + html.EscapeString(src) + "</p>"
	}
	safe := docPolicy.Sanitize(prepareHTML(raw))
	nodes := parseFragment(safe)
	root := &nethtml.Node{Type: nethtml.ElementNode, Data: "div"}
	for _, n := range nodes {
		root.AppendChild(n)
	}
	seenIDs := map[string]int{}
	transformDoc(root, resolveLink, seenIDs)
	return strings.TrimSpace(renderChildren(root))
}

func transformDoc(n *nethtml.Node, resolveLink func(string) string, seenIDs map[string]int) {
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		if c.Type == nethtml.ElementNode {
			switch c.Data {
			case "h5", "h6":
				c.Data = "h4"
			case "h2", "h3":
				assignHeadingID(c, seenIDs)
			case "a":
				fixDocLink(c, resolveLink)
			case "input":
				replaceTask(c)
			case "pre":
				wrapCode(c, false)
			case "table":
				wrapTable(c)
			case "th", "td":
				markNumCell(c)
			}
			if c.Parent != nil {
				transformDoc(c, resolveLink, seenIDs)
			}
		}
		c = next
	}
}

func assignHeadingID(n *nethtml.Node, seen map[string]int) {
	base := HeadingID(nodeText(n))
	if base == "" {
		return
	}
	id := base
	if count := seen[base]; count > 0 {
		id = base + "-" + strconv.Itoa(count)
	}
	seen[base]++
	setAttr(n, "id", id)
}

func nodeText(n *nethtml.Node) string {
	var b strings.Builder
	var walk func(*nethtml.Node)
	walk = func(cur *nethtml.Node) {
		if cur.Type == nethtml.TextNode {
			b.WriteString(cur.Data)
		}
		for c := cur.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

func fixDocLink(n *nethtml.Node, resolveLink func(string) string) {
	href := strings.TrimSpace(attr(n, "href"))
	if href == "" {
		unwrap(n)
		return
	}
	if schemeOK(href) {
		n.Attr = []nethtml.Attribute{
			{Key: "href", Val: href},
			{Key: "target", Val: "_blank"},
			{Key: "rel", Val: "noopener noreferrer nofollow"},
		}
		return
	}
	if strings.HasPrefix(href, "#") {
		anchor := HeadingID(strings.TrimPrefix(href, "#"))
		if anchor == "" {
			unwrap(n)
			return
		}
		n.Attr = []nethtml.Attribute{{Key: "href", Val: "#" + anchor}}
		return
	}
	if resolveLink != nil {
		if target := strings.TrimSpace(resolveLink(href)); strings.HasPrefix(target, "/") && !strings.HasPrefix(target, "//") {
			n.Attr = []nethtml.Attribute{{Key: "href", Val: target}}
			return
		}
	}
	unwrap(n)
}
