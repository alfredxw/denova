package session

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	agentattachment "denova/internal/agents/attachment"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/localfs"
	"denova/internal/portablepath"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

type branchAssetCopier struct {
	stateRoot              string
	sessionsDir            string
	sourceScope            agentattachment.Scope
	targetScope            agentattachment.Scope
	sourceAttachmentPrefix string
	sourceArtifactPrefix   string
	targetArtifactPrefix   string
	targetArtifactDir      string
	copiedAttachments      map[string]string
	copiedArtifacts        map[string]string
	createdArtifactDir     bool
}

func newBranchAssetCopier(sourceID, sourceFilePath, targetID, targetFilePath string) *branchAssetCopier {
	sessionsDir := filepath.Dir(sourceFilePath)
	stateRoot := filepath.Dir(sessionsDir)
	sourceScope := agentattachment.SessionScope(sourceID)
	targetScope := agentattachment.SessionScope(targetID)
	return &branchAssetCopier{
		stateRoot:              stateRoot,
		sessionsDir:            sessionsDir,
		sourceScope:            sourceScope,
		targetScope:            targetScope,
		sourceAttachmentPrefix: agentattachment.ScopePrefix(sourceScope),
		sourceArtifactPrefix:   filepath.Base(sourceFilePath) + sessionToolArtifactDirectorySuffix + "/",
		targetArtifactPrefix:   filepath.Base(targetFilePath) + sessionToolArtifactDirectorySuffix + "/",
		targetArtifactDir:      sessionToolArtifactDirectory(targetFilePath),
		copiedAttachments:      make(map[string]string),
		copiedArtifacts:        make(map[string]string),
	}
}

func (c *branchAssetCopier) copyAttachmentPath(relPath string) (string, error) {
	relPath = strings.TrimSpace(relPath)
	if mapped, ok := c.copiedAttachments[relPath]; ok {
		return mapped, nil
	}
	nextPath, err := agentattachment.CopyToScope(c.stateRoot, c.sourceScope, c.targetScope, relPath)
	if err != nil {
		return "", err
	}
	c.copiedAttachments[relPath] = nextPath
	return nextPath, nil
}

func (c *branchAssetCopier) copyArtifactPath(relPath string) (string, error) {
	relPath = strings.TrimSpace(relPath)
	if mapped, ok := c.copiedArtifacts[relPath]; ok {
		return mapped, nil
	}
	if err := portablepath.Validate(relPath); err != nil {
		return "", fmt.Errorf("invalid tool artifact path %q: %w", relPath, err)
	}
	if !strings.HasPrefix(relPath, c.sourceArtifactPrefix) {
		return "", fmt.Errorf("tool artifact path %q is outside source session", relPath)
	}
	filename := strings.TrimPrefix(relPath, c.sourceArtifactPrefix)
	if filename == "" || strings.Contains(filename, "/") || filename == "." || filename == ".." {
		return "", fmt.Errorf("invalid tool artifact filename in %q", relPath)
	}
	sourceAbs := filepath.Join(c.sessionsDir, filepath.FromSlash(relPath))
	info, err := os.Lstat(sourceAbs)
	if err != nil {
		return "", fmt.Errorf("inspect source tool artifact %q: %w", relPath, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("source tool artifact %q is not a regular file", relPath)
	}
	data, err := os.ReadFile(sourceAbs)
	if err != nil {
		return "", fmt.Errorf("read source tool artifact %q: %w", relPath, err)
	}
	if err := os.MkdirAll(c.targetArtifactDir, 0o700); err != nil {
		return "", fmt.Errorf("create target tool artifact directory: %w", err)
	}
	c.createdArtifactDir = true
	targetRel := c.targetArtifactPrefix + filename
	targetAbs := filepath.Join(c.targetArtifactDir, filename)
	if err := writePrivateFile(targetAbs, data); err != nil {
		return "", fmt.Errorf("write target tool artifact %q: %w", targetRel, err)
	}
	c.copiedArtifacts[relPath] = targetRel
	return targetRel, nil
}

func (c *branchAssetCopier) rewriteAttachments(files []agentschema.Attachment) ([]agentschema.Attachment, map[string]string, error) {
	if len(files) == 0 {
		return nil, nil, nil
	}
	out := make([]agentschema.Attachment, len(files))
	var rewrittenArtifacts map[string]string
	for index, file := range files {
		file.RuntimePath = ""
		stored := strings.TrimSpace(file.Path)
		switch {
		case strings.HasPrefix(stored, c.sourceAttachmentPrefix):
			nextPath, err := c.copyAttachmentPath(stored)
			if err != nil {
				return nil, nil, err
			}
			file.Path = nextPath
		case strings.HasPrefix(stored, c.sourceArtifactPrefix):
			nextPath, err := c.copyArtifactPath(stored)
			if err != nil {
				return nil, nil, err
			}
			if rewrittenArtifacts == nil {
				rewrittenArtifacts = make(map[string]string)
			}
			rewrittenArtifacts[stored] = nextPath
			file.Path = nextPath
		}
		out[index] = file
	}
	return out, rewrittenArtifacts, nil
}

func (c *branchAssetCopier) rewriteMessage(msg *agentschema.Message) error {
	if msg == nil {
		return nil
	}
	rewrittenPaths := make(map[string]string)
	if len(msg.Attachments) > 0 {
		attachments, artifactMap, err := c.rewriteAttachments(msg.Attachments)
		if err != nil {
			return err
		}
		msg.Attachments = attachments
		for oldPath, newPath := range artifactMap {
			rewrittenPaths[oldPath] = newPath
		}
	}
	if msg.ToolResult != nil {
		for index := range msg.ToolResult.Artifacts {
			stored := strings.TrimSpace(msg.ToolResult.Artifacts[index].ReadablePath)
			if !strings.HasPrefix(stored, c.sourceArtifactPrefix) {
				continue
			}
			nextPath, err := c.copyArtifactPath(stored)
			if err != nil {
				return err
			}
			rewrittenPaths[stored] = nextPath
			msg.ToolResult.Artifacts[index].ReadablePath = nextPath
		}
		if hints := msg.ToolResult.ContextHints; hints != nil {
			recoveryPath := strings.TrimSpace(hints.Recovery.ArtifactPath)
			if strings.HasPrefix(recoveryPath, c.sourceArtifactPrefix) {
				nextPath, err := c.copyArtifactPath(recoveryPath)
				if err != nil {
					return err
				}
				rewrittenPaths[recoveryPath] = nextPath
			}
		}
	}
	if len(rewrittenPaths) > 0 {
		msg.Content = replacePathMap(msg.Content, rewrittenPaths)
		if msg.ToolResult != nil {
			if hints := msg.ToolResult.ContextHints; hints != nil {
				hints.Recovery.ArtifactPath = replacePathMap(hints.Recovery.ArtifactPath, rewrittenPaths)
			}
			if receipt := msg.ToolResult.ProtectedReceipt; receipt != nil {
				receipt.Outcome = replacePathMap(receipt.Outcome, rewrittenPaths)
			}
		}
	}
	return nil
}

func (c *branchAssetCopier) rewriteExternalRecord(ext *externaljournal.Record) error {
	if ext == nil || ext.Kind != externaljournal.ToolFinished {
		return nil
	}
	var finished externaljournal.FinishedTool
	if err := json.Unmarshal(ext.Data, &finished); err != nil {
		return err
	}
	if finished.Receipt == nil {
		return nil
	}
	rewrittenPaths := make(map[string]string)
	if len(finished.Receipt.Attachments) > 0 {
		attachments, artifactMap, err := c.rewriteAttachments(finished.Receipt.Attachments)
		if err != nil {
			return err
		}
		finished.Receipt.Attachments = attachments
		for oldPath, newPath := range artifactMap {
			rewrittenPaths[oldPath] = newPath
		}
	}
	for index := range finished.Receipt.Artifacts {
		stored := strings.TrimSpace(finished.Receipt.Artifacts[index].ReadablePath)
		if !strings.HasPrefix(stored, c.sourceArtifactPrefix) {
			continue
		}
		nextPath, err := c.copyArtifactPath(stored)
		if err != nil {
			return err
		}
		rewrittenPaths[stored] = nextPath
		finished.Receipt.Artifacts[index].ReadablePath = nextPath
	}
	if len(rewrittenPaths) == 0 && len(finished.Receipt.Attachments) == 0 {
		return nil
	}
	if len(rewrittenPaths) > 0 {
		finished.Result = replacePathMap(finished.Result, rewrittenPaths)
		if len(finished.Receipt.Details) > 0 {
			finished.Receipt.Details = replacePathMapBytes(finished.Receipt.Details, rewrittenPaths)
		}
	}
	body, err := json.Marshal(finished)
	if err != nil {
		return err
	}
	ext.Data = body
	return nil
}

func (c *branchAssetCopier) syncTargetDirs() error {
	if c.createdArtifactDir {
		if err := localfs.SyncDirectory(c.targetArtifactDir); err != nil {
			return err
		}
	}
	return nil
}

func rewriteBranchAssets(items []branchItem, copier *branchAssetCopier) error {
	// First pass: copy every canonical attachment and tool artifact referenced by
	// canonical messages and external tool completions.
	for index := range items {
		item := &items[index]
		if item.dropped {
			continue
		}
		switch item.kind {
		case branchRecordMessage, branchRecordContextMessage:
			if err := copier.rewriteMessage(&item.message.Message); err != nil {
				return err
			}
		case branchRecordContextBatch:
			for msgIndex := range item.contextBatch.Messages {
				if err := copier.rewriteMessage(&item.contextBatch.Messages[msgIndex]); err != nil {
					return err
				}
			}
		case branchRecordExternal:
			if err := copier.rewriteExternalRecord(item.external); err != nil {
				return err
			}
		}
	}

	// Second pass: rewrite any copied artifact paths appearing inside display
	// cards (display events can precede their canonical tool result batch).
	if len(copier.copiedArtifacts) == 0 {
		return nil
	}
	for index := range items {
		item := &items[index]
		if item.dropped {
			continue
		}
		switch item.kind {
		case branchRecordDisplay:
			if item.display == nil {
				continue
			}
			item.display.Content = replacePathMap(item.display.Content, copier.copiedArtifacts)
			item.display.Result = replacePathMap(item.display.Result, copier.copiedArtifacts)
		case branchRecordDisplayPatch:
			if item.displayPatch == nil {
				continue
			}
			if item.displayPatch.Result != nil {
				updated := replacePathMap(*item.displayPatch.Result, copier.copiedArtifacts)
				item.displayPatch.Result = &updated
			}
			if item.displayPatch.ContentAppend != "" {
				item.displayPatch.ContentAppend = replacePathMap(item.displayPatch.ContentAppend, copier.copiedArtifacts)
			}
		}
	}
	return nil
}

func writePrivateFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".artifact-branch-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

func replacePathMap(value string, replacements map[string]string) string {
	for oldPath, newPath := range replacements {
		value = strings.ReplaceAll(value, oldPath, newPath)
	}
	return value
}

func replacePathMapBytes(value []byte, replacements map[string]string) []byte {
	for oldPath, newPath := range replacements {
		value = bytes.ReplaceAll(value, []byte(oldPath), []byte(newPath))
	}
	return value
}
