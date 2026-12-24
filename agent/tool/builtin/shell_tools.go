package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

type ShellKind string

const (
	ShellBash ShellKind = "bash"
	ShellPwsh ShellKind = "pwsh"
)

type ProcessStatus string

const (
	ProcessStatusSuccess   ProcessStatus = "success"
	ProcessStatusFailed    ProcessStatus = "failed"
	ProcessStatusCancelled ProcessStatus = "cancelled"
	ProcessStatusTimedOut  ProcessStatus = "timed_out"
)

type CommandRequest struct {
	Command        string
	Cwd            string
	Env            map[string]string
	PTY            bool
	TimeoutSeconds int
}

type CommandResult struct {
	Status          ProcessStatus
	Shell           ShellKind
	Engine          string
	Version         string
	ExitCode        int
	Output          string
	OutputBytes     int64
	OutputTruncated bool
	Artifact        *agentschema.ToolArtifactRef
	ArtifactError   string
	Cwd             string
	PTY             bool
	TimeoutSeconds  int
}

type CommandRunner interface {
	Identity() agentschema.CapabilityIdentity
	Run(context.Context, CommandRequest, func(string)) (CommandResult, error)
}

type CommandRunGuard func(context.Context, func() error) error

type CommandRunnerOptions struct {
	Workspace       *LocalWorkspace
	Shell           ShellKind
	Executable      string
	BaseEnvironment []string
	Guard           CommandRunGuard
}

type commandInput struct {
	Command        string            `json:"command" jsonschema:"maxLength=1048576" jsonschema_description:"Foreground command to execute using this tool's exact shell language, up to the command safety limit."`
	Description    string            `json:"description,omitempty" jsonschema:"maxLength=256" jsonschema_description:"Short user-facing description of what the command is intended to do, written in the user's language. Do not repeat the command."`
	Cwd            string            `json:"cwd,omitempty" jsonschema:"maxLength=4096" jsonschema_description:"Workspace-relative working directory; defaults to the workspace root."`
	Env            map[string]string `json:"env,omitempty" jsonschema_description:"Additional non-secret environment variables. Keys must be portable environment names."`
	PTY            bool              `json:"pty,omitempty" jsonschema_description:"Allocate a pseudo-terminal for commands that require terminal behavior."`
	TimeoutSeconds int               `json:"timeout_seconds,omitempty" jsonschema:"minimum=0" jsonschema_description:"Command deadline in seconds; zero or omitted means unlimited."`
}

func Bash(runner CommandRunner, options ...DefinitionOption) (agenttool.ToolDefinition, error) {
	return commandTool("bash", ShellBash, runner, options...)
}

func Pwsh(runner CommandRunner, options ...DefinitionOption) (agenttool.ToolDefinition, error) {
	return commandTool("pwsh", ShellPwsh, runner, options...)
}

func commandTool(name string, shell ShellKind, runner CommandRunner, options ...DefinitionOption) (agenttool.ToolDefinition, error) {
	if runner == nil {
		return agenttool.ToolDefinition{}, fmt.Errorf("%s CommandRunner is nil", name)
	}
	if err := validateAdapterIdentity(name+" CommandRunner", runner.Identity()); err != nil {
		return agenttool.ToolDefinition{}, err
	}
	desc := "Execute one foreground " + string(shell) + " command from a workspace directory. stdout and stderr are streamed in arrival order. Optional env, timeout, and PTY are explicit; background jobs are unsupported."
	descriptor := shellDescriptor(options...)
	tool, err := agenttool.InferTool(name, desc, func(ctx context.Context, input commandInput) (agentschema.ToolResult, error) {
		if strings.TrimSpace(input.Command) == "" {
			return agentschema.ToolResult{}, errors.New("command is required")
		}
		if len(input.Command) > maxCommandBytes {
			return agentschema.ToolResult{}, fmt.Errorf("command exceeds the %d-byte limit", maxCommandBytes)
		}
		result, err := runner.Run(ctx, CommandRequest{
			Command: input.Command, Cwd: input.Cwd, Env: input.Env, PTY: input.PTY, TimeoutSeconds: input.TimeoutSeconds,
		}, func(delta string) { agenttool.EmitToolProgress(ctx, delta) })
		if err != nil {
			return agentschema.ToolResult{}, err
		}
		if result.Shell == "" {
			result.Shell = shell
		} else if result.Shell != shell {
			return agentschema.ToolResult{}, fmt.Errorf("%s runner reported incompatible shell %q", name, result.Shell)
		}
		return commandToolResult(result, descriptor.MaxResultBytes)
	})
	return agenttool.ToolDefinition{
		Tool: tool, Descriptor: descriptor, ImplementationIdentity: toolsetIdentity("tools.process."+name, runner.Identity()),
	}, err
}

type processArtifactRef struct {
	Purpose         agentschema.ToolArtifactPurpose `json:"purpose"`
	ReadablePath    string                          `json:"readable_path"`
	ContentType     string                          `json:"content_type"`
	EstimatedBytes  int64                           `json:"estimated_bytes"`
	EstimatedTokens int                             `json:"estimated_tokens"`
	Complete        bool                            `json:"complete"`
}

type processEnvelope struct {
	Schema          string              `json:"schema"`
	Status          ProcessStatus       `json:"status"`
	Shell           ShellKind           `json:"shell"`
	Engine          string              `json:"engine"`
	Version         string              `json:"version,omitempty"`
	ExitCode        int                 `json:"exit_code"`
	Cwd             string              `json:"cwd"`
	PTY             bool                `json:"pty"`
	TimeoutSeconds  int                 `json:"timeout_seconds"`
	OutputTruncated bool                `json:"output_truncated"`
	OutputBytes     int64               `json:"output_bytes"`
	Artifact        *processArtifactRef `json:"artifact,omitempty"`
	ArtifactError   string              `json:"artifact_error,omitempty"`
	Recovery        resultRecovery      `json:"recovery"`
}

func commandToolResult(result CommandResult, maxResultBytes int) (agentschema.ToolResult, error) {
	if result.Status == "" {
		if result.ExitCode == 0 {
			result.Status = ProcessStatusSuccess
		} else {
			result.Status = ProcessStatusFailed
		}
	}
	var recovery resultRecovery
	switch result.Status {
	case ProcessStatusSuccess, ProcessStatusCancelled:
	case ProcessStatusFailed:
		recovery = resultRecovery{Retryable: true, Suggestion: "Inspect the merged output and correct the command."}
	case ProcessStatusTimedOut:
		recovery = resultRecovery{Retryable: true, Suggestion: "Narrow the command or explicitly increase timeout_seconds."}
	default:
		return agentschema.ToolResult{}, fmt.Errorf("process returned unsupported status %q", result.Status)
	}
	artifactFailure, err := commandArtifactFailure(result.ArtifactError)
	if err != nil {
		return agentschema.ToolResult{}, err
	}
	var artifactRef *processArtifactRef
	if a := result.Artifact; a != nil {
		path, ct := strings.TrimSpace(a.ReadablePath), strings.TrimSpace(a.ContentType)
		if !a.Complete || a.Purpose != agentschema.ToolArtifactPurposeCompleteToolOutput || path == "" || ct == "" {
			result.Artifact = nil
			artifactFailure = agentschema.ToolArtifactFailureCommit
		} else if artifactFailure != "" {
			return agentschema.ToolResult{}, errors.New("process returned both a complete artifact and an artifact failure")
		} else {
			artifactRef = &processArtifactRef{a.Purpose, path, ct, a.EstimatedBytes, a.EstimatedTokens, a.Complete}
		}
	}
	meta := processEnvelope{
		Schema: "process.result.v1", Status: result.Status, Shell: result.Shell, Engine: result.Engine,
		Version: result.Version, ExitCode: result.ExitCode, Cwd: result.Cwd, PTY: result.PTY,
		TimeoutSeconds: result.TimeoutSeconds, OutputTruncated: result.OutputTruncated,
		OutputBytes: result.OutputBytes, Artifact: artifactRef, ArtifactError: artifactFailure, Recovery: recovery,
	}
	output := result.Output
	if output == "" && result.Status == ProcessStatusSuccess {
		output = "[Command executed successfully with no output]"
	}
	var encoded []byte
	var projected string
	for pass := 0; pass < 2; pass++ {
		if meta.OutputTruncated && meta.Artifact == nil && meta.ArtifactError == "" {
			meta.ArtifactError = agentschema.ToolArtifactFailureStoreUnavailable
		}
		if encoded, err = json.Marshal(meta); err != nil {
			return agentschema.ToolResult{}, fmt.Errorf("serialize process result: %w", err)
		}
		if len(encoded) > maxResultBytes {
			return agentschema.ToolResult{}, fmt.Errorf("process result metadata exceeds the %d-byte result limit", maxResultBytes)
		}
		avail := maxResultBytes - len(encoded)
		if output != "" && avail > 0 {
			avail--
		}
		var truncated bool
		projected, truncated = truncateUTF8WithMarker(output, "\n"+processTruncatedMarker, max(0, avail))
		if !truncated || (meta.OutputTruncated && (meta.Artifact != nil || meta.ArtifactError != "")) {
			break
		}
		meta.OutputTruncated = true
	}
	content := string(encoded)
	if projected != "" {
		content += "\n" + projected
	}
	origBytes := processOriginalResultBytes(len(encoded), output, meta.OutputBytes)
	var persistence *agentschema.ToolArtifactPersistence
	if meta.Artifact != nil {
		persistence = &agentschema.ToolArtifactPersistence{Attempted: true, Complete: true}
	} else if meta.ArtifactError != "" {
		persistence = &agentschema.ToolArtifactPersistence{Attempted: true, FailureReason: meta.ArtifactError}
	}
	toolResult := agentschema.ToolResult{
		ModelContent: content, DisplayContent: content, Details: encoded, Status: agentschema.ToolResultSuccess,
		Metadata: agentschema.ToolResultMetadata{
			OriginalModelBytes: origBytes, OriginalDisplayBytes: origBytes,
			ModelTruncated: meta.OutputTruncated, DisplayTruncated: meta.OutputTruncated, ArtifactPersistence: persistence,
		},
	}
	if result.Artifact != nil {
		toolResult.Artifacts = []agentschema.ToolArtifactRef{*result.Artifact}
	}
	return toolResult, nil
}

func commandArtifactFailure(value string) (string, error) {
	switch value {
	case "", agentschema.ToolArtifactFailureStoreUnavailable, agentschema.ToolArtifactFailureBegin,
		agentschema.ToolArtifactFailureWrite, agentschema.ToolArtifactFailureCommit:
		return value, nil
	default:
		return "", errors.New("process returned an unsafe artifact failure classification")
	}
}

func processOriginalResultBytes(envelopeBytes int, output string, outputBytes int64) int {
	full := max(outputBytes, int64(len(output)))
	maxInt := int64(^uint(0) >> 1)
	overhead := int64(envelopeBytes)
	if full > 0 {
		overhead++
	}
	if full > maxInt-overhead {
		return int(maxInt)
	}
	return int(full + overhead)
}

func shellEngine(shell ShellKind, executable string) string {
	if base := strings.ToLower(filepath.Base(executable)); shell == ShellPwsh && (base == "powershell" || base == "powershell.exe") {
		return "windows_powershell"
	}
	return string(shell)
}

func shellCommand(shell ShellKind, executable, command string) (string, []string) {
	if shell == ShellPwsh {
		if shellEngine(shell, executable) == "windows_powershell" {
			return executable, []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", command}
		}
		return executable, []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-Command", command}
	}
	return executable, []string{"-c", command}
}
