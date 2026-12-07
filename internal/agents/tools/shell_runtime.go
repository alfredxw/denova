package tools

import (
	"fmt"

	agenttools "github.com/alfredxw/denova/agent/tool/builtin"
)

// newAgentCommandRunner runs shell commands without holding the workspace write
// lock for the command's duration so editor saves never stall. Turn-level Git
// checkpoints capture net filesystem effects produced by shell commands.
func newAgentCommandRunner(
	workspace *agenttools.LocalWorkspace,
	shell agenttools.ShellKind,
	executable string,
	environment []string,
	_ string,
) (agenttools.CommandRunner, error) {
	if workspace == nil || workspace.Root() == "" {
		return nil, fmt.Errorf("shell workspace is required")
	}
	return agenttools.NewLocalCommandRunner(agenttools.CommandRunnerOptions{
		Workspace:       workspace,
		Shell:           shell,
		Executable:      executable,
		BaseEnvironment: append([]string(nil), environment...),
	})
}
