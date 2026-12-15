// Package desktoptool is the skill and the MCP server for one agent's computer.
// The runtime is not modified. The control plane serves the files. The guest
// process owns the browser.
package desktoptool

import "strings"

const (
	// SkillName is the skill the runtime loads from the agent directory.
	SkillName = "computer"
	// SkillFile is the skill path a bundle may carry.
	SkillFile = "skills/computer/SKILL.md"
	// SkillDir is the directory named by the skill path in agent.yaml.
	SkillDir = "skills/computer"
	// ServerName is the MCP server that exposes the tools.
	ServerName = "desktop"
	// ShimFile is the command file for that server. It has no credential.
	ShimFile = "mcp/desktop.yaml"
	// Heading marks the served instructions section.
	Heading = "## This computer"
	// SkillSummary is the one-line description in the skill file and agent.yaml.
	SkillSummary = "Open sites and fill forms on this agent's computer, and hand the screen back for a password, a code, or a captcha."

	// Tool names match the guest session. desktop_goto asks the person first.
	ToolOpen           = "desktop_open"
	ToolGoto           = "desktop_goto"
	ToolSnapshot       = "desktop_snapshot"
	ToolVisionSnapshot = "desktop_vision_snapshot"
	ToolClick          = "desktop_click"
	ToolType           = "desktop_type"
	ToolKey            = "desktop_key"
	ToolScroll         = "desktop_scroll"
	ToolHandback       = "desktop_handback"

	shimCommand = "/usr/local/bin/castbot-mcp"
)

const skillBody = `Use this browser or desktop when the person asks you to open a site, read a page, or fill a form. A medium machine (2 vCPU and 4 GiB) runs a lightweight browser session. A large machine (8 vCPU and 16 GiB) runs a full Linux desktop with a browser, terminal, and file manager.

Call desktop_open first. If it says the machine is too small, tell the person a lightweight browser needs at least a medium machine (2 vCPU and 4 GiB) and a full desktop needs a large machine (8 vCPU and 16 GiB). Do not keep trying.

Call desktop_goto with the address. That call asks the person before the page opens. Use only http and https addresses.

Call desktop_snapshot to read the page. Each control has a ref such as e1. Use that ref with desktop_click, desktop_type, desktop_key, and desktop_scroll. Take a new snapshot after the page changes. A password field has no value in the snapshot.

When a page uses canvas, charts, or a PDF that desktop_snapshot cannot read, and redacted vision snapshots are enabled for this agent, you may call desktop_vision_snapshot. That call requires approval and masks password, one-time code, and card fields before capture.

When a step needs a password, a one-time code, a captcha, or a passkey, call desktop_handback and stop. Do not ask for those in the chat. Wait until the person gives control back, then take a new snapshot. An API key still uses the secret card, not the browser.

While the person has control, desktop_click, desktop_type, desktop_key, and desktop_scroll fail. Wait and try again after they give it back.

Do not pass user_id or agent_id. Downloads land in the workspace.

If these tools are not listed, the browser is not on this machine yet. Tell the person to replace the machine.`

// SkillMarkdown is the SKILL.md file, frontmatter plus body.
func SkillMarkdown() string {
	return "---\nname: " + SkillName + "\ndescription: " + SkillSummary + "\n---\n\n" + skillBody + "\n"
}

// Guide is the instructions section served with every bundle.
func Guide() string {
	return Heading + "\n\n" + skillBody + "\n"
}

// Instructions appends the guide when the heading is not already there.
func Instructions(base string) string {
	if strings.Contains(base, Heading) {
		return base
	}
	base = strings.TrimRight(base, "\n")
	if base == "" {
		return Guide()
	}
	return base + "\n\n" + Guide()
}

// ShimYAML is the MCP command file. It names the guest binary and no credential.
func ShimYAML() string {
	return "command: " + shimCommand + "\nargs:\n  - " + ServerName + "\n"
}

// MergeExtras adds the skill file and the shim. Those two paths win over a stored copy.
func MergeExtras(in map[string]string) map[string]string {
	out := make(map[string]string, len(in)+2)
	for name, body := range in {
		out[name] = body
	}
	out[SkillFile] = SkillMarkdown()
	out[ShimFile] = ShimYAML()
	return out
}

// Known reports whether name is one of the computer tools.
func Known(name string) bool {
	switch name {
	case ToolOpen, ToolGoto, ToolSnapshot, ToolVisionSnapshot, ToolClick, ToolType, ToolKey, ToolScroll, ToolHandback:
		return true
	default:
		return false
	}
}
