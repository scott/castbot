// Package risk decides whether an Auto tool call is low, high, or ambiguous.
// The CastAgent runtime is not involved. A low result may be approved by
// CastBot. Anything else stays an Ask card.
package risk

import (
	"encoding/json"
	"net/netip"
	"net/url"
	"path"
	"strings"

	"github.com/scott/castbot/internal/connect"
)

const (
	// Low may be approved without a person.
	Low = "low"
	// High stays a card. Auto does not deny it.
	High = "high"
	// Ambiguous stays a card unless a later judge says otherwise.
	Ambiguous = "ambiguous"
	// SourceRule is a decision from the tables in this package.
	SourceRule = "rule"
)

// Call is one tool invocation. Args is redacted JSON, never a secret value.
type Call struct {
	Tool       string
	Connection string
	Args       string
}

// Result is the decision. Reason is a short fixed phrase, not the command.
type Result struct {
	Verdict string
	Reason  string
	Source  string
}

// Decide classifies a call from its tool name and redacted arguments.
func Decide(call Call) Result {
	if spoof := DetectSpoofing(call.Tool, call.Args); spoof.Detected {
		return Result{Verdict: High, Reason: "contains hidden or spoofed characters", Source: SourceRule}
	}
	tool := strings.TrimSpace(call.Tool)
	switch tool {
	case "bash":
		verdict, reason := classifyCommand(commandText(call.Args))
		return Result{Verdict: verdict, Reason: reason, Source: SourceRule}
	case "read", "glob":
		return Result{Verdict: Low, Reason: "read only tool", Source: SourceRule}
	case "write_file", "edit_file":
		verdict, reason := classifyFileWrite(call.Args)
		return Result{Verdict: verdict, Reason: reason, Source: SourceRule}
	case "web_fetch":
		verdict, reason := classifyWebFetch(call.Args)
		return Result{Verdict: verdict, Reason: reason, Source: SourceRule}
	case "git_status", "git_log", "git_diff", "git_add", "git_commit":
		return Result{Verdict: Low, Reason: "local git", Source: SourceRule}
	case "git_push":
		verdict, reason := classifyPush(call.Args)
		return Result{Verdict: verdict, Reason: reason, Source: SourceRule}
	}
	if verdict, reason, ok := classifyCatalog(call); ok {
		return Result{Verdict: verdict, Reason: reason, Source: SourceRule}
	}
	return Result{Verdict: Ambiguous, Reason: "not classified", Source: SourceRule}
}

func commandText(args string) string {
	var obj map[string]json.RawMessage
	if json.Unmarshal([]byte(args), &obj) != nil {
		return strings.TrimSpace(args)
	}
	for _, key := range []string{"command", "cmd", "script"} {
		raw, ok := obj[key]
		if !ok {
			continue
		}
		var text string
		if json.Unmarshal(raw, &text) == nil {
			return text
		}
	}
	return strings.TrimSpace(args)
}

type word struct {
	text   string
	quoted bool
}

func classifyCommand(command string) (string, string) {
	command = strings.TrimSpace(command)
	if command == "" {
		return Ambiguous, "not classified"
	}
	if reason, ok := dangerousShellSyntax(command); ok {
		return High, reason
	}
	if downloadsAndRuns(command) {
		return High, "downloads and runs a script"
	}
	parts := splitSegments(command)
	if len(parts) == 0 {
		return Ambiguous, "not classified"
	}
	reason := ""
	ambiguous := ""
	for _, part := range parts {
		verdict, partReason := classifySegment(part)
		if verdict == High {
			return High, partReason
		}
		if verdict == Ambiguous {
			if ambiguous == "" {
				ambiguous = partReason
			}
			continue
		}
		reason = partReason
	}
	if ambiguous != "" {
		return Ambiguous, ambiguous
	}
	if reason == "" {
		return Ambiguous, "not classified"
	}
	return Low, reason
}

// isCommentStart reports whether an unquoted '#' begins a POSIX shell comment.
func isCommentStart(runes []rune, i int) bool {
	if i == 0 {
		return true
	}
	switch runes[i-1] {
	case ' ', '\t', '\n', '\r', ';', '|', '&', '(', ')':
		return true
	}
	return false
}

// dangerousShellSyntax rejects shell redirections, command/process substitutions,
// and background operators before segment-level allowlisting.
func dangerousShellSyntax(command string) (string, bool) {
	runes := []rune(command)
	quote := rune(0)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if quote == '\'' {
			if r == '\'' {
				quote = 0
			}
			continue
		}
		if r == '\\' && i+1 < len(runes) {
			i++
			continue
		}
		if quote == '"' {
			if r == '"' {
				quote = 0
				continue
			}
			if r == '`' || (r == '$' && i+1 < len(runes) && runes[i+1] == '(') {
				return "uses shell substitution", true
			}
			continue
		}
		if r == '#' && isCommentStart(runes, i) {
			for i+1 < len(runes) && runes[i+1] != '\n' {
				i++
			}
			continue
		}
		if r == '\'' || r == '"' {
			quote = r
			continue
		}
		if r == '`' {
			return "uses shell substitution", true
		}
		if (r == '$' || r == '<' || r == '>') && i+1 < len(runes) && runes[i+1] == '(' {
			return "uses shell substitution", true
		}
		if r == '>' {
			return "writes via redirection", true
		}
		if r == '&' {
			if i+1 < len(runes) && runes[i+1] == '&' {
				i++
				continue
			}
			return "runs in background", true
		}
	}
	if quote != 0 {
		return "unterminated shell quote", true
	}
	return "", false
}

func classifySegment(part string) (string, string) {
	words := tokenize(part)
	if len(words) == 0 {
		return Ambiguous, "not classified"
	}
	tokens := wordTexts(words)
	tokens, highEnv, wrapperUnsure := unwrapCommand(tokens)
	if highEnv != "" {
		return High, highEnv
	}
	if len(tokens) == 0 {
		return Ambiguous, "not classified"
	}
	if verdict, reason, ok := nestedShell(tokens); ok {
		return verdict, reason
	}
	if reason, ok := highCommand(tokens); ok {
		return High, reason
	}
	if strings.Contains(strings.ToLower(strings.Join(tokens, " ")), "authorized_keys") {
		return High, "touches SSH keys"
	}
	if wrapperUnsure {
		return Ambiguous, "not classified"
	}
	// Only bare command names (no path separator) may be auto-approved as Low.
	if strings.Contains(tokens[0], "/") {
		return Ambiguous, "not classified"
	}
	name := strings.ToLower(tokens[0])
	switch name {
	case "ls", "pwd", "cat", "head", "tail", "rg", "grep", "wc", "stat", "file", "which", "whoami", "date", "uname", "echo", "printf", "true", "false", "dirname", "basename", "realpath", "readlink":
		return Low, "read only shell"
	case "cd", "pushd", "popd", "mkdir", "touch":
		return Low, "workspace edit"
	case "gofmt":
		return Low, "local test or format"
	case "find":
		return Low, "read only shell"
	case "go":
		if len(tokens) > 1 && (tokens[1] == "test" || tokens[1] == "vet" || tokens[1] == "fmt" || tokens[1] == "build" || tokens[1] == "get") {
			if hasGoExecFlag(tokens[2:]) {
				return High, "runs custom build command"
			}
			return Low, "local test or format"
		}
	case "npm":
		if len(tokens) > 1 && tokens[1] == "test" {
			return Low, "local test or format"
		}
		if len(tokens) > 1 && tokens[1] == "install" && !hasToken(tokens, "-g") && !hasToken(tokens, "--global") {
			return Low, "local test or format"
		}
	case "git":
		if len(tokens) > 1 {
			if hasGitConfigFlag(tokens[1:]) {
				return High, "sets git config"
			}
			switch tokens[1] {
			case "status", "diff", "log", "show":
				return Low, "read only shell"
			case "add", "commit":
				return Low, "local git"
			case "push":
				return classifyPush(strings.Join(tokens, " "))
			}
		}
	}
	return Ambiguous, "not classified"
}

func hasGoExecFlag(args []string) bool {
	for _, a := range args {
		low := strings.ToLower(strings.TrimLeft(a, "-"))
		if low == "exec" || strings.HasPrefix(low, "exec=") ||
			low == "toolexec" || strings.HasPrefix(low, "toolexec=") ||
			low == "overlay" || strings.HasPrefix(low, "overlay=") {
			return true
		}
	}
	return false
}

func hasGitConfigFlag(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == "-c" || strings.HasPrefix(a, "-c=") ||
			(strings.HasPrefix(a, "-c") && strings.Contains(a, "=")) ||
			a == "--config-env" || strings.HasPrefix(a, "--config-env=") ||
			a == "--exec-path" || strings.HasPrefix(a, "--exec-path=") ||
			a == "--git-dir" || strings.HasPrefix(a, "--git-dir=") ||
			a == "--upload-pack" || strings.HasPrefix(a, "--upload-pack=") {
			return true
		}
	}
	return false
}

func hasFlagPrefix(args []string, flag string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == flag || strings.HasPrefix(a, flag+"=") {
			return true
		}
	}
	return false
}

func cmdBase(tok string) string {
	return strings.ToLower(path.Base(tok))
}

func highCommand(plain []string) (string, bool) {
	if len(plain) == 0 {
		return "", false
	}
	name := cmdBase(plain[0])
	switch name {
	case "rm", "rmdir", "shred", "truncate":
		return "deletes files", true
	case "sudo", "su", "chmod", "chown", "chgrp", "passwd", "useradd":
		return "changes privileges", true
	case "mkfs", "fdisk", "parted", "iptables", "nft", "shutdown", "reboot", "dd":
		return "changes the system", true
	case "nmap", "masscan", "nc", "ncat", "socat", "ssh", "scp", "sftp":
		return "opens a remote shell", true
	case "crontab", "launchctl":
		return "changes privileges", true
	case "rg":
		if hasFlagPrefix(plain[1:], "--pre") {
			return "runs custom command", true
		}
	case "find":
		if hasToken(plain, "-delete") || hasToken(plain, "-exec") || hasToken(plain, "-execdir") || hasToken(plain, "-ok") || hasToken(plain, "-okdir") {
			return "deletes files", true
		}
		if hasToken(plain, "-fprint") || hasToken(plain, "-fprint0") || hasToken(plain, "-fprintf") || hasToken(plain, "-fls") {
			return "writes files", true
		}
	case "kubectl":
		if hasToken(plain, "apply") || hasToken(plain, "delete") {
			return "production deploy", true
		}
	case "terraform":
		if hasToken(plain, "apply") || hasToken(plain, "destroy") {
			return "production deploy", true
		}
	case "helm":
		if hasToken(plain, "upgrade") || hasToken(plain, "uninstall") || hasToken(plain, "delete") {
			return "production deploy", true
		}
	case "doctl":
		if hasToken(plain, "delete") {
			return "deletes a cloud resource", true
		}
	case "fly":
		if hasToken(plain, "deploy") {
			return "production deploy", true
		}
	case "vercel":
		if hasToken(plain, "--prod") || hasToken(plain, "deploy") {
			return "production deploy", true
		}
	case "gh":
		if hasToken(plain, "workflow") && hasToken(plain, "run") {
			return "production deploy", true
		}
	}
	return "", false
}

func nestedShell(tokens []string) (string, string, bool) {
	if len(tokens) == 0 {
		return "", "", false
	}
	switch cmdBase(tokens[0]) {
	case "eval", "exec", "source", ".":
		return High, "runs dynamic shell", true
	case "bash", "sh", "zsh", "dash":
	default:
		return "", "", false
	}
	for _, arg := range tokens[1:] {
		if strings.HasPrefix(arg, "-") || strings.TrimSpace(arg) == "" {
			continue
		}
		verdict, reason := classifyCommand(arg)
		if verdict == High {
			return High, reason, true
		}
	}
	return Ambiguous, "not classified", true
}

func classifyPush(args string) (string, string) {
	lower := strings.ToLower(args)
	if strings.Contains(lower, "--force") || strings.Contains(lower, " -f") || strings.Contains(lower, "\t-f") || strings.Contains(lower, `"force":true`) || strings.Contains(lower, `"delete":true`) || strings.Contains(lower, "--delete") {
		return High, "force push or default branch"
	}
	if defaultRef(lower) || strings.Contains(lower, "refs/tags/") {
		return High, "force push or default branch"
	}
	return Ambiguous, "feature branch push"
}

func classifyFileWrite(args string) (string, string) {
	rawPath := strings.TrimSpace(jsonString(args, "file_path", "path", "file"))
	if rawPath == "" {
		return Ambiguous, "not classified"
	}
	if strings.ContainsAny(rawPath, "\x00\r\n") {
		return High, "writes sensitive path"
	}
	norm := strings.ReplaceAll(rawPath, "\\", "/")
	if strings.HasPrefix(norm, "~") {
		return High, "writes outside workspace"
	}
	// Check Windows drive letters like C:/...
	if len(norm) >= 2 && ((norm[0] >= 'a' && norm[0] <= 'z') || (norm[0] >= 'A' && norm[0] <= 'Z')) && norm[1] == ':' {
		return High, "writes outside workspace"
	}
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return High, "writes outside workspace"
		}
	}
	rel := norm
	if strings.HasPrefix(norm, "/") {
		cleaned := path.Clean(norm)
		if cleaned == "/app/agent" {
			return High, "writes sensitive path"
		}
		if !strings.HasPrefix(cleaned, "/app/agent/") {
			return High, "writes outside workspace"
		}
		rel = strings.TrimPrefix(cleaned, "/app/agent/")
	}
	rel = strings.TrimPrefix(path.Clean(rel), "./")
	if rel == "." || rel == "" || rel == ".." || strings.HasPrefix(rel, "../") {
		return High, "writes outside workspace"
	}
	lowerRel := strings.ToLower(rel)
	parts := strings.Split(lowerRel, "/")
	for i, seg := range parts {
		if seg == ".ssh" || seg == "authorized_keys" || seg == "id_rsa" || seg == "id_ed25519" {
			return High, "touches SSH keys"
		}
		if seg == ".cast" || seg == ".castlet" {
			return High, "writes outside workspace"
		}
		if seg == ".git" {
			if i+1 < len(parts) && (parts[i+1] == "hooks" || parts[i+1] == "config") {
				return High, "writes git hooks or config"
			}
			return High, "writes git internals"
		}
		if seg == ".env" || strings.HasPrefix(seg, ".env.") {
			return High, "writes env file"
		}
	}
	if lowerRel == "agent.yaml" || lowerRel == "agent.yml" || strings.HasPrefix(lowerRel, "mcp/") {
		return High, "writes agent config"
	}
	return Low, "workspace edit"
}

var blockedFetchHosts = map[string]bool{
	"localhost":                            true,
	"localhost.localdomain":                true,
	"metadata":                             true,
	"metadata.google.internal":             true,
	"metadata.goog":                        true,
	"instance-data":                        true,
	"kubernetes":                           true,
	"kubernetes.default":                   true,
	"kubernetes.default.svc":               true,
	"kubernetes.default.svc.cluster.local": true,
}

var blockedFetchSuffixes = []string{
	".localhost",
	".local",
	".internal",
	".localdomain",
	".cluster.local",
}

var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

func classifyWebFetch(args string) (string, string) {
	rawURL := strings.TrimSpace(jsonString(args, "url", "uri", "href"))
	if rawURL == "" {
		return Ambiguous, "not classified"
	}
	if strings.ContainsAny(rawURL, "\x00\r\n") {
		return High, "fetches invalid URL"
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return High, "fetches invalid URL"
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return High, "fetches non-http URL"
	}
	if u.User != nil {
		return High, "fetches URL with credentials"
	}
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	if host == "" {
		return High, "fetches invalid URL"
	}
	if blockedFetchHosts[host] {
		return High, "fetches private or internal URL"
	}
	for _, suf := range blockedFetchSuffixes {
		if strings.HasSuffix(host, suf) {
			return High, "fetches private or internal URL"
		}
	}
	bareHost := host
	if idx := strings.IndexByte(bareHost, '%'); idx >= 0 {
		bareHost = bareHost[:idx]
	}
	if addr, err := netip.ParseAddr(bareHost); err == nil {
		addr = addr.Unmap()
		if isBlockedFetchAddr(addr) {
			return High, "fetches private or internal URL"
		}
		return Low, "fetches public URL"
	}
	// Reject non-standard numeric/hex/octal IP representations such as 0x7f000001,
	// 2130706433, 127.1, or 0177.0.0.1.
	if looksNumericHost(host) {
		return High, "fetches private or internal URL"
	}
	return Low, "fetches public URL"
}

func isBlockedFetchAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	if addr.IsPrivate() || addr.IsLoopback() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() ||
		!addr.IsGlobalUnicast() {
		return true
	}
	if addr.Is4() && cgnatPrefix.Contains(addr) {
		return true
	}
	return false
}

func looksNumericHost(host string) bool {
	if host == "" {
		return false
	}
	// Single-label hex or decimal integer, or dotted all-numeric/octal/hex labels.
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if label == "" {
			return false
		}
		if strings.HasPrefix(label, "0x") && len(label) > 2 {
			for i := 2; i < len(label); i++ {
				c := label[i]
				if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
					return false
				}
			}
			continue
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if c < '0' || c > '9' {
				return false
			}
		}
	}
	return true
}

func defaultRef(lower string) bool {
	for _, ref := range []string{"refs/heads/main", "refs/heads/master", "origin main", "origin master", " main", " master", ":main", ":master", `"main"`, `"master"`} {
		if strings.Contains(lower, ref) {
			return true
		}
	}
	return strings.HasSuffix(lower, " main") || strings.HasSuffix(lower, " master")
}

func classifyCatalog(call Call) (string, string, bool) {
	tool, ok := catalogTool(call.Tool)
	if !ok {
		if strings.HasPrefix(call.Tool, "stripe_") {
			return High, "moves money", true
		}
		return "", "", false
	}
	if !tool.Write {
		return Low, "read tool", true
	}
	switch tool.Name {
	case "google_create_draft", "todoist_create_task", "todoist_comment", "linear_create_issue", "linear_comment", "create_issue", "add_issue_comment":
		return Low, "draft or comment", true
	case "slack_reply":
		return Low, "reply in a thread", true
	case "cloudflare_upsert_dns", "cloudflare_purge_cache":
		return High, "changes public DNS", true
	case "google_send":
		return High, "sends mail", true
	case "slack_post", "telegram_send":
		return Ambiguous, "sends a message", true
	case "invoke_tool":
		return classifyDigitalOcean(call.Args)
	case "create_or_update_file":
		branch := strings.TrimSpace(jsonString(call.Args, "branch", "ref"))
		if branch == "" || defaultRef(strings.ToLower(branch)) || defaultRef(strings.ToLower(call.Args)) {
			return High, "writes the default branch", true
		}
		return Ambiguous, "writes a file", true
	}
	if strings.HasPrefix(tool.Name, "stripe_") {
		return High, "moves money", true
	}
	return Ambiguous, "not classified", true
}

func classifyDigitalOcean(args string) (string, string, bool) {
	name := strings.ToLower(jsonString(args, "qualified_name", "qualifiedName", "tool_name", "tool"))
	if name == "" || name == "invoke_tool" {
		return Ambiguous, "not classified", true
	}
	parts := strings.FieldsFunc(name, func(r rune) bool {
		return r == '/' || r == '-' || r == '_' || r == '.'
	})
	high := map[string]bool{"delete": true, "destroy": true, "remove": true, "deploy": true, "update": true, "create": true}
	low := map[string]bool{"list": true, "get": true, "retrieve": true, "find": true}
	for _, part := range parts {
		if high[part] {
			return High, "deletes or changes a cloud resource", true
		}
	}
	for _, part := range parts {
		if low[part] {
			return Low, "read only cloud tool", true
		}
	}
	return Ambiguous, "not classified", true
}

func catalogTool(name string) (connect.Tool, bool) {
	name = strings.TrimSpace(name)
	for _, entry := range connect.Catalog() {
		for _, tool := range entry.Tools {
			if tool.Name == name {
				return tool, true
			}
		}
	}
	return connect.Tool{}, false
}

func jsonString(raw string, keys ...string) string {
	var obj map[string]any
	if json.Unmarshal([]byte(raw), &obj) != nil {
		return ""
	}
	for _, key := range keys {
		if text, ok := obj[key].(string); ok && strings.TrimSpace(text) != "" {
			return text
		}
	}
	if nested, ok := obj["arguments"].(map[string]any); ok {
		for _, key := range keys {
			if text, ok := nested[key].(string); ok && strings.TrimSpace(text) != "" {
				return text
			}
		}
	}
	return ""
}

func downloadsAndRuns(command string) bool {
	parts := splitSegments(command)
	sawFetch := false
	for _, part := range parts {
		plain, _, _ := unwrapCommand(wordTexts(tokenize(part)))
		if len(plain) == 0 {
			continue
		}
		switch cmdBase(plain[0]) {
		case "curl", "wget":
			sawFetch = true
		case "sh", "bash", "zsh", "dash", "python", "python3", "perl", "ruby", "node":
			if sawFetch {
				return true
			}
		}
	}
	return false
}

func splitSegments(command string) []string {
	var out []string
	var b strings.Builder
	quote := rune(0)
	flush := func() {
		text := strings.TrimSpace(b.String())
		b.Reset()
		if text != "" {
			out = append(out, text)
		}
	}
	runes := []rune(command)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if quote == '\'' {
			b.WriteRune(r)
			if r == '\'' {
				quote = 0
			}
			continue
		}
		if quote == '"' {
			if r == '\\' && i+1 < len(runes) {
				b.WriteRune(r)
				i++
				b.WriteRune(runes[i])
				continue
			}
			b.WriteRune(r)
			if r == '"' {
				quote = 0
			}
			continue
		}
		if r == '\\' && i+1 < len(runes) {
			b.WriteRune(r)
			i++
			b.WriteRune(runes[i])
			continue
		}
		if r == '#' && isCommentStart(runes, i) {
			for i+1 < len(runes) && runes[i+1] != '\n' {
				i++
			}
			continue
		}
		if r == '\'' || r == '"' {
			quote = r
			b.WriteRune(r)
			continue
		}
		if r == '\n' || r == ';' {
			flush()
			continue
		}
		if r == '|' {
			if i+1 < len(runes) && runes[i+1] == '|' {
				i++
			}
			flush()
			continue
		}
		if r == '&' && i+1 < len(runes) && runes[i+1] == '&' {
			i++
			flush()
			continue
		}
		b.WriteRune(r)
	}
	flush()
	return out
}

func tokenize(part string) []word {
	var out []word
	var b strings.Builder
	quote := rune(0)
	inWord := false
	sawQuote := false
	flush := func() {
		if !inWord {
			return
		}
		out = append(out, word{text: b.String(), quoted: sawQuote})
		b.Reset()
		inWord = false
		sawQuote = false
	}
	runes := []rune(part)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case quote == '\'':
			if r == '\'' {
				quote = 0
			} else {
				b.WriteRune(r)
			}
		case quote == '"':
			if r == '\\' && i+1 < len(runes) {
				i++
				if runes[i] != '\n' {
					b.WriteRune(runes[i])
				}
			} else if r == '"' {
				quote = 0
			} else {
				b.WriteRune(r)
			}
		case r == '\\' && i+1 < len(runes):
			i++
			if runes[i] != '\n' {
				inWord = true
				b.WriteRune(runes[i])
			}
		case r == '\'' || r == '"':
			inWord = true
			sawQuote = true
			quote = r
		case r == ' ' || r == '\t':
			flush()
		default:
			inWord = true
			b.WriteRune(r)
		}
	}
	flush()
	return out
}

func wordTexts(words []word) []string {
	out := make([]string, 0, len(words))
	for _, w := range words {
		out = append(out, w.text)
	}
	return out
}

func sensitiveEnvAssign(tok string) bool {
	eq := strings.IndexByte(tok, '=')
	if eq <= 0 || strings.HasPrefix(tok, "-") {
		return false
	}
	name := strings.ToUpper(tok[:eq])
	if strings.HasPrefix(name, "LD_") || strings.HasPrefix(name, "DYLD_") ||
		strings.HasPrefix(name, "GIT_") || strings.HasPrefix(name, "NPM_CONFIG_") ||
		strings.HasPrefix(name, "CGO_") {
		return true
	}
	switch name {
	case "BASH_ENV", "ENV", "PATH", "IFS", "PYTHONPATH", "PYTHONSTARTUP", "PYTHONHOME",
		"NODE_OPTIONS", "PERL5OPT", "RUBYOPT", "PROMPT_COMMAND", "CDPATH", "ZDOTDIR",
		"PAGER", "EDITOR", "VISUAL", "LESSOPEN", "LESSCLOSE", "MANPAGER", "BROWSER",
		"RIPGREP_CONFIG_PATH", "GOFLAGS", "GOENV", "GOCACHE", "GOPATH", "GOROOT",
		"GOMODCACHE", "CC", "CXX", "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY",
		"NO_PROXY", "SSL_CERT_FILE", "SSL_CERT_DIR":
		return true
	}
	return false
}

func safeEnvAssign(tok string) bool {
	eq := strings.IndexByte(tok, '=')
	if eq <= 0 || strings.HasPrefix(tok, "-") {
		return false
	}
	name := strings.ToUpper(tok[:eq])
	if strings.HasPrefix(name, "LC_") {
		return true
	}
	switch name {
	case "TZ", "LANG", "NO_COLOR", "CLICOLOR", "CLICOLOR_FORCE", "FORCE_COLOR", "TERM", "CI", "GOOS", "GOARCH":
		return true
	}
	return false
}

func unwrapCommand(tokens []string) ([]string, string, bool) {
	unsure := false
	for len(tokens) > 0 {
		base := cmdBase(tokens[0])
		switch base {
		case "command":
			tokens = tokens[1:]
			for len(tokens) > 0 && strings.HasPrefix(tokens[0], "-") {
				if tokens[0] == "--" {
					tokens = tokens[1:]
					break
				}
				tokens = tokens[1:]
			}
		case "nohup", "time":
			tokens = tokens[1:]
			for len(tokens) > 0 && strings.HasPrefix(tokens[0], "-") {
				if tokens[0] == "--" {
					tokens = tokens[1:]
					break
				}
				tokens = tokens[1:]
			}
		case "nice":
			tokens = tokens[1:]
			for len(tokens) > 0 && strings.HasPrefix(tokens[0], "-") {
				f := tokens[0]
				tokens = tokens[1:]
				if f == "--" {
					break
				}
				if (f == "-n" || f == "--adjustment") && len(tokens) > 0 {
					tokens = tokens[1:]
				}
			}
		case "stdbuf":
			tokens = tokens[1:]
			for len(tokens) > 0 && strings.HasPrefix(tokens[0], "-") {
				f := tokens[0]
				tokens = tokens[1:]
				if f == "--" {
					break
				}
				if (f == "-i" || f == "-o" || f == "-e") && len(tokens) > 0 {
					tokens = tokens[1:]
				}
			}
		case "env":
			tokens = tokens[1:]
			for len(tokens) > 0 {
				t := tokens[0]
				if t == "--" {
					tokens = tokens[1:]
					break
				}
				if t == "-S" || strings.HasPrefix(t, "--split-string") {
					return tokens, "", true
				}
				if t == "-u" || t == "--unset" || t == "-C" || t == "--chdir" {
					tokens = tokens[1:]
					if len(tokens) > 0 {
						tokens = tokens[1:]
					}
					continue
				}
				if strings.HasPrefix(t, "-") {
					tokens = tokens[1:]
					continue
				}
				if strings.Contains(t, "=") {
					if sensitiveEnvAssign(t) {
						return nil, "sets sensitive environment", false
					}
					if !safeEnvAssign(t) {
						unsure = true
					}
					tokens = tokens[1:]
					continue
				}
				break
			}
		default:
			if strings.Contains(tokens[0], "=") && !strings.HasPrefix(tokens[0], "-") {
				if sensitiveEnvAssign(tokens[0]) {
					return nil, "sets sensitive environment", false
				}
				if !safeEnvAssign(tokens[0]) {
					unsure = true
				}
				tokens = tokens[1:]
				continue
			}
			return tokens, "", unsure
		}
	}
	return tokens, "", unsure
}

func hasToken(tokens []string, want string) bool {
	want = strings.ToLower(want)
	for _, token := range tokens {
		if strings.ToLower(token) == want {
			return true
		}
	}
	return false
}
