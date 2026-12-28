// Package attachment persists user-supplied chat files as immutable conversation-owned copies.
package attachment

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"denova/internal/portablepath"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

const (
	MaxFiles       = 10
	MaxFileBytes   = 20 * 1024 * 1024
	MaxTotalBytes  = 50 * 1024 * 1024
	maxFilenameLen = 240
)

var (
	ErrImageNotFound        = errors.New("attachment image not found")
	ErrImagePreviewDisabled = errors.New("attachment does not support image preview")
)

type Image struct {
	Data              []byte
	MediaType, SHA256 string
}

type Upload struct {
	Name      string `json:"name"`
	MediaType string `json:"media_type,omitempty"`
	DataURL   string `json:"data_url"`
}

type Descriptor struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	MediaType string `json:"media_type"`
	Size      int64  `json:"size"`
}

type Scope struct{ Kind, ID string }

func SessionScope(sessionID string) Scope { return Scope{Kind: "session", ID: sessionID} }
func StoryScope(storyID string) Scope     { return Scope{Kind: "story", ID: storyID} }
func ScopePrefix(scope Scope) string      { return "attachments/v1/" + scopeKey(scope) + "/" }

func Descriptors(files []agentschema.Attachment) []Descriptor {
	if len(files) == 0 {
		return nil
	}
	out := make([]Descriptor, len(files))
	for i, f := range files {
		out[i] = Descriptor{ID: f.ID, Name: f.Name, MediaType: f.MediaType, Size: f.Size}
	}
	return out
}

func ProjectFiles(stateRoot string, scope Scope, files []agentschema.Attachment) ([]agentschema.Attachment, error) {
	projected := append([]agentschema.Attachment(nil), files...)
	prefix := ScopePrefix(scope)
	for i := range projected {
		if err := portablepath.Validate(projected[i].Path); err != nil {
			return nil, err
		}
		if stateRoot == "" || !strings.HasPrefix(projected[i].Path, prefix) {
			return nil, fmt.Errorf("attachment %q is outside its conversation", projected[i].Name)
		}
		projected[i].RuntimePath = filepath.Join(stateRoot, filepath.FromSlash(projected[i].Path))
	}
	return projected, nil
}

func Materialize(stateRoot string, scope Scope, commandID string, uploads []Upload) ([]agentschema.Attachment, error) {
	stateRoot, scope.Kind, scope.ID, commandID = strings.TrimSpace(stateRoot), strings.TrimSpace(scope.Kind), strings.TrimSpace(scope.ID), strings.TrimSpace(commandID)
	if len(uploads) == 0 {
		return nil, nil
	}
	if stateRoot == "" || scope.Kind == "" || scope.ID == "" || commandID == "" {
		return nil, errors.New("attachment storage requires state root, scope, and command id")
	}
	if len(uploads) > MaxFiles {
		return nil, fmt.Errorf("too many attachments: %d > %d", len(uploads), MaxFiles)
	}
	type decodedUpload struct {
		att  agentschema.Attachment
		data []byte
	}
	decoded := make([]decodedUpload, 0, len(uploads))
	var total int64
	for i, u := range uploads {
		att, data, err := decodeUpload(u, commandID, i)
		if err != nil {
			return nil, fmt.Errorf("attachment %d: %w", i+1, err)
		}
		total += int64(len(data))
		if total > MaxTotalBytes {
			return nil, fmt.Errorf("attachments exceed total limit of %d bytes", MaxTotalBytes)
		}
		decoded = append(decoded, decodedUpload{att, data})
	}
	relDir := ScopePrefix(scope) + hashText(commandID)
	dir := filepath.Join(stateRoot, filepath.FromSlash(relDir))
	_, statErr := os.Stat(dir)
	dirCreated := errors.Is(statErr, os.ErrNotExist)
	if statErr != nil && !dirCreated {
		return nil, fmt.Errorf("inspect attachment directory: %w", statErr)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create attachment directory: %w", err)
	}
	var result []agentschema.Attachment
	if dirCreated {
		defer func() {
			if result == nil {
				_ = os.RemoveAll(dir)
			}
		}()
	}
	result = make([]agentschema.Attachment, 0, len(decoded))
	for _, u := range decoded {
		att := u.att
		att.Path = relDir + "/" + att.ID + safeExtension(att.Name)
		att.RuntimePath = filepath.Join(stateRoot, filepath.FromSlash(att.Path))
		if err := writeCopy(att.RuntimePath, u.data); err != nil {
			result = nil
			return nil, fmt.Errorf("persist attachment %q: %w", att.Name, err)
		}
		result = append(result, att)
	}
	return result, nil
}

func CopyToScope(stateRoot string, sourceScope, targetScope Scope, relPath string) (string, error) {
	stateRoot, relPath = strings.TrimSpace(stateRoot), strings.TrimSpace(relPath)
	if stateRoot == "" || strings.TrimSpace(sourceScope.Kind) == "" || strings.TrimSpace(sourceScope.ID) == "" ||
		strings.TrimSpace(targetScope.Kind) == "" || strings.TrimSpace(targetScope.ID) == "" {
		return "", errors.New("attachment copy requires state root, source scope, and target scope")
	}
	if err := portablepath.Validate(relPath); err != nil {
		return "", fmt.Errorf("invalid attachment path %q: %w", relPath, err)
	}
	srcPrefix := ScopePrefix(sourceScope)
	suffix, ok := strings.CutPrefix(relPath, srcPrefix)
	if !ok {
		return "", fmt.Errorf("attachment path %q is outside its source conversation", relPath)
	}
	if suffix == "" {
		return "", fmt.Errorf("attachment path %q has no file component", relPath)
	}
	srcAbs := filepath.Join(stateRoot, filepath.FromSlash(relPath))
	info, err := os.Lstat(srcAbs)
	if err != nil {
		return "", fmt.Errorf("inspect source attachment %q: %w", relPath, err)
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > MaxFileBytes {
		return "", fmt.Errorf("source attachment %q is invalid", relPath)
	}
	data, err := os.ReadFile(srcAbs)
	if err != nil {
		return "", fmt.Errorf("read source attachment %q: %w", relPath, err)
	}
	targetRel := ScopePrefix(targetScope) + suffix
	if err := portablepath.Validate(targetRel); err != nil {
		return "", fmt.Errorf("invalid target attachment path %q: %w", targetRel, err)
	}
	targetAbs := filepath.Join(stateRoot, filepath.FromSlash(targetRel))
	if err := os.MkdirAll(filepath.Dir(targetAbs), 0o700); err != nil {
		return "", fmt.Errorf("create target attachment directory: %w", err)
	}
	if err := writeCopy(targetAbs, data); err != nil {
		return "", fmt.Errorf("write target attachment %q: %w", targetRel, err)
	}
	return targetRel, nil
}

type cachedAttachmentMeta struct {
	path        string
	size        int64
	modTimeNano int64
	mediaType   string
	sha256      string
}

var (
	attachmentMetaMu    sync.RWMutex
	attachmentMetaCache = map[string]cachedAttachmentMeta{}
)

const maxCachedAttachmentMeta = 512

func attachmentCacheKey(stateRoot string, scope Scope, attachmentID string) string {
	return stateRoot + "\x00" + scope.Kind + "\x00" + scope.ID + "\x00" + attachmentID
}

func RemoveScope(stateRoot string, scope Scope) error {
	if strings.TrimSpace(stateRoot) == "" || strings.TrimSpace(scope.Kind) == "" || strings.TrimSpace(scope.ID) == "" {
		return nil
	}
	prefix := strings.TrimSpace(stateRoot) + "\x00" + strings.TrimSpace(scope.Kind) + "\x00" + strings.TrimSpace(scope.ID) + "\x00"
	attachmentMetaMu.Lock()
	for k := range attachmentMetaCache {
		if strings.HasPrefix(k, prefix) {
			delete(attachmentMetaCache, k)
		}
	}
	attachmentMetaMu.Unlock()
	return os.RemoveAll(filepath.Join(stateRoot, "attachments", "v1", scopeKey(scope)))
}

// ConditionalImage extends Image with ETag revalidation metadata.
type ConditionalImage struct {
	Image
	NotModified bool
}

// ReadImageConditional serves attachment images using cached file metadata so
// matching If-None-Match requests return 304 without reading file bytes or re-hashing.
func ReadImageConditional(stateRoot string, scope Scope, attachmentID, ifNoneMatch string) (ConditionalImage, error) {
	stateRoot, scope.Kind, scope.ID, attachmentID = strings.TrimSpace(stateRoot), strings.TrimSpace(scope.Kind), strings.TrimSpace(scope.ID), strings.TrimSpace(attachmentID)
	if stateRoot == "" || scope.ID == "" || (scope.Kind != "session" && scope.Kind != "story") || !validAttachmentID(attachmentID) {
		return ConditionalImage{}, ErrImageNotFound
	}
	cacheKey := attachmentCacheKey(stateRoot, scope, attachmentID)
	attachmentMetaMu.RLock()
	cached, ok := attachmentMetaCache[cacheKey]
	attachmentMetaMu.RUnlock()
	if ok {
		if info, err := os.Stat(cached.path); err == nil && info.Mode().IsRegular() && info.Size() == cached.size && info.ModTime().UnixNano() == cached.modTimeNano {
			if strings.TrimSpace(ifNoneMatch) != "" && strings.TrimSpace(ifNoneMatch) == `"`+cached.sha256+`"` {
				return ConditionalImage{Image: Image{MediaType: cached.mediaType, SHA256: cached.sha256}, NotModified: true}, nil
			}
			data, err := os.ReadFile(cached.path)
			if err != nil {
				return ConditionalImage{}, fmt.Errorf("read attachment image: %w", err)
			}
			return ConditionalImage{Image: Image{Data: data, MediaType: cached.mediaType, SHA256: cached.sha256}}, nil
		}
	}
	img, filePath, info, err := readImageFromDisk(stateRoot, scope, attachmentID)
	if err != nil {
		return ConditionalImage{}, err
	}
	attachmentMetaMu.Lock()
	if len(attachmentMetaCache) >= maxCachedAttachmentMeta {
		clear(attachmentMetaCache)
	}
	attachmentMetaCache[cacheKey] = cachedAttachmentMeta{
		path: filePath, size: info.Size(), modTimeNano: info.ModTime().UnixNano(),
		mediaType: img.MediaType, sha256: img.SHA256,
	}
	attachmentMetaMu.Unlock()
	if strings.TrimSpace(ifNoneMatch) != "" && strings.TrimSpace(ifNoneMatch) == `"`+img.SHA256+`"` {
		return ConditionalImage{Image: Image{MediaType: img.MediaType, SHA256: img.SHA256}, NotModified: true}, nil
	}
	return ConditionalImage{Image: img}, nil
}

func ReadImage(stateRoot string, scope Scope, attachmentID string) (Image, error) {
	res, err := ReadImageConditional(stateRoot, scope, attachmentID, "")
	if err != nil {
		return Image{}, err
	}
	return res.Image, nil
}

func readImageFromDisk(stateRoot string, scope Scope, attachmentID string) (Image, string, os.FileInfo, error) {
	scopeRoot := filepath.Join(stateRoot, "attachments", "v1", scopeKey(scope))
	cmdDirs, err := os.ReadDir(scopeRoot)
	if errors.Is(err, os.ErrNotExist) {
		return Image{}, "", nil, ErrImageNotFound
	}
	if err != nil {
		return Image{}, "", nil, fmt.Errorf("read attachment scope: %w", err)
	}
	for _, cmdDir := range cmdDirs {
		if !cmdDir.IsDir() || cmdDir.Type()&os.ModeSymlink != 0 {
			continue
		}
		cmdPath := filepath.Join(scopeRoot, cmdDir.Name())
		files, err := os.ReadDir(cmdPath)
		if err != nil {
			return Image{}, "", nil, fmt.Errorf("read attachment command directory: %w", err)
		}
		for _, f := range files {
			if f.IsDir() || f.Type()&os.ModeSymlink != 0 || strings.TrimSuffix(f.Name(), filepath.Ext(f.Name())) != attachmentID {
				continue
			}
			info, err := f.Info()
			if err != nil {
				return Image{}, "", nil, fmt.Errorf("inspect attachment image: %w", err)
			}
			if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > MaxFileBytes {
				return Image{}, "", nil, ErrImagePreviewDisabled
			}
			filePath := filepath.Join(cmdPath, f.Name())
			data, err := os.ReadFile(filePath)
			if err != nil {
				return Image{}, "", nil, fmt.Errorf("read attachment image: %w", err)
			}
			mediaType := http.DetectContentType(data)
			if !agentschema.IsNativeImageMediaType(mediaType) {
				return Image{}, "", nil, ErrImagePreviewDisabled
			}
			digest := sha256.Sum256(data)
			return Image{Data: data, MediaType: mediaType, SHA256: hex.EncodeToString(digest[:])}, filePath, info, nil
		}
	}
	return Image{}, "", nil, ErrImageNotFound
}

func decodeUpload(upload Upload, commandID string, index int) (agentschema.Attachment, []byte, error) {
	name := strings.TrimSpace(filepath.Base(strings.ReplaceAll(upload.Name, "\\", "/")))
	if name == "" || name == "." || name == ".." || len([]byte(name)) > maxFilenameLen {
		return agentschema.Attachment{}, nil, errors.New("invalid attachment filename")
	}
	header, encoded, ok := strings.Cut(strings.TrimSpace(upload.DataURL), ",")
	if !ok || !strings.HasPrefix(strings.ToLower(header), "data:") || !strings.HasSuffix(strings.ToLower(strings.TrimSpace(header)), ";base64") {
		return agentschema.Attachment{}, nil, errors.New("attachment data must be a base64 data URL")
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return agentschema.Attachment{}, nil, errors.New("invalid base64 attachment data")
	}
	if len(data) == 0 {
		return agentschema.Attachment{}, nil, errors.New("attachment is empty")
	}
	if len(data) > MaxFileBytes {
		return agentschema.Attachment{}, nil, fmt.Errorf("attachment exceeds limit of %d bytes", MaxFileBytes)
	}
	mediaType := strings.TrimSpace(upload.MediaType)
	if parsed, _, err := mime.ParseMediaType(strings.TrimSuffix(strings.TrimPrefix(header, "data:"), ";base64")); err == nil && parsed != "" {
		mediaType = parsed
	}
	detected := http.DetectContentType(data)
	if agentschema.IsNativeImageMediaType(mediaType) || mediaType == "" || mediaType == "application/octet-stream" {
		mediaType = detected
	}
	h := sha256.New()
	_, _ = h.Write([]byte(commandID))
	_, _ = h.Write([]byte{0, byte(index)})
	_, _ = h.Write([]byte(name))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(data)
	sum := sha256.Sum256(data)
	return agentschema.Attachment{
		ID: "att_" + hex.EncodeToString(h.Sum(nil))[:32], Name: name, MediaType: mediaType,
		Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:]),
	}, data, nil
}

func writeCopy(path string, data []byte) error {
	if _, err := os.Stat(path); err == nil {
		existing, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Equal(existing, data) {
			return errors.New("immutable attachment copy differs from the accepted upload")
		}
		return os.Chmod(path, 0o400)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".attachment-*")
	if err != nil {
		return err
	}
	tmpPath, closed := tmp.Name(), false
	defer func() {
		if !closed {
			_ = tmp.Close()
		}
		_ = os.Remove(tmpPath)
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Chmod(0o400); err != nil {
		return err
	}
	closed = true
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

func scopeKey(scope Scope) string { return scope.Kind + "_" + hashText(scope.ID) }

func hashText(value string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(value)))
	return hex.EncodeToString(sum[:])[:32]
}

func safeExtension(name string) string {
	ext := strings.ToLower(filepath.Ext(name))
	if len(ext) > 12 {
		return ""
	}
	for _, c := range ext {
		if c != '.' && !(c >= 'a' && c <= 'z') && !(c >= '0' && c <= '9') {
			return ""
		}
	}
	return ext
}

func validAttachmentID(id string) bool {
	if len(id) != len("att_")+32 || !strings.HasPrefix(id, "att_") {
		return false
	}
	for _, c := range id[len("att_"):] {
		if !(c >= '0' && c <= '9') && !(c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
