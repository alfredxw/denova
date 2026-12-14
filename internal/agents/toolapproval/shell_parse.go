package toolapproval

import (
	"encoding/json"
	"maps"
	"strings"
	"unicode"

	"denova/config"
	"mvdan.cc/sh/v3/syntax"
)

type commandClass uint8

const (
	commandUnknown commandClass = iota
	commandRead
	commandWrite
	commandNetworkRead
)

func classifyBashWithAllowedFiles(command, workspace, cwd string, mode config.AgentApprovalMode, allowedFiles []string) Decision {
	boundary, ok := newPathBoundaryWithAllowedFiles(workspace, cwd, allowedFiles)
	if !ok {
		return decide(ActionPrompt, "invalid_workspace_boundary", RiskHigh, "Command working directory cannot be verified.")
	}
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil {
		return decide(ActionPrompt, "bash_parse_failed", RiskHigh, "Bash command could not be parsed reliably.")
	}
	calls, _, ok := staticBashCalls(file, boundary)
	if !ok || len(calls) == 0 {
		return decide(ActionPrompt, "bash_dynamic_syntax", RiskHigh, "Command uses redirects, substitutions, or dynamic syntax.")
	}
	highest := commandRead
	for _, call := range calls {
		c := classifyLiteralCommand(call.words, call.boundary, mode)
		if c == commandUnknown {
			return decide(ActionPrompt, "bash_unlisted_command", RiskHigh, "Command is not in this mode's automatic allowlist.")
		}
		highest = max(highest, c)
	}
	switch highest {
	case commandRead, commandWrite, commandNetworkRead:
		return allowClassDecision("bash", highest)
	default:
		return decide(ActionPrompt, "bash_unclassified", RiskHigh, "Command cannot be safely classified.")
	}
}

func allowClassDecision(shell string, c commandClass) Decision {
	switch c {
	case commandRead:
		return decide(ActionAllow, shell+"_safe_read", RiskLow, "Command contains only allowlisted workspace reads.")
	case commandNetworkRead:
		return decide(ActionAllow, shell+"_network_read", RiskMedium, "Write mode allows this network read command.")
	default:
		return decide(ActionAllow, shell+"_workspace_write", RiskMedium, "Write mode allows this workspace command.")
	}
}

type bashStaticCall struct {
	words    []string
	boundary pathBoundary
}
type bashStaticFlow struct{ guaranteedSuccess, changesState bool }
type bashStaticAnalyzer struct {
	boundary  pathBoundary
	variables map[string]string
	calls     []bashStaticCall
}

func staticBashCalls(file *syntax.File, boundary pathBoundary) ([]bashStaticCall, bool, bool) {
	if file == nil {
		return nil, false, false
	}
	a, changed := bashStaticAnalyzer{boundary: boundary, variables: map[string]string{}}, false
	for _, stmt := range file.Stmts {
		flow, ok := a.analyzeStmt(stmt, false)
		if !ok {
			return nil, false, false
		}
		changed = changed || flow.changesState
	}
	return a.calls, changed, true
}

func (a *bashStaticAnalyzer) analyzeStmt(stmt *syntax.Stmt, inPipe bool) (bashStaticFlow, bool) {
	if stmt == nil || stmt.Background || stmt.Coprocess || stmt.Disown || stmt.Negated || len(stmt.Redirs) != 0 {
		return bashStaticFlow{}, false
	}
	switch cmd := stmt.Cmd.(type) {
	case *syntax.CallExpr:
		return a.analyzeCall(cmd, inPipe)
	case *syntax.BinaryCmd:
		switch cmd.Op {
		case syntax.AndStmt:
			l, ok := a.analyzeStmt(cmd.X, inPipe)
			if !ok {
				return bashStaticFlow{}, false
			}
			r, ok := a.analyzeStmt(cmd.Y, inPipe)
			if !ok || (!l.guaranteedSuccess && r.changesState) {
				return bashStaticFlow{}, false
			}
			return bashStaticFlow{l.guaranteedSuccess && r.guaranteedSuccess, l.changesState || r.changesState}, true
		case syntax.OrStmt, syntax.Pipe, syntax.PipeAll:
			pipe := cmd.Op != syntax.OrStmt
			l := bashStaticAnalyzer{boundary: a.boundary, variables: maps.Clone(a.variables)}
			r := bashStaticAnalyzer{boundary: a.boundary, variables: maps.Clone(a.variables)}
			lf, lok := l.analyzeStmt(cmd.X, pipe)
			rf, rok := r.analyzeStmt(cmd.Y, pipe)
			if !lok || !rok || lf.changesState || rf.changesState {
				return bashStaticFlow{}, false
			}
			a.calls = append(append(a.calls, l.calls...), r.calls...)
			return bashStaticFlow{guaranteedSuccess: !pipe && (lf.guaranteedSuccess || rf.guaranteedSuccess)}, true
		}
	}
	return bashStaticFlow{}, false
}

func (a *bashStaticAnalyzer) analyzeCall(call *syntax.CallExpr, inPipe bool) (bashStaticFlow, bool) {
	if call == nil {
		return bashStaticFlow{}, false
	}
	if len(call.Args) == 0 {
		if inPipe || len(call.Assigns) == 0 {
			return bashStaticFlow{}, false
		}
		for _, as := range call.Assigns {
			if as == nil || as.Append || as.Naked || as.Name == nil || as.Index != nil || as.Array != nil || !safeLocalVarName(as.Name.Value) {
				return bashStaticFlow{}, false
			}
			val := ""
			if as.Value != nil {
				var ok bool
				if val, ok = resolveBashWord(as.Value, a.variables, false, true); !ok {
					return bashStaticFlow{}, false
				}
			}
			a.variables[as.Name.Value] = val
		}
		return bashStaticFlow{true, true}, true
	}
	if len(call.Assigns) != 0 {
		return bashStaticFlow{}, false
	}
	words := make([]string, 0, len(call.Args))
	for _, w := range call.Args {
		v, ok := resolveBashWord(w, a.variables, false, false)
		if !ok {
			return bashStaticFlow{}, false
		}
		words = append(words, v)
	}
	if len(words) == 0 || strings.TrimSpace(words[0]) == "" {
		return bashStaticFlow{}, false
	}
	a.calls = append(a.calls, bashStaticCall{words, a.boundary})
	name := strings.ToLower(words[0])
	if name == "cd" {
		if inPipe {
			return bashStaticFlow{}, false
		}
		next, ok := a.boundary.changeDirectory(words[1:])
		if !ok {
			return bashStaticFlow{}, false
		}
		a.boundary = next
		return bashStaticFlow{true, true}, true
	}
	return bashStaticFlow{guaranteedSuccess: oneOf(name, ":", "true", "echo", "printf", "pwd")}, true
}

func resolveBashWord(word *syntax.Word, vars map[string]string, allowGlob, assignment bool) (string, bool) {
	if word == nil {
		return "", false
	}
	var out strings.Builder
	var walk func([]syntax.WordPart, bool) bool
	walk = func(parts []syntax.WordPart, quoted bool) bool {
		for _, p := range parts {
			switch v := p.(type) {
			case *syntax.Lit:
				if !quoted && !assignment && !allowGlob && strings.ContainsAny(v.Value, "*?[]{}") {
					return false
				}
				out.WriteString(v.Value)
			case *syntax.SglQuoted:
				if v.Dollar {
					return false
				}
				out.WriteString(v.Value)
			case *syntax.DblQuoted:
				if v.Dollar || !walk(v.Parts, true) {
					return false
				}
			case *syntax.ParamExp:
				if vars == nil || (!quoted && !assignment) || v.Param == nil || v.Flags != nil || v.NestedParam != nil || v.Index != nil ||
					len(v.Modifiers) != 0 || v.Slice != nil || v.Repl != nil || v.Names != 0 || v.Exp != nil || v.Excl || v.Length || v.Width || v.IsSet {
					return false
				}
				resolved, ok := vars[v.Param.Value]
				if !ok {
					return false
				}
				out.WriteString(resolved)
			default:
				return false
			}
		}
		return true
	}
	ok := walk(word.Parts, assignment)
	return out.String(), ok
}

func safeLocalVarName(name string) bool {
	if name == "" || name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for i := 1; i < len(name); i++ {
		if c := name[i]; c != '_' && (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

func classifyPowerShellWithAllowedFiles(command, workspace, cwd string, mode config.AgentApprovalMode, allowedFiles []string) Decision {
	boundary, ok := newPathBoundaryWithAllowedFiles(workspace, cwd, allowedFiles)
	if !ok {
		return decide(ActionPrompt, "invalid_workspace_boundary", RiskHigh, "Command working directory cannot be verified.")
	}
	if strings.ContainsAny(command, "$`{}()><") || strings.Contains(command, "&&") || strings.Contains(command, "||") {
		return decide(ActionPrompt, "pwsh_dynamic_syntax", RiskHigh, "PowerShell command uses dynamic expressions or redirects.")
	}
	highest := commandRead
	for _, seg := range strings.Split(command, "|") {
		words, ok := splitSimplePowerShellWords(seg)
		if !ok || len(words) == 0 {
			return decide(ActionPrompt, "pwsh_parse_failed", RiskHigh, "PowerShell command could not be parsed reliably.")
		}
		c := classifyPowerShellCall(words, boundary, mode)
		if c == commandUnknown {
			return decide(ActionPrompt, "pwsh_unlisted_command", RiskHigh, "Command is not in this mode's automatic allowlist.")
		}
		highest = max(highest, c)
	}
	return allowClassDecision("pwsh", highest)
}

func splitSimplePowerShellWords(input string) ([]string, bool) {
	var words []string
	var cur strings.Builder
	var quote rune
	flush := func() {
		if cur.Len() > 0 {
			words = append(words, cur.String())
			cur.Reset()
		}
	}
	for _, ch := range strings.TrimSpace(input) {
		switch {
		case ch == '`':
			return nil, false
		case quote != 0 && ch == quote:
			quote = 0
		case quote != 0:
			cur.WriteRune(ch)
		case ch == '\'' || ch == '"':
			quote = ch
		case ch == ';' || ch == '&':
			return nil, false
		case unicode.IsSpace(ch):
			flush()
		default:
			cur.WriteRune(ch)
		}
	}
	if quote != 0 {
		return nil, false
	}
	flush()
	return words, true
}

func workspaceRuleProposal(toolName, command, workspace, cwd string) *RuleProposal {
	boundary, ok := newPathBoundaryWithAllowedFiles(workspace, cwd, nil)
	if !ok {
		return nil
	}
	var words []string
	var class commandClass
	if strings.EqualFold(strings.TrimSpace(toolName), "pwsh") {
		if strings.ContainsAny(command, "$`{}()><|") || strings.Contains(command, "&&") || strings.Contains(command, "||") {
			return nil
		}
		if words, ok = splitSimplePowerShellWords(command); !ok || len(words) == 0 {
			return nil
		}
		class = classifyPowerShellCall(words, boundary, config.AgentApprovalWrite)
	} else {
		file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
		if err != nil {
			return nil
		}
		calls, changed, static := staticBashCalls(file, boundary)
		if !static || changed || len(calls) != 1 {
			return nil
		}
		words = calls[0].words
		class = classifyLiteralCommand(words, boundary, config.AgentApprovalWrite)
	}
	if class != commandWrite && class != commandNetworkRead && !rememberableGitPush(words) {
		return nil
	}
	id, pat := reusableCommandIdentity(words)
	if len(id) == 0 || pat == "" {
		return nil
	}
	b, err := json.Marshal(id)
	if err != nil {
		return nil
	}
	return &RuleProposal{
		ToolName: strings.ToLower(strings.TrimSpace(toolName)), Matcher: config.AgentApprovalMatcherShell,
		MatcherVersion: config.AgentApprovalRuleMatcherVersion, MatchKey: string(b), DisplayPattern: pat,
	}
}

func reusableCommandIdentity(words []string) ([]string, string) {
	if len(words) == 0 {
		return nil, ""
	}
	name, args := strings.ToLower(strings.TrimSpace(words[0])), words[1:]
	hasSub := len(args) > 0 && !strings.HasPrefix(args[0], "-")
	switch name {
	case "go", "cargo":
		if !hasSub {
			return nil, ""
		}
		id := []string{name, strings.ToLower(args[0])}
		if name == "go" && strings.EqualFold(args[0], "mod") && len(args) > 1 {
			if strings.HasPrefix(args[1], "-") {
				return nil, ""
			}
			id = append(id, strings.ToLower(args[1]))
		}
		return id, strings.Join(id, " ") + " ..."
	case "git":
		if !hasSub {
			return nil, ""
		}
		verb := strings.ToLower(args[0])
		if verb == "add" || verb == "commit" {
			return []string{name, verb}, name + " " + verb + " ..."
		}
		if verb == "push" && rememberableGitPush(words) {
			remote := "<default>"
			for _, a := range args[1:] {
				if !strings.HasPrefix(a, "-") {
					remote = a
					break
				}
			}
			pat := "git push " + remote + " ..."
			if remote == "<default>" {
				pat = "git push ..."
			}
			return []string{name, verb, remote}, pat
		}
	case "npx", "bunx":
		if hasSub {
			return []string{name, args[0]}, name + " " + args[0] + " ..."
		}
	case "npm", "pnpm", "yarn", "bun":
		if !hasSub {
			return nil, ""
		}
		verb := strings.ToLower(args[0])
		id := []string{name, verb}
		if oneOf(verb, "run", "run-script", "exec", "dlx", "x") {
			if len(args) < 2 || strings.HasPrefix(args[1], "-") {
				return nil, ""
			}
			id = append(id, args[1])
		}
		return id, strings.Join(id, " ") + " ..."
	case "mkdir", "touch", "cp", "mv", "rm", "rmdir", "tee", "new-item", "set-content", "add-content", "copy-item", "move-item", "remove-item":
		return []string{name}, name + " ..."
	}
	return nil, ""
}

func rememberableGitPush(words []string) bool {
	if len(words) < 2 || !strings.EqualFold(words[0], "git") || !strings.EqualFold(words[1], "push") {
		return false
	}
	var pos []string
	for _, a := range words[2:] {
		if strings.HasPrefix(a, "-") {
			if a != "-u" && !strings.EqualFold(a, "--set-upstream") {
				return false
			}
		} else {
			pos = append(pos, a)
		}
	}
	if len(pos) > 0 && strings.HasPrefix(strings.ToLower(pos[0]), "ext::") {
		return false
	}
	for _, ref := range pos[1:] {
		if strings.HasPrefix(ref, "+") || strings.HasPrefix(ref, ":") {
			return false
		}
	}
	return true
}
