package toolapproval

import (
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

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
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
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
