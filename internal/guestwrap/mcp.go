package guestwrap

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/scott/castbot/internal/agentskill"
	"github.com/scott/castbot/internal/chattool"
	"github.com/scott/castbot/internal/desktoptool"
	"github.com/scott/castbot/internal/docstool"
	"github.com/scott/castbot/internal/egresscontract"
	"github.com/scott/castbot/internal/grouptool"
	"github.com/scott/castbot/internal/machinetool"
	"github.com/scott/castbot/internal/memorytool"
	pagedoc "github.com/scott/castbot/internal/page"
	"github.com/scott/castbot/internal/pagetool"
	"github.com/scott/castbot/internal/routinetool"
	"github.com/scott/castbot/internal/secretask"
	"github.com/scott/castbot/internal/selftool"
	"github.com/scott/castbot/internal/settingstool"
)

// ServeMCP speaks newline-delimited JSON-RPC on stdin and stdout.
// It returns when stdin ends. A missing egress becomes a JSON-RPC error
// and does not block.
func ServeMCP(server, base string, in io.Reader, out io.Writer) error {
	if !allowedMCP(server) {
		return errMCP
	}
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64*1024), 2<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var msg rpcMessage
		if err := json.Unmarshal(line, &msg); err != nil {
			if err := writeJSON(out, rpcError(nil, egresscontract.Rejected)); err != nil {
				return err
			}
			continue
		}
		if msg.Method == "" || msg.ID == nil {
			continue
		}
		switch msg.Method {
		case "initialize":
			proto := "2024-11-05"
			var params struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			_ = json.Unmarshal(msg.Params, &params)
			if strings.HasPrefix(params.ProtocolVersion, "202") {
				proto = params.ProtocolVersion
			}
			if err := writeJSON(out, rpcResult(msg.ID, map[string]any{
				"protocolVersion": proto,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "castbot-" + server, "version": "1"},
			})); err != nil {
				return err
			}
		case "ping":
			if err := writeJSON(out, rpcResult(msg.ID, map[string]any{})); err != nil {
				return err
			}
		case "tools/list":
			if server == "request_secret" {
				if err := writeJSON(out, rpcResult(msg.ID, map[string]any{"tools": []any{requestSecretTool(), deleteSecretTool()}})); err != nil {
					return err
				}
				continue
			}
			if server == agentskill.ServerName {
				if err := writeJSON(out, rpcResult(msg.ID, map[string]any{"tools": agentTools()})); err != nil {
					return err
				}
				continue
			}
			if server == desktoptool.ServerName {
				if err := writeJSON(out, rpcResult(msg.ID, map[string]any{"tools": desktoptool.MCPTools()})); err != nil {
					return err
				}
				continue
			}
			reply, err := postJSON(base+"/mcp", egresscontract.MCPCall{Server: server, Message: json.RawMessage(line)}, 60*time.Second)
			if err != nil {
				if err := writeJSON(out, rpcError(msg.ID, egresscontract.NotConnected)); err != nil {
					return err
				}
				continue
			}
			if err := writeRaw(out, reply); err != nil {
				return err
			}
		case "tools/call":
			if server == "request_secret" {
				text, isErr := callSecret(base, msg.Params)
				if err := writeJSON(out, rpcResult(msg.ID, toolResult(text, isErr))); err != nil {
					return err
				}
				continue
			}
			if server == agentskill.ServerName {
				text, isErr := callAgents(base, msg.Params)
				if err := writeJSON(out, rpcResult(msg.ID, toolResult(text, isErr))); err != nil {
					return err
				}
				continue
			}
			if server == desktoptool.ServerName {
				if err := writeJSON(out, rpcResult(msg.ID, callDesktop(base, msg.Params))); err != nil {
					return err
				}
				continue
			}
			reply, err := postJSON(base+"/mcp", egresscontract.MCPCall{Server: server, Message: json.RawMessage(line)}, 60*time.Second)
			if err != nil {
				if err := writeJSON(out, rpcError(msg.ID, egresscontract.NotConnected)); err != nil {
					return err
				}
				continue
			}
			if err := writeRaw(out, reply); err != nil {
				return err
			}
		default:
			if err := writeJSON(out, rpcError(msg.ID, egresscontract.Rejected)); err != nil {
				return err
			}
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return nil
}

func allowedMCP(server string) bool {
	switch server {
	case "request_secret", agentskill.ServerName, desktoptool.ServerName:
		return true
	default:
		return egresscontract.KnownProvider(server)
	}
}

func agentTools() []any {
	tools := []any{
		map[string]any{
			"name":        agentskill.ToolCreate,
			"description": "Create a new agent in this account from a description or a starter template slug the person in this chat asked for.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"description": map[string]any{"type": "string", "description": "What the new agent should do, in the person's words. Optional when template is provided."},
					"template":    map[string]any{"type": "string", "description": "Optional starter template slug from list_agent_templates."},
					"name":        map[string]any{"type": "string", "description": "Optional name the person asked for."},
				},
			},
		},
		map[string]any{
			"name":        agentskill.ToolTemplates,
			"description": "List curated starter agent templates available in CastBot.",
			"inputSchema": map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		map[string]any{
			"name":        agentskill.ToolList,
			"description": "List the agents in this account.",
			"inputSchema": map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		map[string]any{
			"name":        routinetool.ToolList,
			"description": "List this agent's routines.",
			"inputSchema": map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		map[string]any{
			"name":        routinetool.ToolCreate,
			"description": "Create a routine for this agent when the person asked for one.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":     map[string]any{"type": "string", "description": "Name the person asked for."},
					"cron":     map[string]any{"type": "string", "description": "5 fields: minute hour day month weekday."},
					"prompt":   map[string]any{"type": "string", "description": "What the agent should do."},
					"timezone": map[string]any{"type": "string", "description": "IANA time zone, only when the person named one."},
					"missed":   map[string]any{"type": "string", "enum": []string{"once", "skip"}, "description": "What happens when a run is missed, only when the person named it."},
					"approval": map[string]any{"type": "string", "enum": []string{"wait", "deny"}, "description": "What happens when a step needs approval, only when the person named it."},
				},
				"required": []string{"name", "cron", "prompt"},
			},
		},
		map[string]any{
			"name":        routinetool.ToolUpdate,
			"description": "Change one of this agent's routines. Set enabled to false to pause and true to resume.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":       map[string]any{"type": "string", "description": "Routine id from list_routines."},
					"name":     map[string]any{"type": "string"},
					"cron":     map[string]any{"type": "string", "description": "5 fields: minute hour day month weekday."},
					"prompt":   map[string]any{"type": "string"},
					"timezone": map[string]any{"type": "string", "description": "IANA time zone."},
					"missed":   map[string]any{"type": "string", "enum": []string{"once", "skip"}},
					"approval": map[string]any{"type": "string", "enum": []string{"wait", "deny"}},
					"enabled":  map[string]any{"type": "boolean", "description": "False pauses the routine. True resumes it."},
				},
				"required": []string{"id"},
			},
		},
		map[string]any{
			"name":        routinetool.ToolDelete,
			"description": "Delete one of this agent's routines.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id": map[string]any{"type": "string", "description": "Routine id from list_routines."},
				},
				"required": []string{"id"},
			},
		},
		map[string]any{
			"name":        routinetool.ToolRun,
			"description": "Start one of this agent's routines now, in its own thread. Only when the person asked.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id": map[string]any{"type": "string", "description": "Routine id from list_routines."},
				},
				"required": []string{"id"},
			},
		},
	}
	for _, spec := range grouptool.Specs() {
		tools = append(tools, organizeSchema(spec))
	}
	for _, spec := range selftool.Specs() {
		tools = append(tools, selfSchema(spec))
	}
	for _, spec := range machinetool.Specs() {
		tools = append(tools, machineSchema(spec))
	}
	for _, spec := range chattool.Specs() {
		tools = append(tools, chatSchema(spec))
	}
	for _, spec := range settingstool.Specs() {
		tools = append(tools, settingsSchema(spec))
	}
	for _, spec := range pagetool.Specs() {
		tools = append(tools, pageSchema(spec))
	}
	for _, spec := range docstool.Specs() {
		tools = append(tools, docsSchema(spec))
	}
	for _, spec := range memorytool.Specs() {
		tools = append(tools, memorySchema(spec))
	}
	return tools
}

func organizeSchema(spec grouptool.Spec) map[string]any {
	props := map[string]any{}
	var required []string
	group := map[string]any{"type": "string", "description": "Group title or id."}
	people := map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "People on this account, by name or email."}
	switch spec.Name {
	case grouptool.ToolCreateGroup:
		props["title"] = map[string]any{"type": "string", "description": "Title the person asked for."}
		props["agents"] = map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "At least two of this person's agents, by name or id."}
		props["people"] = people
		required = []string{"title", "agents"}
	case grouptool.ToolUpdateGroup:
		props["group"] = group
		props["title"] = map[string]any{"type": "string", "description": "New title."}
		required = []string{"group", "title"}
	case grouptool.ToolAddMembers, grouptool.ToolRemoveMembers:
		props["group"] = group
		props["agents"] = map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Agent names or ids."}
		props["people"] = people
		required = []string{"group"}
	case grouptool.ToolDeleteGroup, grouptool.ToolPinGroup, grouptool.ToolUnpinGroup:
		props["group"] = group
		required = []string{"group"}
	case grouptool.ToolCreateSection:
		props["name"] = map[string]any{"type": "string", "description": "Section name."}
		required = []string{"name"}
	case grouptool.ToolRenameSection:
		props["section"] = map[string]any{"type": "string", "description": "Section name or id."}
		props["name"] = map[string]any{"type": "string", "description": "New name."}
		required = []string{"section", "name"}
	case grouptool.ToolDeleteSection:
		props["section"] = map[string]any{"type": "string", "description": "Section name or id."}
		required = []string{"section"}
	case grouptool.ToolMoveAgents:
		props["agents"] = map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Agents to move, by name or id."}
		props["section"] = map[string]any{"type": "string", "description": "Section name or id. Omit when out is true."}
		props["out"] = map[string]any{"type": "boolean", "description": "True puts the agents back in Agents."}
		required = []string{"agents"}
	case grouptool.ToolPlaceGroup:
		props["group"] = group
		props["section"] = map[string]any{"type": "string", "description": "Section name or id. Empty, or groups, puts the group back in Groups."}
		required = []string{"group"}
	}
	schema := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		schema["required"] = required
	}
	return map[string]any{
		"name":        spec.Name,
		"description": spec.Description,
		"inputSchema": schema,
	}
}

func machineSchema(spec machinetool.Spec) map[string]any {
	return map[string]any{
		"name":        spec.Name,
		"description": spec.Description,
		"inputSchema": map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		},
	}
}

func selfSchema(spec selftool.Spec) map[string]any {
	props := map[string]any{}
	var required []string
	if spec.Query {
		queryDesc := "Words to match. Omit unless the person asked to look for a word."
		if spec.QueryRequired {
			queryDesc = "Words to match."
			required = []string{"query"}
		}
		props["query"] = map[string]any{"type": "string", "description": queryDesc}
	}
	if spec.ID {
		props["id"] = map[string]any{"type": "string", "description": "Routine id from list_routines. Omit to list recent runs."}
	}
	schema := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		schema["required"] = required
	}
	return map[string]any{
		"name":        spec.Name,
		"description": spec.Description,
		"inputSchema": schema,
	}
}

func callAgents(base string, params json.RawMessage) (string, bool) {
	var call struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(params, &call); err != nil {
		return egresscontract.Rejected, true
	}
	var args struct {
		Description string `json:"description"`
		Name        string `json:"name"`
	}
	if len(call.Arguments) > 0 {
		_ = json.Unmarshal(call.Arguments, &args)
	}
	var payload any
	switch call.Name {
	case agentskill.ToolCreate:
		payload = map[string]any{
			"name": call.Name,
			"arguments": map[string]string{
				"description": args.Description,
				"name":        args.Name,
			},
		}
	case agentskill.ToolList, routinetool.ToolList:
		payload = map[string]any{"name": call.Name, "arguments": map[string]any{}}
	case routinetool.ToolCreate, routinetool.ToolUpdate, routinetool.ToolDelete, routinetool.ToolRun:
		forwarded, ok := routineForwardArgs(call.Arguments)
		if !ok {
			return egresscontract.Rejected, true
		}
		payload = map[string]any{"name": call.Name, "arguments": forwarded}
	default:
		if selftool.Known(call.Name) {
			forwarded, ok := selfForwardArgs(call.Arguments)
			if !ok {
				return egresscontract.Rejected, true
			}
			payload = map[string]any{"name": call.Name, "arguments": forwarded}
			break
		}
		if machinetool.Known(call.Name) {
			forwarded, ok := machineForwardArgs(call.Arguments)
			if !ok {
				return egresscontract.Rejected, true
			}
			payload = map[string]any{"name": call.Name, "arguments": forwarded}
			break
		}
		if chattool.Known(call.Name) {
			forwarded, ok := chatForwardArgs(call.Arguments)
			if !ok {
				return egresscontract.Rejected, true
			}
			payload = map[string]any{"name": call.Name, "arguments": forwarded}
			break
		}
		if settingstool.Known(call.Name) {
			forwarded, ok := settingsForwardArgs(call.Arguments)
			if !ok {
				return egresscontract.Rejected, true
			}
			payload = map[string]any{"name": call.Name, "arguments": forwarded}
			break
		}
		if pagetool.Known(call.Name) {
			forwarded, ok := pageForwardArgs(call.Arguments)
			if !ok {
				return egresscontract.Rejected, true
			}
			payload = map[string]any{"name": call.Name, "arguments": forwarded}
			break
		}
		if docstool.Known(call.Name) {
			forwarded, ok := docsForwardArgs(call.Arguments)
			if !ok {
				return egresscontract.Rejected, true
			}
			payload = map[string]any{"name": call.Name, "arguments": forwarded}
			break
		}
		if memorytool.Known(call.Name) {
			forwarded, ok := memoryForwardArgs(call.Arguments)
			if !ok {
				return egresscontract.Rejected, true
			}
			payload = map[string]any{"name": call.Name, "arguments": forwarded}
			break
		}
		if !grouptool.Known(call.Name) {
			return egresscontract.Rejected, true
		}
		forwarded, ok := groupForwardArgs(call.Arguments)
		if !ok {
			return egresscontract.Rejected, true
		}
		payload = map[string]any{"name": call.Name, "arguments": forwarded}
	}
	body, err := postJSON(base+"/agents", payload, 60*time.Second)
	if err != nil {
		return egresscontract.NotConnected, true
	}
	var result struct {
		Text  string `json:"text"`
		Error bool   `json:"error"`
	}
	if err := json.Unmarshal(body, &result); err != nil || strings.TrimSpace(result.Text) == "" {
		return egresscontract.Rejected, true
	}
	return result.Text, result.Error
}

func selfForwardArgs(raw json.RawMessage) (map[string]any, bool) {
	if strings.TrimSpace(string(raw)) == "" || string(raw) == "null" {
		return map[string]any{}, true
	}
	var args map[string]any
	if err := json.Unmarshal(raw, &args); err != nil || args == nil {
		return nil, false
	}
	out := map[string]any{}
	if q, ok := args["query"].(string); ok {
		out["query"] = q
	}
	if id, ok := args["id"].(string); ok {
		out["id"] = id
	}
	return out, true
}

func machineForwardArgs(raw json.RawMessage) (map[string]any, bool) {
	if strings.TrimSpace(string(raw)) == "" || string(raw) == "null" {
		return map[string]any{}, true
	}
	var args map[string]any
	if err := json.Unmarshal(raw, &args); err != nil || args == nil {
		return nil, false
	}
	return map[string]any{}, true
}

func docsSchema(spec docstool.Spec) map[string]any {
	props := map[string]any{}
	var required []string
	switch spec.Name {
	case docstool.ToolList:
		props["category"] = map[string]any{"type": "string", "description": "Optional category filter (for example Setup, Connections, Agents, Automation, Security, or Skills)."}
	case docstool.ToolSearch:
		props["query"] = map[string]any{"type": "string", "description": "Keywords to search across CastBot documentation."}
		props["limit"] = map[string]any{"type": "integer", "description": "Maximum number of results to return (default 8, max 20)."}
		required = []string{"query"}
	case docstool.ToolRead:
		props["slug"] = map[string]any{"type": "string", "description": "Documentation page slug from list_docs or search_docs (for example install, connections, connections/slack, providers)."}
		props["section"] = map[string]any{"type": "string", "description": "Optional heading title or anchor ID to read only that section and save tokens."}
		required = []string{"slug"}
	}
	schema := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		schema["required"] = required
	}
	return map[string]any{
		"name":        spec.Name,
		"description": spec.Description,
		"inputSchema": schema,
	}
}

func docsForwardArgs(raw json.RawMessage) (map[string]any, bool) {
	if strings.TrimSpace(string(raw)) == "" || string(raw) == "null" {
		return map[string]any{}, true
	}
	var args map[string]any
	if err := json.Unmarshal(raw, &args); err != nil || args == nil {
		return nil, false
	}
	out := map[string]any{}
	for _, key := range []string{"category", "query", "slug", "section"} {
		if v, ok := args[key].(string); ok {
			out[key] = v
		}
	}
	if v, ok := args["limit"].(float64); ok && v > 0 {
		out["limit"] = int(v)
	}
	return out, true
}

func memorySchema(spec memorytool.Spec) map[string]any {
	props := map[string]any{}
	var required []string
	switch spec.Name {
	case memorytool.ToolSearchMemory:
		props["query"] = map[string]any{"type": "string", "description": "Keywords to search across this agent's past chat threads and routine runs."}
		props["limit"] = map[string]any{"type": "integer", "description": "Maximum number of results to return (default 10, max 25)."}
		required = []string{"query"}
	case memorytool.ToolListKnowledge:
		// No required arguments.
	case memorytool.ToolSearchKnowledge:
		props["query"] = map[string]any{"type": "string", "description": "Keywords to search across shared workspace knowledge notes."}
		props["limit"] = map[string]any{"type": "integer", "description": "Maximum number of results to return (default 10, max 25)."}
		required = []string{"query"}
	case memorytool.ToolReadKnowledge:
		props["slug"] = map[string]any{"type": "string", "description": "Shared workspace knowledge note slug from list_knowledge or search_knowledge."}
		required = []string{"slug"}
	}
	schema := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		schema["required"] = required
	}
	return map[string]any{
		"name":        spec.Name,
		"description": spec.Description,
		"inputSchema": schema,
	}
}

func memoryForwardArgs(raw json.RawMessage) (map[string]any, bool) {
	if strings.TrimSpace(string(raw)) == "" || string(raw) == "null" {
		return map[string]any{}, true
	}
	var args map[string]any
	if err := json.Unmarshal(raw, &args); err != nil || args == nil {
		return nil, false
	}
	out := map[string]any{}
	for _, key := range []string{"query", "slug"} {
		if v, ok := args[key].(string); ok {
			out[key] = v
		}
	}
	if v, ok := args["limit"].(float64); ok && v > 0 {
		out["limit"] = int(v)
	}
	return out, true
}

func chatSchema(spec chattool.Spec) map[string]any {
	props := map[string]any{}
	var required []string
	if spec.Thread {
		props["thread"] = map[string]any{"type": "string", "description": "Thread title or id. Leave it out when only one thread matches."}
	}
	if spec.Emoji {
		choices := chattool.EmojiChoices()
		allowed := make([]string, len(choices))
		for i, c := range choices {
			allowed[i] = c.Emoji
		}
		props["emoji"] = map[string]any{
			"type":        "string",
			"description": "Emoji reaction: 👍, 👎, ❤️, 🎉, 👀, or 🤔.",
			"enum":        allowed,
		}
		required = append(required, "emoji")
	}
	schema := map[string]any{
		"type":       "object",
		"properties": props,
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return map[string]any{
		"name":        spec.Name,
		"description": spec.Description,
		"inputSchema": schema,
	}
}

func settingsSchema(spec settingstool.Spec) map[string]any {
	props := map[string]any{}
	var required []string
	for _, arg := range spec.Args {
		props[arg.Name] = map[string]any{"type": "string", "description": arg.Description}
		if arg.Required {
			required = append(required, arg.Name)
		}
	}
	schema := map[string]any{
		"type":       "object",
		"properties": props,
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return map[string]any{
		"name":        spec.Name,
		"description": spec.Description,
		"inputSchema": schema,
	}
}

func pageSchema(spec pagetool.Spec) map[string]any {
	props := map[string]any{}
	var required []string
	page := map[string]any{"type": "string", "description": "Page id or token."}
	title := map[string]any{"type": "string", "description": "Title, up to 80 characters."}
	document := map[string]any{
		"description": pagedoc.Shape(),
		"oneOf": []any{
			map[string]any{
				"type":        "object",
				"description": "The page document.",
				"required":    []any{"v", "blocks"},
				"properties": map[string]any{
					"v":      map[string]any{"type": "integer", "description": "Always 1."},
					"blocks": map[string]any{"type": "array", "minItems": 1, "maxItems": 40, "description": "Stacked regions. The description lists each block type.", "items": map[string]any{"type": "object"}},
				},
				"additionalProperties": false,
			},
			map[string]any{"type": "string", "description": "The same JSON object encoded as one string."},
		},
	}
	switch spec.Name {
	case pagetool.ToolCreate:
		props["title"] = title
		props["document"] = document
		required = []string{"title", "document"}
	case pagetool.ToolUpdate:
		props["page"] = page
		props["document"] = document
		props["revision"] = map[string]any{"type": "integer", "description": "Revision from read_page. Omit to write over the current document."}
		required = []string{"page", "document"}
	case pagetool.ToolRename:
		props["page"] = page
		props["title"] = title
		required = []string{"page", "title"}
	case pagetool.ToolDelete, pagetool.ToolRead:
		props["page"] = page
		required = []string{"page"}
	case pagetool.ToolShare:
		props["page"] = page
		props["visibility"] = map[string]any{"type": "string", "description": "only_you, workspace, invited, or link."}
		props["people"] = map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "People in this workspace, by name, email, or id. Used when visibility is invited."}
		props["agents"] = map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Agents in this workspace, by name or id. Used when visibility is invited."}
		required = []string{"page", "visibility"}
	}
	schema := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		schema["required"] = required
	}
	return map[string]any{
		"name":        spec.Name,
		"description": spec.Description,
		"inputSchema": schema,
	}
}

func pageForwardArgs(raw json.RawMessage) (map[string]any, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return map[string]any{}, true
	}
	var args map[string]json.RawMessage
	if err := json.Unmarshal(raw, &args); err != nil || args == nil {
		return nil, false
	}
	out := map[string]any{}
	for _, key := range []string{"page", "title", "visibility"} {
		value, ok := args[key]
		if !ok || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			continue
		}
		var text string
		if json.Unmarshal(value, &text) != nil {
			return nil, false
		}
		out[key] = text
	}
	if value, ok := args["document"]; ok && !bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
		if !json.Valid(value) {
			return nil, false
		}
		out["document"] = json.RawMessage(bytes.TrimSpace(value))
	}
	if value, ok := args["revision"]; ok && !bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
		var n int
		if json.Unmarshal(value, &n) != nil {
			return nil, false
		}
		out["revision"] = n
	}
	for _, key := range []string{"people", "agents"} {
		value, ok := args[key]
		if !ok || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			continue
		}
		var list []string
		if json.Unmarshal(value, &list) != nil {
			return nil, false
		}
		out[key] = list
	}
	return out, true
}

func settingsForwardArgs(raw json.RawMessage) (map[string]any, bool) {
	if strings.TrimSpace(string(raw)) == "" || string(raw) == "null" {
		return map[string]any{}, true
	}
	var args map[string]any
	if err := json.Unmarshal(raw, &args); err != nil || args == nil {
		return nil, false
	}
	out := map[string]any{}
	for _, key := range []string{"name", "theme"} {
		value, ok := args[key]
		if !ok {
			continue
		}
		text, ok := value.(string)
		if !ok {
			return nil, false
		}
		out[key] = text
	}
	return out, true
}

func chatForwardArgs(raw json.RawMessage) (map[string]any, bool) {
	if strings.TrimSpace(string(raw)) == "" || string(raw) == "null" {
		return map[string]any{}, true
	}
	var args map[string]any
	if err := json.Unmarshal(raw, &args); err != nil || args == nil {
		return nil, false
	}
	out := map[string]any{}
	for _, key := range []string{"thread", "emoji"} {
		if value, ok := args[key]; ok {
			text, ok := value.(string)
			if !ok {
				return nil, false
			}
			out[key] = text
		}
	}
	return out, true
}

func groupForwardArgs(raw json.RawMessage) (map[string]any, bool) {
	if strings.TrimSpace(string(raw)) == "" || string(raw) == "null" {
		return map[string]any{}, true
	}
	var args map[string]any
	if err := json.Unmarshal(raw, &args); err != nil || args == nil {
		return nil, false
	}
	delete(args, "user_id")
	delete(args, "agent_id")
	return args, true
}

func routineForwardArgs(raw json.RawMessage) (map[string]any, bool) {
	if strings.TrimSpace(string(raw)) == "" {
		return map[string]any{}, true
	}
	var args map[string]any
	if err := json.Unmarshal(raw, &args); err != nil || args == nil {
		return nil, false
	}
	delete(args, "user_id")
	delete(args, "agent_id")
	return args, true
}

func requestSecretTool() map[string]any {
	return map[string]any{
		"name":        secretask.ToolSave,
		"description": "Ask to connect a catalog service, or to save a new API key. Pass connection as the catalog id, such as github or digitalocean. For any other API pass name, an environment variable such as SERVICE_API_KEY, plus reason and an optional label. Leave connection empty for a named key. The value is saved on the host and is not returned. A successful save is available on the next turn. The result is saved, declined, expired, already_configured, or rejected.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"connection": map[string]any{"type": "string", "description": "Catalog connection id."},
				"name":       map[string]any{"type": "string", "description": "Environment name for a new API key. Capital letters, digits, and underscores."},
				"reason":     map[string]any{"type": "string"},
				"label":      map[string]any{"type": "string", "description": "Short title for the card."},
			},
		},
	}
}

func deleteSecretTool() map[string]any {
	return map[string]any{
		"name":        secretask.ToolDelete,
		"description": "Ask to delete a saved API key. Pass the same name used to save it, and a reason. The person approves on a card before the key is deleted. The result is deleted, declined, expired, or not_found.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name":   map[string]any{"type": "string"},
				"reason": map[string]any{"type": "string"},
			},
			"required": []string{"name"},
		},
	}
}

func callSecret(base string, params json.RawMessage) (string, bool) {
	var call struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	_ = json.Unmarshal(params, &call)
	var args struct {
		Connection string `json:"connection"`
		Reason     string `json:"reason"`
		Name       string `json:"name"`
		Label      string `json:"label"`
	}
	_ = json.Unmarshal(call.Arguments, &args)
	req := egresscontract.SecretCall{Reason: args.Reason, Name: args.Name, Label: args.Label}
	switch call.Name {
	case secretask.ToolDelete:
		if !egresscontract.EnvName(strings.ToUpper(strings.TrimSpace(args.Name))) {
			return egresscontract.Rejected, true
		}
		req.Action = "delete"
		req.Name = strings.ToUpper(strings.TrimSpace(args.Name))
	case secretask.ToolSave:
		if strings.TrimSpace(args.Connection) == "" && strings.TrimSpace(args.Name) != "" {
			if !egresscontract.EnvName(strings.ToUpper(strings.TrimSpace(args.Name))) {
				return egresscontract.Rejected, true
			}
			req.Action = "save"
			req.Name = strings.ToUpper(strings.TrimSpace(args.Name))
			break
		}
		if !egresscontract.KnownProvider(args.Connection) {
			return egresscontract.Rejected, true
		}
		req.Action = "save"
		req.Connection = args.Connection
	default:
		return egresscontract.Rejected, true
	}
	body, err := postJSON(base+"/secret-request", req, 61*time.Minute)
	if err != nil {
		return egresscontract.NotConnected, true
	}
	var result egresscontract.SecretResult
	if err := json.Unmarshal(body, &result); err != nil {
		return egresscontract.Rejected, true
	}
	if egresscontract.KnownSecretResult(result.Result) {
		return result.Result, false
	}
	return egresscontract.SafeMessage(result.Error), true
}

func toolResult(text string, isErr bool) map[string]any {
	return map[string]any{
		"content": []any{map[string]any{"type": "text", "text": text}},
		"isError": isErr,
	}
}

type rpcMessage struct {
	ID     *json.RawMessage `json:"id"`
	Method string           `json:"method"`
	Params json.RawMessage  `json:"params"`
}

func rpcResult(id *json.RawMessage, result any) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "id": id, "result": result}
}

func rpcError(id *json.RawMessage, message string) map[string]any {
	if id == nil {
		empty := json.RawMessage("null")
		id = &empty
	}
	return map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error":   map[string]any{"code": -32000, "message": message},
	}
}

func writeJSON(out io.Writer, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = out.Write(append(raw, '\n'))
	return err
}

// postJSON posts to the local egress and returns the JSON-RPC message
// object, or the raw secret-result JSON. A non-200 becomes an error so
// the caller can emit the fixed sentence. The response body is not
// included in the error.
func postJSON(url string, payload any, timeout time.Duration) (json.RawMessage, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := localClient(timeout).Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, egresscontract.BodyCap+1))
	if err != nil || len(body) > egresscontract.BodyCap || res.StatusCode != http.StatusOK {
		return nil, errMCP
	}
	if strings.HasSuffix(url, "/mcp") {
		var wrapped struct {
			Message json.RawMessage `json:"message"`
		}
		if err := json.Unmarshal(body, &wrapped); err != nil || len(wrapped.Message) == 0 {
			return nil, errMCP
		}
		if wrapped.Message[0] != '{' {
			return nil, errMCP
		}
		return append(wrapped.Message, '\n'), nil
	}
	return body, nil
}

func writeRaw(out io.Writer, msg json.RawMessage) error {
	if len(msg) == 0 || msg[len(msg)-1] != '\n' {
		msg = append(msg, '\n')
	}
	_, err := out.Write(msg)
	return err
}

var errMCP = errors.New("mcp")
