package toolapproval

import (
	"regexp"
	"slices"
	"strings"

	"denova/config"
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
		"ls":       {denyShort: "L", denyFlags: []string{"--dereference", "--followlinks"}},
		"tree":     {denyShort: "l", denyFlags: []string{"--dereference", "--followlinks"}},
		"file":     {denyFlags: []string{"-f", "-F", "--files-from"}},
		"du":       {denyShort: "LH", denyFlags: []string{"--dereference", "--dereference-args", "--files0-from"}, pathFlags: []string{"--exclude-from"}},
		"df":       {}, "stat": {}, "realpath": {}, "readlink": {}, "basename": {}, "dirname": {},
		"cat":      {}, "head": {}, "tail": {}, "nl": {}, "cmp": {},
		"wc":       {denyFlags: []string{"--files0-from"}},
		"xxd":      {denyShort: "r", denyPrefix: []string{"--revert"}},
		"diff":     {denyFlags: []string{"-o", "-O", "--output"}, pathFlags: []string{"--from-file", "--to-file"}},
		"sort":     {denyFlags: []string{"-o", "-O", "--output", "-T", "--temporary-directory", "--compress-program"}, pathFlags: []string{"--random-source"}},
		"uniq":     {valueOpts: []string{"-f", "--skip-fields", "-s", "--skip-chars", "-w", "--check-chars"}, maxOps: 1, maxOpsSet: true},
		"cut":      {valueOpts: []string{"-b", "--bytes", "-c", "--characters", "-d", "--delimiter", "-f", "--fields", "--output-delimiter"}},
		"tr":       {minOps: 1, maxOps: 2, maxOpsSet: true, opMode: opsNone},
		"rg":       {denyShort: "L", denyFlags: []string{"--follow", "--pre", "--config"}, pathFlags: []string{"--ignore-file"}, requireArgs: true, opMode: opsSearch},
		"grep":     {denyShort: "R", denyFlags: []string{"--dereference-recursive"}, pathFlags: []string{"-f", "--file", "--exclude-from"}, requireArgs: true, opMode: opsSearch},
		"jq":       {denyFlags: []string{"-f", "-F", "--from-file", "-l", "-L", "--library-path"}, minOps: 1, skipOps: 1},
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
