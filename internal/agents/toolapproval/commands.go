package toolapproval

import (
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"denova/config"
	"mvdan.cc/sh/v3/syntax"
)

type operandMode uint8

const (
	opsAllInside operandMode = iota
	opsSearch
	opsNone
	opsNet
)

type cmdSpec struct {
	denyShort, cookieFlag                       string
	denyFlags, denyPrefix, pathFlags, valueOpts []string
	methodFlags, headerFlags                    []string
	allowURLFlag, maxOpsSet, requireArgs        bool
	minOps, maxOps, skipOps                     int
	noBroadTarget                               bool
	opMode                                      operandMode
}

type flagCheck struct {
	flags []string
	valid func(string) bool
}

func evalFlagChecks(args []string, i *int, checks []flagCheck) (matched, ok bool) {
	for _, c := range checks {
		val, next, hit := matchFlagValue(args, *i, c.flags)
		if !hit {
			continue
		}
		if !c.valid(val) {
			return true, false
		}
		if next {
			*i++
		}
		return true, true
	}
	return false, true
}

func evalCmdSpec(spec cmdSpec, args []string, b pathBoundary) bool {
	if (spec.requireArgs && len(args) == 0) || (spec.opMode == opsNet && hasExternalLiteralArgument(args, b)) {
		return false
	}
	checks := []flagCheck{
		{spec.methodFlags, func(v string) bool { return strings.EqualFold(v, "GET") }},
		{spec.headerFlags, func(v string) bool {
			h := strings.ToLower(strings.TrimSpace(v))
			return !strings.HasPrefix(h, "authorization:") && !strings.HasPrefix(h, "proxy-authorization:") && !strings.HasPrefix(h, "cookie:")
		}},
		{spec.pathFlags, func(v string) bool { return v != "" && b.containsLiteral(v) }},
	}
	var ops []string
	flagsEnded := false
	for i := 0; i < len(args); i++ {
		arg, lower := args[i], strings.ToLower(args[i])
		if spec.opMode == opsNet && strings.Contains(lower, "://") &&
			!strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") &&
			!(spec.allowURLFlag && (strings.HasPrefix(lower, "--url=http://") || strings.HasPrefix(lower, "--url=https://"))) {
			return false
		}
		if !flagsEnded && arg == "--" {
			flagsEnded = true
			continue
		}
		if !flagsEnded && strings.HasPrefix(arg, "-") && arg != "-" {
			if (!strings.HasPrefix(arg, "--") && spec.denyShort != "" && strings.ContainsAny(arg[1:], spec.denyShort)) ||
				slices.ContainsFunc(spec.denyPrefix, func(p string) bool { return strings.HasPrefix(lower, p) }) ||
				slices.ContainsFunc(spec.denyFlags, func(f string) bool {
					return (strings.HasPrefix(f, "--") && (lower == f || strings.HasPrefix(lower, f+"="))) ||
						(!strings.HasPrefix(f, "--") && (arg == f || (!strings.HasPrefix(arg, "--") && strings.HasPrefix(arg, f))))
				}) {
				return false
			}
			if matched, ok := evalFlagChecks(args, &i, checks); matched {
				if !ok {
					return false
				}
				continue
			}
			if spec.cookieFlag != "" && strings.HasPrefix(arg, spec.cookieFlag) && arg != spec.cookieFlag {
				if val := arg[len(spec.cookieFlag):]; looksLikeExternalPath(val) && !b.containsLiteral(val) {
					return false
				}
				continue
			}
			if name, _, hasEq := strings.Cut(lower, "="); !hasEq && oneOf(name, spec.valueOpts...) {
				if i+1 >= len(args) {
					return false
				}
				i++
			}
			continue
		}
		ops = append(ops, arg)
	}
	if len(ops) < spec.minOps || (spec.maxOpsSet && len(ops) > spec.maxOps) {
		return false
	}
	ops = ops[min(spec.skipOps, len(ops)):]
	if spec.noBroadTarget && containsBroadWorkspaceTarget(b, ops) {
		return false
	}
	if spec.opMode == opsAllInside {
		return allPathsInside(b, ops)
	}
	if spec.opMode == opsSearch {
		return !slices.ContainsFunc(ops, func(op string) bool {
			return (strings.HasPrefix(op, "/") || strings.HasPrefix(op, "~") || strings.HasPrefix(op, "..")) && !b.containsLiteral(op)
		})
	}
	return true
}

func matchFlagValue(args []string, i int, flags []string) (string, bool, bool) {
	arg, lower := args[i], strings.ToLower(args[i])
	for _, flag := range flags {
		isLong := strings.HasPrefix(flag, "--")
		if (isLong && lower == flag) || (!isLong && arg == flag) {
			if i+1 < len(args) {
				return args[i+1], true, true
			}
			return "", false, true
		}
		if isLong && strings.HasPrefix(lower, flag+"=") {
			return arg[len(flag)+1:], false, true
		}
		if !isLong && !strings.HasPrefix(arg, "--") && strings.HasPrefix(arg, flag) {
			return arg[len(flag):], false, true
		}
	}
	return "", false, false
}

var (
	versionCommands = []string{"bash", "zsh", "pwsh", "node", "npm", "pnpm", "yarn", "bun", "go", "python", "python3", "ruby", "java", "javac", "cargo", "rustc", "git", "rg", "grep", "jq", "make", "cmake", "ninja"}
	credFlags       = []string{"--user", "--proxy-user", "--oauth2-bearer", "--pass", "--negotiate", "--ntlm", "--anyauth", "--basic", "--digest", "--aws-sigv4", "--http-user", "--http-password", "--proxy-password", "--password"}
	readSpecs       = map[string]cmdSpec{
		"ls":   {denyShort: "L", denyFlags: []string{"--dereference", "--followlinks"}},
		"tree": {denyShort: "l", denyFlags: []string{"--dereference", "--followlinks"}},
		"file": {denyFlags: []string{"-f", "-F", "--files-from"}},
		"du":   {denyShort: "LH", denyFlags: []string{"--dereference", "--dereference-args", "--files0-from"}, pathFlags: []string{"--exclude-from"}},
		"df":   {}, "stat": {}, "realpath": {}, "readlink": {}, "basename": {}, "dirname": {},
		"cat": {}, "head": {}, "tail": {}, "nl": {}, "cmp": {},
		"wc":   {denyFlags: []string{"--files0-from"}},
		"xxd":  {denyShort: "r", denyPrefix: []string{"--revert"}},
		"diff": {denyFlags: []string{"-o", "-O", "--output"}, pathFlags: []string{"--from-file", "--to-file"}},
		"sort": {denyFlags: []string{"-o", "-O", "--output", "-T", "--temporary-directory", "--compress-program"}, pathFlags: []string{"--random-source"}},
		"uniq": {valueOpts: []string{"-f", "--skip-fields", "-s", "--skip-chars", "-w", "--check-chars"}, maxOps: 1, maxOpsSet: true},
		"cut":  {valueOpts: []string{"-b", "--bytes", "-c", "--characters", "-d", "--delimiter", "-f", "--fields", "--output-delimiter"}},
		"tr":   {minOps: 1, maxOps: 2, maxOpsSet: true, opMode: opsNone},
		"rg":   {denyShort: "L", denyFlags: []string{"--follow", "--pre", "--config"}, pathFlags: []string{"--ignore-file"}, requireArgs: true, opMode: opsSearch},
		"grep": {denyShort: "R", denyFlags: []string{"--dereference-recursive"}, pathFlags: []string{"-f", "--file", "--exclude-from"}, requireArgs: true, opMode: opsSearch},
		"jq":   {denyFlags: []string{"-f", "-F", "--from-file", "-l", "-L", "--library-path"}, minOps: 1, skipOps: 1},
	}
	writeSpecs = map[string]cmdSpec{
		"mkdir": {minOps: 1}, "touch": {pathFlags: []string{"-r", "--reference"}, minOps: 1},
		"cp": {pathFlags: []string{"-t", "--target-directory"}, minOps: 2}, "mv": {pathFlags: []string{"-t", "--target-directory"}, minOps: 2},
		"rm": {minOps: 1, noBroadTarget: true}, "rmdir": {minOps: 1, noBroadTarget: true}, "tee": {requireArgs: true},
	}
	netSpecs = map[string]cmdSpec{
		"curl": {
			requireArgs: true, opMode: opsNet, allowURLFlag: true, cookieFlag: "-b",
			denyFlags:   append([]string{"-d", "-F", "-T", "-K", "-n", "-w", "-u", "-U", "--data", "--data-raw", "--data-binary", "--data-urlencode", "--form", "--upload-file", "--config", "--netrc", "--netrc-optional", "--write-out", "--unix-socket", "--abstract-unix-socket"}, credFlags...),
			methodFlags: []string{"-X", "--request"}, headerFlags: []string{"-H", "--header"},
			pathFlags: []string{"-o", "-D", "-c", "--output", "--output-dir", "--netrc-file", "--cookie", "--cookie-jar", "--cert", "--key", "--dump-header", "--trace", "--trace-ascii", "--stderr", "--alt-svc", "--hsts", "--etag-save"},
		},
		"wget": {
			requireArgs: true, opMode: opsNet, denyPrefix: []string{"--post-"},
			denyFlags:   append([]string{"-e", "-i", "-u", "--execute", "--config", "--use-askpass", "--input-file", "--body-data", "--body-file"}, credFlags...),
			methodFlags: []string{"--method"}, headerFlags: []string{"--header"},
			pathFlags: []string{"-O", "-P", "-o", "-a", "--output-document", "--directory-prefix", "--output-file", "--append-output", "--save-cookies", "--load-cookies", "--ca-certificate", "--certificate", "--private-key", "--warc-file", "--warc-tempdir"},
		},
	}
	powerShellProviderPath = regexp.MustCompile(`(?i)^[a-z][a-z0-9.+-]*:`)
)

func allowIf(ok bool, class commandClass) commandClass {
	if ok {
		return class
	}
	return commandUnknown
}

func classifyLiteralCommand(words []string, boundary pathBoundary, mode config.AgentApprovalMode) commandClass {
	if len(words) == 0 {
		return commandUnknown
	}
	name, args := strings.ToLower(words[0]), words[1:]
	if len(args) == 1 && oneOf(args[0], "--version", "-V", "-v") && slices.Contains(versionCommands, name) {
		return commandRead
	}
	if spec, ok := readSpecs[name]; ok {
		return allowIf(evalCmdSpec(spec, args, boundary), commandRead)
	}
	switch name {
	case "cd":
		_, ok := boundary.changeDirectory(args)
		return allowIf(ok, commandRead)
	case "echo", "true", "false", ":":
		return commandRead
	case "printf":
		return allowIf(safePrintf(args), commandRead)
	case "awk":
		return allowIf(safeAWK(args, boundary), commandRead)
	case "pwd":
		return allowIf(len(args) == 0 || (len(args) == 1 && (args[0] == "-L" || args[0] == "-P")), commandRead)
	case "find":
		return allowIf(safeFind(args, boundary), commandRead)
	case "git":
		if safeGitRead(args, boundary) {
			return commandRead
		}
	case "which", "whereis":
		return allowIf(len(args) > 0, commandRead)
	case "type":
		return allowIf(len(args) > 0 && !hasFlagPrefix(args, "-f", "-p", "-P"), commandRead)
	case "command":
		return allowIf(len(args) >= 2 && (args[0] == "-v" || args[0] == "-V"), commandRead)
	}
	if mode != config.AgentApprovalWrite {
		return commandUnknown
	}
	wb := pathBoundary{workspace: boundary.workspace, cwd: boundary.cwd}
	if spec, ok := writeSpecs[name]; ok {
		return allowIf(evalCmdSpec(spec, args, wb), commandWrite)
	}
	if spec, ok := netSpecs[name]; ok {
		return allowIf(evalCmdSpec(spec, args, wb), commandNetworkRead)
	}
	switch name {
	case "git":
		return classifyGitWrite(args, wb)
	case "go", "cargo", "make", "cmake", "ninja", "gradle", "gradlew", "mvn", "pytest", "ruff", "eslint", "prettier", "tsc", "vite":
		return allowIf(safeDevCommand(name, args, wb), commandWrite)
	case "npm", "pnpm", "yarn", "bun", "npx", "bunx":
		return allowIf(safePackageCommand(name, args, wb), commandWrite)
	case "python", "python3":
		return allowIf(len(args) == 2 && args[0] == "-c" && strings.TrimSpace(args[1]) != "", commandWrite)
	}
	return commandUnknown
}

func safeGitRead(args []string, b pathBoundary) bool {
	if len(args) == 0 || hasExternalLiteralArgument(args, b) ||
		hasFlagPrefix(args, "--ext-diff", "--textconv", "--open-files-in-pager", "--output", "--paginate", "--no-index", "--pathspec-from-file", "-p") {
		return false
	}
	switch args[0] {
	case "status", "diff", "log", "show", "grep", "ls-files", "rev-parse", "describe":
		return true
	case "remote":
		return len(args) == 1 || (len(args) == 2 && args[1] == "-v")
	case "branch":
		return len(args) == 1 || (len(args) == 2 && args[1] == "--show-current")
	}
	return false
}

func classifyGitWrite(args []string, b pathBoundary) commandClass {
	if len(args) == 0 || hasExternalLiteralArgument(args, b) {
		return commandUnknown
	}
	switch args[0] {
	case "add":
		return allowIf(len(args) > 1 && !hasFlagPrefix(args[1:], "--pathspec-from-file") && allPathsInside(b, nonFlagArguments(args[1:])), commandWrite)
	case "commit":
		return allowIf(!hasFlagPrefix(args[1:], "--pathspec-from-file"), commandWrite)
	case "fetch", "pull":
		return commandNetworkRead
	case "clone":
		if len(args) < 2 || hasFlagPrefix(args[1:], "--separate-git-dir", "--upload-pack", "-u", "--config", "-c") ||
			slices.ContainsFunc(args[1:], func(a string) bool { return strings.HasPrefix(a, "-u") && a != "-u" }) {
			return commandUnknown
		}
		dest := "."
		if len(args) >= 3 {
			dest = args[len(args)-1]
		}
		return allowIf(b.containsLiteral(dest), commandNetworkRead)
	}
	return commandUnknown
}

func safeDevCommand(name string, args []string, b pathBoundary) bool {
	hasAction := slices.ContainsFunc(args, func(a string) bool {
		n, _, _ := strings.Cut(strings.TrimLeft(strings.TrimSpace(a), "-"), "=")
		return oneOf(n, "install", "uninstall", "publish", "unpublish", "deploy", "release", "upload")
	})
	if hasExternalLiteralArgument(args, b) || hasAction || (name == "go" && hasFlagPrefix(args, "-exec", "-toolexec", "-overlay")) || (name == "cargo" && hasFlagPrefix(args, "--config")) {
		return false
	}
	if name == "gradlew" || (len(args) == 0 && (name == "make" || name == "ninja")) {
		return true
	}
	if len(args) == 0 {
		return false
	}
	switch name {
	case "go":
		return oneOf(args[0], "test", "build", "run", "generate", "fmt", "vet") || (len(args) > 1 && args[0] == "mod" && oneOf(args[1], "download", "tidy", "verify"))
	case "cargo":
		return oneOf(args[0], "test", "build", "check", "fmt", "clippy", "run", "fetch")
	}
	return true
}

func safePackageCommand(name string, args []string, b pathBoundary) bool {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") || hasExternalLiteralArgument(args, b) ||
		containsArgument(args, "publish", "unpublish", "deploy", "release", "upload", "deprecate", "owner", "token", "login", "logout", "adduser", "profile", "access", "team", "dist-tag", "config", "set", "global", "link", "unlink") ||
		hasFlagPrefix(args, "-g", "--global", "--prefix", "--cwd", "--dir", "--global-dir", "--global-bin-dir", "--cache", "--store-dir", "--modules-dir", "--userconfig", "--globalconfig", "--location", "--global-folder") {
		return false
	}
	runner := oneOf(name, "npx", "bunx") || oneOf(args[0], "exec", "dlx", "x")
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if opt, _, _ := strings.Cut(strings.ToLower(arg), "="); oneOf(opt, "--script-shell", "--shell", "--node-options") || (runner && oneOf(opt, "-c", "--call", "-p", "--package")) {
			return false
		}
	}
	return true
}

func safeFind(args []string, b pathBoundary) bool {
	var roots []string
	exprStarted := false
	for i, arg := range args {
		lower := strings.ToLower(arg)
		if oneOf(lower, "-delete", "-exec", "-execdir", "-ok", "-okdir", "-fprint", "-fprint0", "-fprintf", "-fls", "-files0-from", "-follow") || arg == "-L" || arg == "-H" ||
			(looksLikeExternalPath(arg) && !b.containsLiteral(arg)) ||
			((oneOf(lower, "-newer", "-anewer", "-cnewer", "-samefile") || (strings.HasPrefix(lower, "-newer") && len(lower) > 6)) && (i+1 >= len(args) || !b.containsLiteral(args[i+1]))) {
			return false
		}
		if !exprStarted && (strings.HasPrefix(arg, "-") || arg == "!" || arg == "(" || arg == ")") {
			exprStarted = true
		}
		if !exprStarted {
			roots = append(roots, arg)
		}
	}
	if len(roots) == 0 {
		roots = []string{"."}
	}
	return allPathsInside(b, roots)
}

func safePrintf(args []string) bool {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	} else if len(args) > 0 && strings.HasPrefix(args[0], "-v") {
		return false
	}
	if len(args) == 0 {
		return true
	}
	for i, f := 0, args[0]; i < len(f); i++ {
		if f[i] != '%' || i+1 >= len(f) {
			continue
		}
		if f[i+1] == '%' {
			i++
			continue
		}
		for j := i + 1; j < len(f); j++ {
			if f[j] == 'n' {
				return false
			}
			if (f[j] >= 'A' && f[j] <= 'Z') || (f[j] >= 'a' && f[j] <= 'z') {
				break
			}
		}
	}
	return true
}

func safeAWK(args []string, b pathBoundary) bool {
	awkIdent := func(c byte, start bool) bool {
		return c == '_' || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (!start && c >= '0' && c <= '9')
	}
	isAssign := func(s string) bool {
		name, _, ok := strings.Cut(s, "=")
		if !ok || name == "" || !awkIdent(name[0], true) {
			return false
		}
		for i := 1; i < len(name); i++ {
			if !awkIdent(name[i], false) {
				return false
			}
		}
		return true
	}
	checks := []flagCheck{
		{[]string{"-F", "--field-separator"}, func(v string) bool { return v != "" }},
		{[]string{"-v", "--assign"}, isAssign},
		{[]string{"-W"}, func(v string) bool {
			v, _, _ = strings.Cut(strings.ToLower(strings.TrimSpace(v)), "=")
			return oneOf(v, "posix", "traditional", "lint", "sandbox")
		}},
	}
	var prog string
	var inputs []string
	found, ended := false, false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !ended && arg == "--" {
			ended = true
			continue
		}
		if !ended && strings.HasPrefix(arg, "-") && arg != "-" {
			if m, ok := evalFlagChecks(args, &i, checks); m {
				if !ok {
					return false
				}
			} else if !oneOf(strings.ToLower(arg), "--posix", "--traditional", "--lint", "--sandbox") {
				return false
			}
			continue
		}
		prog, inputs, found = arg, args[i+1:], true
		break
	}
	if !found {
		return false
	}
	var quoted byte
	escaped := false
	for i := 0; i < len(prog); {
		ch := prog[i]
		if quoted != 0 {
			if !escaped && ch == quoted {
				quoted = 0
			}
			escaped, i = !escaped && ch == '\\', i+1
			continue
		}
		if ch == '"' {
			quoted, i = ch, i+1
			continue
		}
		if ch == '#' || ch == '>' || ch == '|' || ch == '@' || (ch == '\\' && i+1 < len(prog) && prog[i+1] == '\n') {
			return false
		}
		if awkIdent(ch, true) {
			start := i
			for i++; i < len(prog) && awkIdent(prog[i], false); i++ {
			}
			if oneOf(prog[start:i], "system", "getline", "argv", "argc", "environ") {
				return false
			}
			continue
		}
		i++
	}
	return quoted == 0 && !escaped && !slices.ContainsFunc(inputs, func(in string) bool { return in != "-" && !isAssign(in) && !b.containsLiteral(in) })
}

func classifyPowerShellCall(words []string, b pathBoundary, mode config.AgentApprovalMode) commandClass {
	name, args := strings.ToLower(words[0]), words[1:]
	psPaths := func() (paths []string) {
		for i := 0; i < len(args); i++ {
			if !strings.HasPrefix(args[i], "-") {
				paths = append(paths, args[i])
			} else if oneOf(args[i], "-path", "-literalpath", "-destination", "-file", "-outfile") && i+1 < len(args) {
				i++
				paths = append(paths, args[i])
			}
		}
		return paths
	}
	switch name {
	case "get-location", "pwd", "get-childitem", "gci", "ls", "dir", "get-content", "gc", "cat", "type", "measure-object", "select-string", "compare-object", "get-item", "get-command":
		paths := psPaths()
		if slices.ContainsFunc(paths, func(v string) bool {
			v = strings.TrimSpace(v)
			return powerShellProviderPath.MatchString(v) && !(len(v) >= 3 && v[1] == ':' && (v[2] == '\\' || v[2] == '/'))
		}) {
			return commandUnknown
		}
		return allowIf(allPathsInside(b, paths), commandRead)
	case "git":
		if safeGitRead(args, b) {
			return commandRead
		}
	}
	if mode != config.AgentApprovalWrite {
		return commandUnknown
	}
	wb := pathBoundary{workspace: b.workspace, cwd: b.cwd}
	switch name {
	case "new-item", "set-content", "add-content", "copy-item", "move-item", "remove-item":
		paths := psPaths()
		return allowIf((name != "remove-item" || !containsBroadWorkspaceTarget(wb, paths)) && allPathsInside(wb, paths), commandWrite)
	case "git":
		return classifyGitWrite(args, wb)
	case "npm", "pnpm", "yarn", "bun", "npx", "bunx":
		return allowIf(safePackageCommand(name, args, wb), commandWrite)
	case "go", "cargo", "dotnet", "msbuild":
		return allowIf(safeDevCommand(name, args, wb) || ((name == "dotnet" || name == "msbuild") && !hasExternalLiteralArgument(args, wb) && !containsArgument(args, "publish", "deploy")), commandWrite)
	case "invoke-webrequest", "iwr":
		uri := ""
		for i, a := range args {
			switch strings.ToLower(a) {
			case "-uri":
				if i+1 >= len(args) {
					return commandUnknown
				}
				uri = args[i+1]
			case "-method":
				if i+1 >= len(args) || !strings.EqualFold(args[i+1], "get") {
					return commandUnknown
				}
			case "-body", "-form", "-infile", "-credential", "-usedefaultcredentials", "-authentication", "-token":
				return commandUnknown
			case "-outfile":
				if i+1 >= len(args) || !wb.containsLiteral(args[i+1]) {
					return commandUnknown
				}
			default:
				if uri == "" && !strings.HasPrefix(a, "-") {
					uri = a
				}
			}
		}
		u := strings.ToLower(strings.TrimSpace(uri))
		return allowIf(strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://"), commandNetworkRead)
	}
	return commandUnknown
}

func containsBroadWorkspaceTarget(b pathBoundary, paths []string) bool {
	return slices.ContainsFunc(paths, func(v string) bool {
		v = strings.TrimSpace(v)
		return v == "" || v == "." || v == "./" || strings.ContainsAny(v, "*?[") || b.isWorkspaceRoot(v)
	})
}

func looksLikeExternalPath(v string) bool {
	v = strings.TrimSpace(v)
	return strings.HasPrefix(v, "/") || strings.HasPrefix(v, "~") || v == ".." || strings.HasPrefix(v, "../")
}

func hasExternalLiteralArgument(args []string, b pathBoundary) bool {
	return slices.ContainsFunc(args, func(a string) bool {
		if _, rhs, ok := strings.Cut(a, "="); ok {
			a = rhs
		}
		return looksLikeExternalPath(a) && !b.containsLiteral(a)
	})
}

func containsArgument(args []string, vals ...string) bool {
	return slices.ContainsFunc(args, func(a string) bool { return oneOf(strings.TrimSpace(a), vals...) })
}

func hasFlagPrefix(args []string, flags ...string) bool {
	return slices.ContainsFunc(args, func(a string) bool {
		l := strings.ToLower(a)
		return slices.ContainsFunc(flags, func(f string) bool { f = strings.ToLower(f); return l == f || strings.HasPrefix(l, f+"=") })
	})
}

func oneOf(value string, candidates ...string) bool {
	return slices.ContainsFunc(candidates, func(c string) bool { return strings.EqualFold(value, c) })
}

// --- Critical hard-deny rules ---

type criticalRule struct {
	id, reason string
	pattern    *regexp.Regexp
}

var (
	criticalCommandRules = []criticalRule{
		{"critical_recursive_root_delete", "Recursive forced deletion of root or home is blocked.", regexp.MustCompile(`(?i)(?:^|[;&|]\s*)(?:sudo\s+)?rm\s+(?:-[a-z]*r[a-z]*f[a-z]*|-[a-z]*f[a-z]*r[a-z]*|--recursive(?:\s+--force)?|--force\s+--recursive)\s+(?:--\s+)?(?:/|~|\$HOME|\$\{HOME\})(?:\s|$)`)},
		{"critical_fork_bomb", "Fork bombs are blocked.", regexp.MustCompile(`:\s*\(\s*\)\s*\{\s*:\s*\|\s*:\s*&\s*\}\s*;\s*:`)},
		{"critical_disk_format", "Disk formatting and partition rewriting are blocked.", regexp.MustCompile(`(?i)(?:^|[;&|]\s*)(?:sudo\s+)?(?:mkfs(?:\.[a-z0-9]+)?|wipefs|fdisk|parted)\b`)},
		{"critical_raw_device_write", "Writes to raw block devices are blocked.", regexp.MustCompile(`(?i)(?:^|[;&|]\s*)(?:sudo\s+)?dd\b[^\n;&|]*\bof\s*=\s*/dev/(?:sd|hd|vd|nvme|disk|rdisk)`)},
		{"critical_raw_device_redirect", "Redirected writes to raw block devices are blocked.", regexp.MustCompile(`(?i)(?:>|>>)\s*/dev/(?:sd|hd|vd|nvme|disk|rdisk)[a-z0-9]*\b`)},
		{"critical_device_destroy", "Block-device shredding and disk-encryption changes are blocked.", regexp.MustCompile(`(?i)(?:^|[;&|]\s*)(?:sudo\s+)?(?:shred\b[^\n;&|]*/dev/|cryptsetup\b)`)},
		{"critical_auth_files", "Changes to system authentication and sudo config are blocked.", regexp.MustCompile(`(?i)(?:^|[;&|]\s*)(?:sudo\s+)?(?:rm|mv|cp|install|chmod|chown|truncate|tee|sed)\b[^\n;&|]*(?:/etc/(?:passwd|shadow|sudoers)|/etc/sudoers\.d/)`)},
		{"critical_auth_file_redirect", "Redirected writes to system authentication and sudo config are blocked.", regexp.MustCompile(`(?i)(?:>|>>)\s*(?:/etc/(?:passwd|shadow|sudoers)|/etc/sudoers\.d/)`)},
		{"critical_power_control", "Host shutdown and reboot commands are blocked.", regexp.MustCompile(`(?i)(?:^|[;&|]\s*)(?:sudo\s+)?(?:shutdown|reboot|poweroff|halt)\b`)},
		{"critical_service_power_control", "Host shutdown and reboot via service managers are blocked.", regexp.MustCompile(`(?i)(?:^|[\s;&|])(?:(?:systemctl|loginctl)\b[^\r\n;&|]*(?:poweroff|reboot|halt)\b|(?:telinit|init)\s+[06]\b|launchctl\s+reboot\b)`)},
		{"critical_process_one", "Terminating host init or shutdown runlevel is blocked.", regexp.MustCompile(`(?i)(?:^|[;&|]\s*)(?:sudo\s+)?(?:kill\s+(?:-9|-kill|-[a-z]*k[a-z]*)\s+1\b|init\s+0\b)`)},
		{"critical_download_pipe_shell", "Piping downloaded content directly into a shell is blocked.", regexp.MustCompile(`(?i)(?:curl|wget)\b[^\n|]*\|\s*(?:sudo\s+)?(?:ba|z|k|fi)?sh\b|(?:invoke-webrequest|iwr|curl)\b[^\r\n|]*\|\s*(?:invoke-expression|iex)\b`)},
		{"critical_download_shell_substitution", "Executing downloaded content via substitution is blocked.", regexp.MustCompile("(?i)(?:\\beval\\s+[\"'`]?\\$\\(\\s*(?:curl|wget)\\b|\\beval\\s+`\\s*(?:curl|wget)\\b|(?:^|[\\s;&|(])(?:bash|sh|zsh|source|\\.)\\s+<\\(\\s*(?:curl|wget)\\b)")},
		{"critical_download_shell_command", "Executing downloaded content via shell -c is blocked.", regexp.MustCompile(`(?i)\b(?:ba|z|k|fi)?sh\b[^\r\n;&|]*-(?:c|lc)\s+["']?\$\(\s*(?:curl|wget)\b`)},
		{"critical_powershell_download_execute", "Executing downloaded content via PowerShell is blocked.", regexp.MustCompile(`(?i)\b(?:iex|invoke-expression)\b[^\r\n;|]*(?:iwr|invoke-webrequest|curl|wget)\b`)},
		{"critical_quoted_home_delete", "Recursive deletion of home directory is blocked.", regexp.MustCompile(`(?i)\brm\b[^\r\n;&|]*-[a-z]*r[a-z]*[^\r\n;&|]*(?:"\$(?:HOME|\{HOME\})(?:/\*)?"|'\$(?:HOME|\{HOME\})(?:/\*)?')`)},
		{"critical_find_root_delete", "Recursive root or home deletion via find/xargs is blocked.", regexp.MustCompile(`(?i)\bfind\s+(?:/|~|\$HOME|\$\{HOME\})(?:\s|$)[^\r\n|]*\|\s*xargs\b[^\r\n|]*(?:rm|unlink|rmdir|shred)\b`)},
		{"critical_find_symbolic_home_delete", "Recursive root or home deletion via find is blocked.", regexp.MustCompile(`(?i)\bfind\s+(?:"\$(?:HOME|\{HOME\})"|'?\$(?:HOME|\{HOME\})'?|~|/)(?:\s|$)[^\r\n|]*(?:-delete\b|-exec(?:dir)?\s+(?:sudo\s+)?(?:rm|unlink|rmdir|shred)\b)`)},
		{"critical_reverse_shell", "Reverse-shell commands are blocked.", regexp.MustCompile(`(?i)(?:\b(?:nc|ncat|netcat)\b[^\n;&|]*(?:\s-e\s|\s--exec\s)|/dev/(?:tcp|udp)/[^/\s]+/\d+)`)},
		{"critical_powershell_disk", "Destructive PowerShell disk commands are blocked.", regexp.MustCompile(`(?i)\b(?:format-volume|clear-disk|initialize-disk|remove-partition)\b`)},
		{"critical_powershell_power", "PowerShell host shutdown/restart commands are blocked.", regexp.MustCompile(`(?i)\b(?:stop-computer|restart-computer)\b`)},
		{"critical_powershell_root_delete", "Recursive forced deletion of drive root or home is blocked.", regexp.MustCompile(`(?i)\bremove-item\b[^\r\n;|]*(?:-[a-z]*recurse\b[^\r\n;|]*-[a-z]*force|-[a-z]*force\b[^\r\n;|]*-[a-z]*recurse)[^\r\n;|]*(?:[a-z]:\\|[a-z]:/|~|\$home)(?:\s|$)`)},
		{"critical_windows_disk", "Windows disk formatting/wiping commands are blocked.", regexp.MustCompile(`(?i)(?:^|[\s;&|])(?:format(?:\.com)?\s+[a-z]:|diskpart\b|cipher(?:\.exe)?\s+/w:[a-z]:)`)},
		{"critical_windows_root_delete", "Recursive deletion of a Windows drive root is blocked.", regexp.MustCompile(`(?i)(?:^|[\s;&|])(?:rd|rmdir|del|erase)(?:\.exe)?\b[^\r\n;&|]*/s\b[^\r\n;&|]*[a-z]:[\\/](?:\*|\s|$)`)},
		{"critical_windows_power", "Windows host shutdown/reboot commands are blocked.", regexp.MustCompile(`(?i)(?:^|[\s;&|])(?:shutdown(?:\.exe)?\b[^\r\n;&|]*(?:/s|/r|/p|/h)\b|wmic\b[^\r\n;&|]*\bcall\s+(?:shutdown|reboot)\b)`)},
		{"critical_powershell_encoded_command", "Encoded PowerShell commands are blocked.", regexp.MustCompile(`(?i)\b(?:pwsh|powershell)(?:\.exe)?\b[^\r\n;|]*\s-(?:e|ec|enc|enco|encod|encode|encoded|encodedc|encodedcommand)\b`)},
	}
	powerShellDriveRootPattern = regexp.MustCompile(`(?i)^[a-z]:\\?(?:\*)?$`)
	rawDevicePathPattern       = regexp.MustCompile(`^/dev/(?:(?:sd|hd|vd|xvd)[a-z][0-9]*|nvme[0-9]+n[0-9]+(?:p[0-9]+)?|mmcblk[0-9]+(?:p[0-9]+)?|md[0-9]+|loop[0-9]+|r?disk[0-9]+(?:s[0-9]+)?|mapper/[^/]+|disk/by-(?:id|path)/.+|k?mem)$`)
	criticalPowerArgs          = map[string][]string{"systemctl": {"poweroff", "reboot", "halt"}, "loginctl": {"poweroff", "reboot", "halt"}, "init": {"0", "6"}, "telinit": {"0", "6"}, "launchctl": {"reboot"}, "killall": {"init", "systemd", "launchd"}, "pkill": {"init", "systemd", "launchd"}}
	criticalDiskArgs           = map[string][]string{"diskutil": {"erasedisk", "partitiondisk", "zerodisk", "secureerase", "deletecontainer"}, "nvme": {"format", "sanitize"}}
)

func matchCriticalCommand(command, toolName, goos string) *Decision {
	norm := strings.TrimSpace(command)
	for _, r := range criticalCommandRules {
		if r.pattern.MatchString(norm) {
			d := decide(ActionDeny, r.id, RiskCritical, r.reason)
			return &d
		}
	}
	if usesPowerShell(toolName, goos) {
		return criticalPowerShellCommand(norm)
	}
	return criticalBashCommand(norm)
}

func criticalBashCommand(command string) *Decision {
	file, err := parseBash(command)
	if err != nil {
		return nil
	}
	var blocked *Decision
	denyWith := func(id, reason string) { d := decide(ActionDeny, id, RiskCritical, reason); blocked = &d }
	syntax.Walk(file, func(node syntax.Node) bool {
		if blocked != nil || node == nil {
			return blocked == nil
		}
		call, ok := node.(*syntax.CallExpr)
		if !ok {
			return true
		}
		words := make([]string, 0, len(call.Args))
		for _, w := range call.Args {
			v, lit := resolveBashWord(w, nil, true, false)
			if !lit {
				return false
			}
			words = append(words, v)
		}
		if words = unwrapCommandPrefix(words); len(words) == 0 {
			return false
		}
		name := commandBase(words[0])
		if name == "busybox" && len(words) > 1 {
			words, name = words[1:], commandBase(words[1])
		}
		args := words[1:]
		if d := criticalInvocation(name, args); d != nil {
			blocked = d
			return false
		}
		switch {
		case name == "rm" && criticalRecursiveTarget(args, "rR", 0):
			denyWith("critical_recursive_root_delete", "Recursive forced deletion of root or home is blocked.")
		case oneOf(name, "chmod", "chown") && criticalRecursiveTarget(args, "R", 1):
			denyWith("critical_recursive_root_permissions", "Recursive root permission or ownership changes are blocked.")
		case oneOf(name, "cp", "mv", "install", "tee", "truncate", "shred") && slices.ContainsFunc(nonFlagArguments(args), isRawDevice):
			denyWith("critical_raw_device_write", "Writes to raw block devices are blocked.")
		case name == "find" && criticalFindDelete(args):
			denyWith("critical_recursive_root_delete", "Recursive deletion of root or home is blocked.")
		case name == "eval" && len(args) > 0:
			blocked = matchCriticalCommand(strings.Join(args, " "), "bash", "")
		case name == "xargs":
			for i, a := range args {
				if a == "--" {
					blocked = matchCriticalCommand(strings.Join(args[i+1:], " "), "bash", "")
					break
				}
				if !strings.HasPrefix(a, "-") {
					blocked = matchCriticalCommand(strings.Join(args[i:], " "), "bash", "")
					break
				}
			}
		case oneOf(name, "sh", "bash", "zsh", "ksh", "fish", "pwsh", "powershell"):
			for i, arg := range args {
				isFlag := (oneOf(name, "pwsh", "powershell") && (strings.EqualFold(arg, "-c") || strings.HasPrefix("-command", strings.ToLower(arg)))) ||
					(!oneOf(name, "pwsh", "powershell") && len(arg) > 1 && arg[0] == '-' && arg[1] != '-' && strings.ContainsRune(arg[1:], 'c'))
				if isFlag && i+1 < len(args) {
					blocked = matchCriticalCommand(args[i+1], name, "")
					break
				}
			}
		}
		return false
	})
	return blocked
}

func criticalInvocation(name string, args []string) *Decision {
	denyPtr := func(id, reason string) *Decision { d := decide(ActionDeny, id, RiskCritical, reason); return &d }
	if oneOf(name, "shutdown", "reboot", "poweroff", "halt") ||
		(len(criticalPowerArgs[name]) > 0 && containsArgument(args, criticalPowerArgs[name]...)) ||
		(name == "kill" && slices.ContainsFunc(args, func(v string) bool { v = strings.TrimSpace(v); return v == "1" || strings.TrimLeft(v, "0") == "1" })) {
		return denyPtr("critical_power_control", "Host shutdown, reboot, and init-process termination are blocked.")
	}
	if name == "mkfs" || strings.HasPrefix(name, "mkfs.") || strings.HasPrefix(name, "newfs") ||
		oneOf(name, "wipefs", "fdisk", "cfdisk", "sfdisk", "parted", "sgdisk", "cryptsetup", "blkdiscard") ||
		(len(criticalDiskArgs[name]) > 0 && containsArgument(args, criticalDiskArgs[name]...)) ||
		(name == "hdparm" && slices.ContainsFunc(args, func(v string) bool { return strings.HasPrefix(strings.ToLower(v), "--security-erase") })) {
		return denyPtr("critical_disk_format", "Disk formatting, wiping, and partition rewriting are blocked.")
	}
	if name == "dd" {
		for _, v := range args {
			if target, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(v)), "of="); ok && isRawDevice(target) {
				return denyPtr("critical_raw_device_write", "Writes to raw block devices are blocked.")
			}
		}
	}
	if oneOf(name, "rm", "mv", "cp", "install", "chmod", "chown", "truncate", "tee", "sed", "ln") {
		for _, arg := range args {
			if _, rhs, ok := strings.Cut(arg, "="); ok {
				arg = rhs
			}
			v := path.Clean(strings.Trim(strings.ReplaceAll(strings.TrimSpace(arg), "\\", "/"), `"'`))
			if v == "/etc/passwd" || v == "/etc/shadow" || v == "/etc/sudoers" || strings.HasPrefix(v, "/etc/sudoers.d/") {
				return denyPtr("critical_auth_files", "Changes to system authentication and sudo config are blocked.")
			}
		}
	}
	return nil
}

func unwrapCommandPrefix(words []string) []string {
	for len(words) > 0 {
		switch commandBase(words[0]) {
		case "sudo", "command", "nohup", "exec":
			for words = words[1:]; len(words) > 0 && strings.HasPrefix(words[0], "-"); words = words[1:] {
			}
		case "env":
			for words = words[1:]; len(words) > 0 && (strings.HasPrefix(words[0], "-") || strings.Contains(words[0], "=")); words = words[1:] {
			}
		default:
			return words
		}
	}
	return words
}

func commandBase(v string) string {
	return strings.ToLower(path.Base(strings.ReplaceAll(strings.TrimSpace(v), "\\", "/")))
}

func criticalRecursiveTarget(args []string, shortChars string, skip int) bool {
	recursive, ended := false, false
	var ops []string
	for _, a := range args {
		if !ended && a == "--" {
			ended = true
			continue
		}
		if !ended && strings.HasPrefix(a, "-") && a != "-" {
			if a == "--recursive" || (!strings.HasPrefix(a, "--") && strings.ContainsAny(a[1:], shortChars)) {
				recursive = true
			}
			continue
		}
		ops = append(ops, a)
	}
	return recursive && len(ops) > skip && slices.ContainsFunc(ops[skip:], criticalDeleteTarget)
}

func criticalFindDelete(args []string) bool {
	rootTarget, destructive := false, false
	for i, arg := range args {
		if criticalDeleteTarget(arg) {
			rootTarget = true
		}
		if arg == "-delete" {
			destructive = true
		}
		if oneOf(arg, "-exec", "-execdir") && i+1 < len(args) {
			end := i + 1
			for end < len(args) && args[end] != ";" && args[end] != "+" {
				end++
			}
			nested := unwrapCommandPrefix(args[i+1 : end])
			if len(nested) > 0 && oneOf(commandBase(nested[0]), "rm", "unlink", "rmdir", "shred") {
				destructive = true
			}
			if matchCriticalCommand(strings.Join(nested, " "), "bash", "") != nil {
				return true
			}
		}
	}
	return rootTarget && destructive
}

func criticalPowerShellCommand(command string) *Decision {
	for _, seg := range strings.FieldsFunc(command, func(r rune) bool { return r == '|' || r == ';' }) {
		words, ok := splitSimplePowerShellWords(seg)
		if !ok || len(words) == 0 || !oneOf(commandBase(words[0]), "remove-item", "rm", "ri", "del", "erase", "rmdir", "rd") || !containsArgument(words[1:], "-recurse", "-r") {
			continue
		}
		for _, w := range words[1:] {
			v := strings.TrimSpace(strings.ReplaceAll(w, "/", "\\"))
			if v == "~" || v == "~\\*" || oneOf(v, "$HOME", "$HOME\\*", "$env:USERPROFILE", "$env:USERPROFILE\\*") ||
				powerShellDriveRootPattern.MatchString(v) || criticalDeleteTarget(v) {
				d := decide(ActionDeny, "critical_powershell_root_delete", RiskCritical, "Recursive deletion of drive root or home is blocked.")
				return &d
			}
		}
	}
	return nil
}

func criticalDeleteTarget(value string) bool {
	norm := strings.Trim(strings.TrimSpace(strings.ReplaceAll(value, "\\", "/")), `"'`)
	if norm == "" {
		return false
	}
	cleaned := path.Clean(norm)
	if cleaned == "/" || strings.HasPrefix(norm, "/*") {
		return true
	}
	for _, sym := range []string{"~", "$HOME", "${HOME}"} {
		if cleaned == sym || cleaned == sym+"/*" || cleaned == sym+"/**" {
			return true
		}
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		ch := path.Clean(strings.ReplaceAll(home, "\\", "/"))
		return cleaned == ch || cleaned == ch+"/*" || cleaned == ch+"/**"
	}
	return false
}

func isRawDevice(v string) bool {
	v = path.Clean(strings.Trim(strings.ReplaceAll(strings.TrimSpace(v), "\\", "/"), `"'`))
	return v == "/proc/sysrq-trigger" || rawDevicePathPattern.MatchString(v)
}
