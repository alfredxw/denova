package automation

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// AppendRun appends a run record to runs.jsonl, compacting the file when it
// grows beyond MaxPersistedRuns.
func (s *Store) AppendRun(taskID string, run RunRecord) error {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" || strings.TrimSpace(run.ID) == "" {
		return fmt.Errorf("task id and run id are required")
	}
	for _, loc := range s.locations {
		dir := loc.automationDir()
		unlock := storePathLocks.Lock(dir)
		if err := migrateDirV090Locked(dir, loc.ProjectID); err != nil {
			unlock()
			return err
		}
		tasks, err := readTasksFile(filepath.Join(dir, "tasks.json"))
		if err != nil {
			unlock()
			return err
		}
		matched := false
		for i := range tasks {
			if TaskMatchesID(projectTask(tasks[i], loc, nil), taskID) {
				run.TaskID = tasks[i].ID
				run.ProjectID = loc.ProjectID
				run.Workspace = ""
				matched = true
				break
			}
		}
		if !matched {
			unlock()
			continue
		}
		runsPath := filepath.Join(dir, "runs.jsonl")
		runs, err := readRunsJSONL(runsPath)
		if err != nil {
			unlock()
			return err
		}
		replaced := false
		for i := range runs {
			if runs[i].ID == run.ID {
				runs[i] = run
				replaced = true
				break
			}
		}
		if !replaced {
			runs = append(runs, run)
		}
		var writeErr error
		if !replaced && len(runs) <= MaxPersistedRuns {
			writeErr = appendRunLine(runsPath, run)
		} else {
			writeErr = writeRunsJSONL(runsPath, compactRuns(runs))
		}
		unlock()
		return writeErr
	}
	return fmt.Errorf("%w: %s", ErrTaskNotFound, taskID)
}

// FindRunByTurnID returns an existing run matching taskID and turnID if present.
func (s *Store) FindRunByTurnID(taskID, turnID string) (RunRecord, bool, error) {
	turnID = strings.TrimSpace(turnID)
	if turnID == "" {
		return RunRecord{}, false, nil
	}
	for _, loc := range s.locations {
		dir := loc.automationDir()
		unlock := storePathLocks.Lock(dir)
		if err := migrateDirV090Locked(dir, loc.ProjectID); err != nil {
			unlock()
			return RunRecord{}, false, err
		}
		runs, err := readRunsJSONL(filepath.Join(dir, "runs.jsonl"))
		unlock()
		if err != nil {
			return RunRecord{}, false, err
		}
		for i := len(runs) - 1; i >= 0; i-- {
			if runs[i].TurnID == turnID && (taskID == "" || runs[i].TaskID == taskID || CatalogTaskID(loc.ProjectID, runs[i].TaskID) == taskID) {
				return projectRun(runs[i], loc), true, nil
			}
		}
	}
	return RunRecord{}, false, nil
}

func runsByTaskID(runs []RunRecord) map[string][]RunRecord {
	grouped := make(map[string][]RunRecord)
	// Walk newest-first so RecentRuns[0] is always the latest run.
	for i := len(runs) - 1; i >= 0; i-- {
		run := runs[i]
		list := grouped[run.TaskID]
		if len(list) >= MaxRecentRuns {
			continue
		}
		grouped[run.TaskID] = append(list, run)
	}
	return grouped
}

func compactRuns(runs []RunRecord) []RunRecord {
	counts := make(map[string]int)
	kept := make([]RunRecord, 0, min(len(runs), MaxPersistedRuns))
	for i := len(runs) - 1; i >= 0; i-- {
		run := runs[i]
		if counts[run.TaskID] >= MaxRecentRuns {
			continue
		}
		counts[run.TaskID]++
		kept = append(kept, run)
	}
	for i, j := 0, len(kept)-1; i < j; i, j = i+1, j-1 {
		kept[i], kept[j] = kept[j], kept[i]
	}
	return kept
}

func readRunsJSONL(path string) ([]RunRecord, error) {
	file, err := os.Open(path)
	if os.IsNotExist(err) {
		return []RunRecord{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	runs := []RunRecord{}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var run RunRecord
		if err := json.Unmarshal([]byte(line), &run); err != nil {
			continue
		}
		runs = append(runs, run)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return runs, nil
}

func appendRunLine(path string, run RunRecord) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	run.Workspace = ""
	line, err := json.Marshal(run)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
