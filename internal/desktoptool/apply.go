package desktoptool

import (
	"strings"

	"gopkg.in/yaml.v3"
)

// Apply adds the computer skill, the desktop MCP server, and the tool
// permissions with vision snapshots denied by default.
func Apply(text string) string {
	return ApplyWithVision(text, false)
}

// ApplyWithVision adds the computer skill, the desktop MCP server, and tool
// permissions. When visionOn is false, desktop_vision_snapshot is set to deny.
// When visionOn is true, desktop_vision_snapshot is set to ask.
func ApplyWithVision(text string, visionOn bool) string {
	if strings.TrimSpace(text) == "" {
		return text
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return text
	}
	if hasAlias(&doc) {
		return text
	}
	root := mappingRoot(&doc)
	if root == nil {
		return text
	}
	ensureSkill(root)
	ensureServer(root)
	ensurePerm(root, ToolOpen, "always-allow")
	ensurePerm(root, ToolGoto, "ask")
	ensurePerm(root, ToolSnapshot, "always-allow")
	if visionOn {
		ensurePerm(root, ToolVisionSnapshot, "ask")
	} else {
		ensurePerm(root, ToolVisionSnapshot, "deny")
	}
	ensurePerm(root, ToolClick, "always-allow")
	ensurePerm(root, ToolType, "always-allow")
	ensurePerm(root, ToolKey, "always-allow")
	ensurePerm(root, ToolScroll, "always-allow")
	ensurePerm(root, ToolHandback, "always-allow")
	raw, err := yaml.Marshal(&doc)
	if err != nil || strings.TrimSpace(string(raw)) == "" {
		return text
	}
	return string(raw)
}

func skillNode() *yaml.Node {
	item := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	setScalar(item, "name", SkillName)
	setScalar(item, "description", SkillSummary)
	setScalar(item, "path", SkillDir)
	return item
}

func ensureSkill(root *yaml.Node) {
	skills := mapGet(root, "skills")
	if skills != nil && skills.Kind == yaml.MappingNode {
		seq := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for i := 0; i+1 < len(skills.Content); i += 2 {
			name := strings.TrimSpace(skills.Content[i].Value)
			if name == "" || name == SkillName {
				continue
			}
			seq.Content = append(seq.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name})
		}
		seq.Content = append(seq.Content, skillNode())
		setKey(root, "skills", seq)
		return
	}
	if skills != nil && skills.Kind != yaml.SequenceNode {
		return
	}
	if skills == nil {
		skills = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		setKey(root, "skills", skills)
	}
	for i, item := range skills.Content {
		if item.Kind == yaml.MappingNode && mapScalar(item, "name") == SkillName {
			setScalar(item, "name", SkillName)
			setScalar(item, "description", SkillSummary)
			setScalar(item, "path", SkillDir)
			return
		}
		if item.Kind == yaml.ScalarNode && strings.TrimSpace(item.Value) == SkillName {
			skills.Content[i] = skillNode()
			return
		}
	}
	skills.Content = append(skills.Content, skillNode())
}

func ensureServer(root *yaml.Node) {
	tools := mapChild(root, "tools")
	if tools == nil {
		tools = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		setKey(root, "tools", tools)
	}
	mcp := mapGet(tools, "mcp")
	if mcp != nil && mcp.Kind != yaml.SequenceNode && mcp.Kind != yaml.MappingNode {
		return
	}
	if mcp != nil && mcp.Kind == yaml.MappingNode {
		seq := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for i := 0; i+1 < len(mcp.Content); i += 2 {
			name := strings.TrimSpace(mcp.Content[i].Value)
			if name == "" || name == ServerName {
				continue
			}
			seq.Content = append(seq.Content, keepMCP(name, mcp.Content[i+1]))
		}
		seq.Content = append(seq.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: ServerName})
		setKey(tools, "mcp", seq)
		return
	}
	if mcp == nil {
		mcp = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		setKey(tools, "mcp", mcp)
	}
	for _, item := range mcp.Content {
		if itemName(item) == ServerName {
			return
		}
	}
	mcp.Content = append(mcp.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: ServerName})
}

func keepMCP(name string, node *yaml.Node) *yaml.Node {
	if node != nil && node.Kind == yaml.ScalarNode {
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}
	}
	item := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	setScalar(item, "name", name)
	if node == nil || node.Kind != yaml.MappingNode {
		return item
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		key := node.Content[i].Value
		if key == "name" || key == "server" {
			continue
		}
		item.Content = append(item.Content, node.Content[i], node.Content[i+1])
	}
	return item
}

func ensurePerm(root *yaml.Node, name, level string) {
	harness := mapChild(root, "harness")
	if harness == nil {
		harness = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		setKey(root, "harness", harness)
	}
	perms := mapChild(harness, "permissions")
	if perms == nil {
		perms = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		setKey(harness, "permissions", perms)
	}
	setScalar(perms, name, level)
}

func itemName(n *yaml.Node) string {
	if n == nil {
		return ""
	}
	if n.Kind == yaml.ScalarNode {
		return strings.TrimSpace(n.Value)
	}
	if n.Kind == yaml.MappingNode {
		if name := mapScalar(n, "name"); name != "" {
			return name
		}
		return mapScalar(n, "server")
	}
	return ""
}

func mappingRoot(doc *yaml.Node) *yaml.Node {
	if doc == nil {
		return nil
	}
	n := doc
	if n.Kind == yaml.DocumentNode {
		if len(n.Content) != 1 {
			return nil
		}
		n = n.Content[0]
	}
	if n.Kind != yaml.MappingNode {
		return nil
	}
	return n
}

func hasAlias(n *yaml.Node) bool {
	if n == nil {
		return false
	}
	if n.Kind == yaml.AliasNode || n.Alias != nil {
		return true
	}
	for _, child := range n.Content {
		if hasAlias(child) {
			return true
		}
	}
	return false
}

func mapGet(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func mapChild(m *yaml.Node, key string) *yaml.Node {
	n := mapGet(m, key)
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	return n
}

func mapScalar(m *yaml.Node, key string) string {
	n := mapGet(m, key)
	if n == nil || n.Kind != yaml.ScalarNode {
		return ""
	}
	return strings.TrimSpace(n.Value)
}

func setScalar(m *yaml.Node, key, value string) {
	setKey(m, key, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value})
}

func setKey(m *yaml.Node, key string, val *yaml.Node) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content[i+1] = val
			return
		}
	}
	m.Content = append(m.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		val,
	)
}
