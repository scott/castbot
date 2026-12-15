package desktoptool

// MCPTools is the tool list the guest MCP server returns.
// Schemas name only the fields the session reads.
func MCPTools() []any {
	empty := map[string]any{"type": "object", "properties": map[string]any{}}
	return []any{
		tool(ToolOpen, "Open this agent's computer. On a small machine this refuses and does not start the browser.", empty),
		tool(ToolGoto, "Open an http or https address. The person is asked first.", map[string]any{
			"type": "object",
			"properties": map[string]any{
				"url": map[string]any{"type": "string", "description": "The address to open."},
			},
			"required": []string{"url"},
		}),
		tool(ToolSnapshot, "Read the controls on the current page. Each line has a ref such as e1.", empty),
		tool(ToolVisionSnapshot, "Capture a redacted JPEG screenshot of the current page for canvas, PDF, or visual inspection. Off by default unless enabled on this agent. Password, OTP, and secret fields are masked automatically.", empty),
		tool(ToolClick, "Activate the control with this ref from the latest snapshot.", refSchema()),
		tool(ToolType, "Type into the control with this ref. Do not use this for a password, a code, or a passkey.", map[string]any{
			"type": "object",
			"properties": map[string]any{
				"ref":  map[string]any{"type": "string", "description": "The ref from the latest snapshot."},
				"text": map[string]any{"type": "string", "description": "The text to type."},
			},
			"required": []string{"ref", "text"},
		}),
		tool(ToolKey, "Press one key. Enter, Tab, Escape, Backspace, Delete, arrows, Home, End, PageUp, or PageDown.", map[string]any{
			"type": "object",
			"properties": map[string]any{
				"key": map[string]any{"type": "string", "description": "The key name."},
			},
			"required": []string{"key"},
		}),
		tool(ToolScroll, "Scroll the page. A positive dy scrolls down.", map[string]any{
			"type": "object",
			"properties": map[string]any{
				"dy": map[string]any{"type": "integer", "description": "Pixels, from -2000 to 2000."},
			},
			"required": []string{"dy"},
		}),
		tool(ToolHandback, "Give the computer to the person for a password, a code, a captcha, or a passkey. Then wait.", empty),
	}
}

func tool(name, description string, schema map[string]any) map[string]any {
	return map[string]any{"name": name, "description": description, "inputSchema": schema}
}

func refSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"ref": map[string]any{"type": "string", "description": "The ref from the latest snapshot."},
		},
		"required": []string{"ref"},
	}
}
