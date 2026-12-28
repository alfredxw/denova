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
	credFlags = "--user --proxy-user --oauth2-bearer --pass --negotiate --ntlm --anyauth --basic --digest --aws-sigv4 --http-user --http-password --proxy-password --password"
)

type (
	cmdSpec struct {
		denyShort, cookieFlag                       string
		denyFlags, denyPrefix, pathFlags, valueOpts string
		methodFlags, headerFlags                    string
		allowURLFlag, maxOpsSet, requireArgs        bool
		minOps, maxOps, skipOps                     int
		noBroadTarget                               bool
		opMode                                      operandMode
	}
	flagCheck struct {
		flags string
		valid func(string) bool
	}
	criticalRule struct {
		id, reason string
		pattern    *regexp.Regexp
	}
)

func evalFlagChecks(args []string, i *int, checks []flagCheck) (matched, ok bool) {
	arg, lower := args[*i], strings.ToLower(args[*i])
	for _, c := range checks {
		for _, flag := range strings.Fields(c.flags) {
			var val string
			next, hit, isLong := false, false, strings.HasPrefix(flag, "--")
			switch {
			case (isLong && lower == flag) || (!isLong && arg == flag):
				hit = true
				if *i+1 < len(args) {
					val, next = args[*i+1], true
				}
			case isLong && strings.HasPrefix(lower, flag+"="):
				val, hit = arg[len(flag)+1:], true
			case !isLong && !strings.HasPrefix(arg, "--") && strings.HasPrefix(arg, flag):
				val, hit = arg[len(flag):], true
			}
			if hit {
				if !c.valid(val) {
					return true, false
				}
				if next {
					*i++
				}
				return true, true
			}
		}
	}
	return false, true
}

func evalCmdSpec(spec cmdSpec, args []string, b pathBoundary) bool {
	if (spec.requireArgs && len(args) == 0) || (spec.opMode == opsNet && hasExternalLiteralArgument(args, b)) {
		return false
	}
	if spec.opMode == opsNet && slices.ContainsFunc(args, func(arg string) bool {
		l := strings.ToLower(arg)
		return strings.Contains(l, "://") && !strings.HasPrefix(l, "http://") && !strings.HasPrefix(l, "https://") &&
			!(spec.allowURLFlag && (strings.HasPrefix(l, "--url=http://") || strings.HasPrefix(l, "--url=https://")))
	}) {
		return false
	}
	denyFlags, denyPrefix, valueOpts := strings.Fields(spec.denyFlags), strings.Fields(spec.denyPrefix), strings.Fields(spec.valueOpts)
	effectiveDenyShort := spec.denyShort + shortFlagChars(denyFlags)
	checkedShort := shortFlagChars(strings.Fields(spec.methodFlags+" "+spec.headerFlags+" "+spec.pathFlags+" "+spec.cookieFlag))
	checks := []flagCheck{
		{spec.methodFlags, func(v string) bool { return strings.EqualFold(v, "GET") }},
		{spec.headerFlags, func(v string) bool {
			h := strings.ToLower(strings.TrimSpace(v))
			return !strings.HasPrefix(h, "authorization:") && !strings.HasPrefix(h, "proxy-authorization:") && !strings.HasPrefix(h, "cookie:")
		}},
		{spec.pathFlags, func(v string) bool { return v != "" && b.containsLiteral(v) }},
	}
	ops, ok := scanFlags(args, false, func(arg string, i *int) bool {
		lower := strings.ToLower(arg)
		isShortBundle := len(arg) > 2 && arg[0] == '-' && arg[1] != '-'
		if (!strings.HasPrefix(arg, "--") && effectiveDenyShort != "" && strings.ContainsAny(arg[1:], effectiveDenyShort)) ||
			(isShortBundle && checkedShort != "" && !strings.ContainsAny(arg[1:2], checkedShort) && strings.ContainsAny(arg[2:], checkedShort)) ||
			slices.ContainsFunc(denyPrefix, func(p string) bool { return strings.HasPrefix(lower, p) }) ||
			slices.ContainsFunc(denyFlags, func(f string) bool {
				if strings.HasPrefix(f, "--") {
					return lower == f || strings.HasPrefix(lower, f+"=")
				}
				return arg == f || (!strings.HasPrefix(arg, "--") && strings.HasPrefix(arg, f))
			}) {
			return false
		}
		if matched, ok := evalFlagChecks(args, i, checks); matched {
			return ok
		}
		if spec.cookieFlag != "" && strings.HasPrefix(arg, spec.cookieFlag) && arg != spec.cookieFlag {
			val := arg[len(spec.cookieFlag):]
			return !looksLikeExternalPath(val) || b.containsLiteral(val)
		}
		if name, _, hasEq := strings.Cut(lower, "="); !hasEq && oneOf(name, valueOpts...) {
			if *i+1 >= len(args) {
				return false
			}
			*i++
		}
		return true
	})
	if !ok || len(ops) < spec.minOps || (spec.maxOpsSet && len(ops) > spec.maxOps) {
		return false
	}
	ops = ops[min(spec.skipOps, len(ops)):]
	if spec.noBroadTarget && containsBroadWorkspaceTarget(b, ops) {
		return false
	}
	switch spec.opMode {
	case opsAllInside:
		return allPathsInside(b, ops)
	case opsSearch:
		return !slices.ContainsFunc(ops, func(op string) bool {
			return (strings.HasPrefix(op, "/") || strings.HasPrefix(op, "~") || strings.HasPrefix(op, "..")) && !b.containsLiteral(op)
		})
	}
	return true
}

var (
	versionCommands = strings.Fields("bash zsh pwsh node npm pnpm yarn bun go python python3 ruby java javac cargo rustc git rg grep jq make cmake ninja")
	readSpecs       = map[string]cmdSpec{
		"ls": {denyShort: "L", denyFlags: "--dereference --followlinks"}, "tree": {denyShort: "l", denyFlags: "--dereference --followlinks"},
		"file": {denyFlags: "-f -F --files-from"}, "du": {denyShort: "LH", denyFlags: "--dereference --dereference-args --files0-from", pathFlags: "--exclude-from"},
		"df": {}, "stat": {}, "realpath": {}, "readlink": {}, "basename": {}, "dirname": {},
		"cat": {}, "head": {}, "tail": {}, "nl": {}, "cmp": {},
		"echo": {opMode: opsNone}, "true": {opMode: opsNone}, "false": {opMode: opsNone}, ":": {opMode: opsNone},
		"which": {requireArgs: true, opMode: opsNone}, "whereis": {requireArgs: true, opMode: opsNone},
		"wc":   {denyFlags: "--files0-from"},
		"xxd":  {denyShort: "r", denyPrefix: "--revert"},
		"diff": {denyFlags: "-o -O --output", pathFlags: "--from-file --to-file"},
		"sort": {denyFlags: "-o -O --output -T --temporary-directory --compress-program", pathFlags: "--random-source"},
		"uniq": {valueOpts: "-f --skip-fields -s --skip-chars -w --check-chars", maxOps: 1, maxOpsSet: true},
		"cut":  {valueOpts: "-b --bytes -c --characters -d --delimiter -f --fields --output-delimiter"},
		"tr":   {minOps: 1, maxOps: 2, maxOpsSet: true, opMode: opsNone},
		"rg":   {denyShort: "L", denyFlags: "--follow --pre --config", pathFlags: "--ignore-file", requireArgs: true, opMode: opsSearch},
		"grep": {denyShort: "R", denyFlags: "--dereference-recursive", pathFlags: "-f --file --exclude-from", requireArgs: true, opMode: opsSearch},
		"jq":   {denyFlags: "-f -F --from-file -l -L --library-path", minOps: 1, skipOps: 1},
	}
	writeSpecs = map[string]cmdSpec{
		"mkdir": {minOps: 1}, "touch": {pathFlags: "-r --reference", minOps: 1},
		"cp": {pathFlags: "-t --target-directory", minOps: 2}, "mv": {pathFlags: "-t --target-directory", minOps: 2},
		"rm": {minOps: 1, noBroadTarget: true}, "rmdir": {minOps: 1, noBroadTarget: true}, "tee": {requireArgs: true},
	}
	netSpecs = map[string]cmdSpec{
		"curl": {
			requireArgs: true, opMode: opsNet, allowURLFlag: true, cookieFlag: "-b",
			denyFlags:   "-d -F -T -K -n -w -u -U --data --data-raw --data-binary --data-urlencode --form --upload-file --config --netrc --netrc-optional --write-out --unix-socket --abstract-unix-socket " + credFlags,
			methodFlags: "-X --request", headerFlags: "-H --header",
			pathFlags: "-o -D -c --output --output-dir --netrc-file --cookie --cookie-jar --cert --key --dump-header --trace --trace-ascii --stderr --alt-svc --hsts --etag-save",
		},
		"wget": {
			requireArgs: true, opMode: opsNet, denyPrefix: "--post-",
			denyFlags:   "-e -i -u --execute --config --use-askpass --input-file --body-data --body-file " + credFlags,
			methodFlags: "--method", headerFlags: "--header",
			pathFlags: "-O -P -o -a --output-document --directory-prefix --output-file --append-output --save-cookies --load-cookies --ca-certificate --certificate --private-key --warc-file --warc-tempdir",
		},
	}
	powerShellProviderPath = regexp.MustCompile(`(?i)^[a-z][a-z0-9.+-]*:`)
	criticalCommandRules   = []criticalRule{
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

func allowIf(ok bool, class commandClass) commandClass {
	if ok {
		return class
	}
	return commandUnknown
}

func classifySharedWrite(name string, args []string, wb pathBoundary) (commandClass, bool) {
	switch name {
	case "git":
		return classifyGitWrite(args, wb), true
	case "npm", "pnpm", "yarn", "bun", "npx", "bunx":
		return allowIf(safePackageCommand(name, args, wb), commandWrite), true
	case "go", "cargo":
		return allowIf(safeDevCommand(name, args, wb), commandWrite), true
	}
	return commandUnknown, false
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
	if cls, ok := classifySharedWrite(name, args, wb); ok {
		return cls
	}
	switch name {
	case "make", "cmake", "ninja", "gradle", "gradlew", "mvn", "pytest", "ruff", "eslint", "prettier", "tsc", "vite":
		return allowIf(safeDevCommand(name, args, wb), commandWrite)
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
		if exprStarted = exprStarted || strings.HasPrefix(arg, "-") || arg == "!" || arg == "(" || arg == ")"; !exprStarted {
			roots = append(roots, arg)
		}
	}
	if len(roots) == 0 {
		return b.containsLiteral(".")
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
		return ok && name != "" && awkIdent(name[0], true) && strings.IndexFunc(name[1:], func(r rune) bool { return r > 127 || !awkIdent(byte(r), false) }) == -1
	}
	checks := []flagCheck{
		{"-F --field-separator", func(v string) bool { return v != "" }},
		{"-v --assign", isAssign},
		{"-W", func(v string) bool {
			v, _, _ = strings.Cut(strings.ToLower(strings.TrimSpace(v)), "=")
			return oneOf(v, "posix", "traditional", "lint", "sandbox")
		}},
	}
	rest, ok := scanFlags(args, true, func(arg string, i *int) bool {
		if m, ok := evalFlagChecks(args, i, checks); m {
			return ok
		}
		return oneOf(arg, "--posix", "--traditional", "--lint", "--sandbox")
	})
	if !ok || len(rest) == 0 {
		return false
	}
	// Track token context so AWK regex literals (/.../) are distinguished from
	// division (/) and never desynchronize double-quoted string scanning.
	prog, inputs := rest[0], rest[1:]
	expectValue, pendingCondParen := true, false
	var condParenStack []bool
	for i := 0; i < len(prog); {
		ch := prog[i]
		switch {
		case ch == ' ' || ch == '\t' || ch == '\r':
			i++
		case ch == '\n':
			expectValue, pendingCondParen, i = true, false, i+1
		case ch == '"':
			end, ok := scanAWKQuotedString(prog, i)
			if !ok {
				return false
			}
			expectValue, pendingCondParen, i = false, false, end
		case ch == '/' && expectValue:
			end, ok := scanAWKRegexLiteral(prog, i)
			if !ok {
				return false
			}
			expectValue, pendingCondParen, i = false, false, end
		case ch == '#' || ch == '>' || ch == '|' || ch == '@' || (ch == '\\' && i+1 < len(prog) && prog[i+1] == '\n'):
			return false
		case ch == '(':
			condParenStack = append(condParenStack, pendingCondParen)
			expectValue, pendingCondParen, i = true, false, i+1
		case ch == ')':
			isCond := false
			if n := len(condParenStack); n > 0 {
				isCond = condParenStack[n-1]
				condParenStack = condParenStack[:n-1]
			}
			expectValue, pendingCondParen, i = isCond, false, i+1
		case ch == ']':
			expectValue, pendingCondParen, i = false, false, i+1
		case (ch == '+' || ch == '-') && i+1 < len(prog) && prog[i+1] == ch:
			pendingCondParen, i = false, i+2
		case strings.ContainsRune("{};[,~!=+-*%^<?:&/", rune(ch)):
			expectValue, pendingCondParen, i = true, false, i+1
		case ch >= '0' && ch <= '9':
			for i++; i < len(prog) && ((prog[i] >= '0' && prog[i] <= '9') || prog[i] == '.'); i++ {
			}
			expectValue, pendingCondParen = false, false
		case awkIdent(ch, true):
			start := i
			for i++; i < len(prog) && awkIdent(prog[i], false); i++ {
			}
			word := prog[start:i]
			if oneOf(word, "system", "getline", "argv", "argc", "environ") {
				return false
			}
			pendingCondParen = oneOf(word, "if", "while", "for")
			expectValue = pendingCondParen || oneOf(word, "print", "printf", "return", "delete", "exit", "in", "do", "else")
		default:
			expectValue, pendingCondParen, i = false, false, i+1
		}
	}
	return len(condParenStack) == 0 && !slices.ContainsFunc(inputs, func(in string) bool { return in != "-" && !isAssign(in) && !b.containsLiteral(in) })
}

func shortFlagChars(flags []string) string {
	var b strings.Builder
	for _, f := range flags {
		if len(f) == 2 && f[0] == '-' && f[1] != '-' {
			b.WriteByte(f[1])
		}
	}
	return b.String()
}

func scanAWKQuotedString(prog string, start int) (int, bool) {
	escaped := false
	for i := start + 1; i < len(prog); i++ {
		ch := prog[i]
		if ch == '\n' {
			return 0, false
		}
		if escaped {
			escaped = false
			continue
		}
		if ch == '\\' {
			escaped = true
			continue
		}
		if ch == '"' {
			return i + 1, true
		}
	}
	return 0, false
}

func scanAWKRegexLiteral(prog string, start int) (int, bool) {
	inClass, classStart, escaped := false, -1, false
	for i := start + 1; i < len(prog); i++ {
		ch := prog[i]
		if ch == '\n' {
			return 0, false
		}
		if escaped {
			escaped = false
			continue
		}
		if inClass {
			// Fail closed on backslash-escaped class delimiters that differ between gawk and POSIX/BSD awk.
			if ch == '\\' {
				if i+1 >= len(prog) || strings.ContainsRune(`]/"\`, rune(prog[i+1])) {
					return 0, false
				}
				escaped = true
				continue
			}
			if ch == '[' && i+1 < len(prog) && (prog[i+1] == ':' || prog[i+1] == '.' || prog[i+1] == '=') {
				delim := prog[i+1]
				end := strings.Index(prog[i+2:], string([]byte{delim, ']'}))
				if end < 0 {
					return 0, false
				}
				i += 2 + end + 1
				continue
			}
			if ch == ']' && i > classStart {
				inClass = false
			}
			continue
		}
		if ch == '\\' {
			escaped = true
			continue
		}
		if ch == '[' {
			inClass, classStart = true, i+1
			if classStart < len(prog) && prog[classStart] == '^' {
				classStart++
			}
			continue
		}
		if ch == '/' {
			return i + 1, true
		}
	}
	return 0, false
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
	if cls, ok := classifySharedWrite(name, args, wb); ok {
		return cls
	}
	switch name {
	case "new-item", "set-content", "add-content", "copy-item", "move-item", "remove-item":
		paths := psPaths()
		return allowIf((name != "remove-item" || !containsBroadWorkspaceTarget(wb, paths)) && allPathsInside(wb, paths), commandWrite)
	case "dotnet", "msbuild":
		return allowIf(!hasExternalLiteralArgument(args, wb) && !containsArgument(args, "publish", "deploy"), commandWrite)
	case "invoke-webrequest", "iwr":
		uri := ""
		for i, a := range args {
			l, hasNext := strings.ToLower(a), i+1 < len(args)
			switch {
			case l == "-uri" && hasNext:
				uri = args[i+1]
			case l == "-uri" || (l == "-method" && (!hasNext || !strings.EqualFold(args[i+1], "get"))) ||
				(l == "-outfile" && (!hasNext || !wb.containsLiteral(args[i+1]))) ||
				oneOf(l, "-body", "-form", "-infile", "-credential", "-usedefaultcredentials", "-authentication", "-token"):
				return commandUnknown
			case uri == "" && !strings.HasPrefix(a, "-"):
				uri = a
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

func denyCrit(id, reason string) *Decision {
	d := decide(ActionDeny, id, RiskCritical, reason)
	return &d
}

func cleanSlashPath(v string) string {
	return path.Clean(strings.Trim(strings.TrimSpace(strings.ReplaceAll(v, "\\", "/")), `"'`))
}

func matchCriticalCommand(command, toolName, goos string) *Decision {
	norm := strings.TrimSpace(command)
	for _, r := range criticalCommandRules {
		if r.pattern.MatchString(norm) {
			return denyCrit(r.id, r.reason)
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
	syntax.Walk(file, func(node syntax.Node) bool {
		if blocked != nil || node == nil {
			return blocked == nil
		}
		call, ok := node.(*syntax.CallExpr)
		if !ok {
			return true
		}
		words, lit := resolveBashWords(call.Args, nil, true)
		if !lit {
			return blocked == nil
		}
		if words = unwrapCommandPrefix(words); len(words) == 0 {
			return blocked == nil
		}
		name := commandBase(words[0])
		if name == "busybox" && len(words) > 1 {
			words, name = words[1:], commandBase(words[1])
		}
		args := words[1:]
		switch {
		case oneOf(name, "shutdown", "reboot", "poweroff", "halt") ||
			(len(criticalPowerArgs[name]) > 0 && containsArgument(args, criticalPowerArgs[name]...)) ||
			(name == "kill" && slices.ContainsFunc(args, func(v string) bool { v = strings.TrimSpace(v); return v == "1" || strings.TrimLeft(v, "0") == "1" })):
			blocked = denyCrit("critical_power_control", "Host shutdown, reboot, and init-process termination are blocked.")
		case name == "mkfs" || strings.HasPrefix(name, "mkfs.") || strings.HasPrefix(name, "newfs") ||
			oneOf(name, "wipefs", "fdisk", "cfdisk", "sfdisk", "parted", "sgdisk", "cryptsetup", "blkdiscard") ||
			(len(criticalDiskArgs[name]) > 0 && containsArgument(args, criticalDiskArgs[name]...)) ||
			(name == "hdparm" && slices.ContainsFunc(args, func(v string) bool { return strings.HasPrefix(strings.ToLower(v), "--security-erase") })):
			blocked = denyCrit("critical_disk_format", "Disk formatting, wiping, and partition rewriting are blocked.")
		case name == "dd" && slices.ContainsFunc(args, func(v string) bool {
			t, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(v)), "of=")
			return ok && isRawDevice(t)
		}):
			blocked = denyCrit("critical_raw_device_write", "Writes to raw block devices are blocked.")
		case oneOf(name, "rm", "mv", "cp", "install", "chmod", "chown", "truncate", "tee", "sed", "ln") && slices.ContainsFunc(args, func(arg string) bool {
			if _, rhs, ok := strings.Cut(arg, "="); ok {
				arg = rhs
			}
			v := cleanSlashPath(arg)
			return v == "/etc/passwd" || v == "/etc/shadow" || v == "/etc/sudoers" || strings.HasPrefix(v, "/etc/sudoers.d/")
		}):
			blocked = denyCrit("critical_auth_files", "Changes to system authentication and sudo config are blocked.")
		case name == "rm" && criticalRecursiveTarget(args, "rR", 0):
			blocked = denyCrit("critical_recursive_root_delete", "Recursive forced deletion of root or home is blocked.")
		case oneOf(name, "chmod", "chown") && criticalRecursiveTarget(args, "R", 1):
			blocked = denyCrit("critical_recursive_root_permissions", "Recursive root permission or ownership changes are blocked.")
		case oneOf(name, "cp", "mv", "install", "tee", "truncate", "shred") && slices.ContainsFunc(nonFlagArguments(args), isRawDevice):
			blocked = denyCrit("critical_raw_device_write", "Writes to raw block devices are blocked.")
		case name == "find" && criticalFindDelete(args):
			blocked = denyCrit("critical_recursive_root_delete", "Recursive deletion of root or home is blocked.")
		case name == "eval" && len(args) > 0:
			blocked = matchCriticalCommand(strings.Join(args, " "), "bash", "")
		case name == "xargs":
			if rest, _ := scanFlags(args, true, nil); len(rest) > 0 {
				blocked = matchCriticalCommand(strings.Join(rest, " "), "bash", "")
			}
		case oneOf(name, "sh", "bash", "zsh", "ksh", "fish", "pwsh", "powershell"):
			isPS := oneOf(name, "pwsh", "powershell")
			for i, arg := range args {
				isFlag := (isPS && (strings.EqualFold(arg, "-c") || strings.HasPrefix("-command", strings.ToLower(arg)))) ||
					(!isPS && len(arg) > 1 && arg[0] == '-' && arg[1] != '-' && strings.ContainsRune(arg[1:], 'c'))
				if isFlag && i+1 < len(args) {
					blocked = matchCriticalCommand(args[i+1], name, "")
					break
				}
			}
		}
		return blocked == nil
	})
	return blocked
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
	recursive := false
	ops, _ := scanFlags(args, false, func(a string, _ *int) bool {
		recursive = recursive || a == "--recursive" || (!strings.HasPrefix(a, "--") && strings.ContainsAny(a[1:], shortChars))
		return true
	})
	return recursive && len(ops) > skip && slices.ContainsFunc(ops[skip:], criticalDeleteTarget)
}

func criticalFindDelete(args []string) bool {
	rootTarget, destructive := false, false
	for i, arg := range args {
		rootTarget, destructive = rootTarget || criticalDeleteTarget(arg), destructive || arg == "-delete"
		if oneOf(arg, "-exec", "-execdir") && i+1 < len(args) {
			end := i + 1
			for end < len(args) && args[end] != ";" && args[end] != "+" {
				end++
			}
			nested := unwrapCommandPrefix(args[i+1 : end])
			destructive = destructive || (len(nested) > 0 && oneOf(commandBase(nested[0]), "rm", "unlink", "rmdir", "shred"))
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
		if slices.ContainsFunc(words[1:], func(w string) bool {
			v := strings.TrimSpace(strings.ReplaceAll(w, "/", "\\"))
			return v == "~" || v == "~\\*" || oneOf(v, "$HOME", "$HOME\\*", "$env:USERPROFILE", "$env:USERPROFILE\\*") ||
				powerShellDriveRootPattern.MatchString(v) || criticalDeleteTarget(v)
		}) {
			return denyCrit("critical_powershell_root_delete", "Recursive deletion of drive root or home is blocked.")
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
	roots := []string{"~", "$HOME", "${HOME}"}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		roots = append(roots, path.Clean(strings.ReplaceAll(home, "\\", "/")))
	}
	return slices.ContainsFunc(roots, func(s string) bool { return cleaned == s || cleaned == s+"/*" || cleaned == s+"/**" })
}

func isRawDevice(v string) bool {
	v = cleanSlashPath(v)
	return v == "/proc/sysrq-trigger" || rawDevicePathPattern.MatchString(v)
}
