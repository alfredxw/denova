package project

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"denova/internal/portablepath"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

const (
	agentsStoreDirName         = "Agents"
	defaultStoreDirName        = "Project"
	maxStoreDirectoryNameBytes = 128
)

func (registry *Registry) assignReadableStoreDirNames(data *registryData) error {
	for index := range data.Projects {
		data.Projects[index].StoreDirName = ""
	}
	used, err := registry.usedStoreDirNames(nil)
	if err != nil {
		return err
	}
	for index := range data.Projects {
		record := &data.Projects[index]
		if record.Type == TypeAgents || record.ID == AgentsProjectID {
			record.StoreDirName = agentsStoreDirName
			continue
		}
		record.StoreDirName = availableStoreDirName(record.Name, used)
		used[storeDirNameKey(record.StoreDirName)] = true
	}
	return validateStoreDirNames(data.Projects)
}

func (registry *Registry) nextStoreDirName(name string, projects []Record) (string, error) {
	used, err := registry.usedStoreDirNames(projects)
	if err != nil {
		return "", err
	}
	return availableStoreDirName(name, used), nil
}

func (registry *Registry) usedStoreDirNames(projects []Record) (map[string]bool, error) {
	used := map[string]bool{storeDirNameKey(agentsStoreDirName): true}
	for _, record := range projects {
		if record.StoreDirName != "" {
			used[storeDirNameKey(record.StoreDirName)] = true
		}
	}
	if registry != nil && strings.TrimSpace(registry.denovaDir) != "" {
		entries, err := os.ReadDir(filepath.Join(registry.denovaDir, storeDirectoryName))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		for _, entry := range entries {
			used[storeDirNameKey(entry.Name())] = true
		}
	}
	return used, nil
}

func availableStoreDirName(name string, used map[string]bool) string {
	base := storeDirNameBase(name)
	if !used[storeDirNameKey(base)] {
		return base
	}
	for suffix := 2; ; suffix++ {
		tail := fmt.Sprintf("-%d", suffix)
		prefix := truncateStoreDirName(base, maxStoreDirectoryNameBytes-len(tail))
		candidate := strings.TrimRight(prefix, "-") + tail
		if !used[storeDirNameKey(candidate)] {
			return candidate
		}
	}
}

func storeDirNameBase(name string) string {
	name = norm.NFC.String(strings.TrimSpace(name))
	var builder strings.Builder
	pendingDash := false
	for _, char := range name {
		if unicode.IsLetter(char) || unicode.IsNumber(char) {
			if pendingDash && builder.Len() > 0 {
				builder.WriteByte('-')
			}
			builder.WriteRune(char)
			pendingDash = false
			continue
		}
		if builder.Len() > 0 {
			pendingDash = true
		}
	}
	result := truncateStoreDirName(strings.Trim(builder.String(), "-"), maxStoreDirectoryNameBytes)
	if result == "" {
		result = defaultStoreDirName
	}
	if portablepath.ValidateComponent(result) != nil {
		result = defaultStoreDirName + "-" + result
	}
	return result
}

func truncateStoreDirName(name string, maxBytes int) string {
	if len(name) <= maxBytes {
		return name
	}
	for len(name) > maxBytes {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	return strings.TrimRight(name, "-")
}

func storeDirNameKey(name string) string {
	return norm.NFC.String(cases.Fold().String(name))
}

func validateStoreDirName(name string) error {
	if name == "" || len(name) > maxStoreDirectoryNameBytes {
		return fmt.Errorf("invalid Project Store directory %q", name)
	}
	if isCanonicalASCIIStoreDirName(name) && portablepath.ValidateComponent(name) == nil {
		return nil
	}
	if storeDirNameBase(name) != name {
		return fmt.Errorf("invalid Project Store directory %q", name)
	}
	return nil
}

func isCanonicalASCIIStoreDirName(name string) bool {
	if name[0] == '-' || name[len(name)-1] == '-' {
		return false
	}
	prevDash := false
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			prevDash = false
			continue
		}
		if c == '-' && !prevDash {
			prevDash = true
			continue
		}
		return false
	}
	return true
}

func validateStoreDirNames(projects []Record) error {
	seen := make(map[string]string, len(projects))
	for _, record := range projects {
		if err := validateStoreDirName(record.StoreDirName); err != nil {
			return fmt.Errorf("project %s: %w", record.ID, err)
		}
		if record.Type == TypeAgents && record.StoreDirName != agentsStoreDirName {
			return fmt.Errorf("Agents project must use Store directory %q", agentsStoreDirName)
		}
		key := storeDirNameKey(record.StoreDirName)
		if existing := seen[key]; existing != "" {
			return fmt.Errorf(
				"projects %s and %s share Store directory %q",
				existing,
				record.ID,
				record.StoreDirName,
			)
		}
		seen[key] = record.ID
	}
	return nil
}
