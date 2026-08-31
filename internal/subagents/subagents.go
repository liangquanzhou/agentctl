package subagents

import (
	"agentctl/internal/tx"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var agentMarkers = []string{"AGENT.md", "agent.md"}

func fileHash(path string) (string, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	hash := sha256.Sum256(content)
	return fmt.Sprintf("sha256:%x", hash), nil
}

func getTargetExt(agentName string) string {
	canonical := canonicalAgentName(agentName)
	if canonical == "codex" || canonical == "smartwork" {
		return ".toml"
	}
	return ".md"
}

func SubagentsList(sourceDir string) map[string]any {
	res := map[string]any{
		"subagents": []string{},
		"errors":    []string{},
	}

	sourceDir = tx.ExpandUser(sourceDir)
	entries, err := os.ReadDir(sourceDir)
	if err != nil {
		res["errors"] = []string{fmt.Sprintf("read source dir: %v", err)}
		return res
	}

	var subagents []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".md") {
			isMarker := false
			for _, m := range agentMarkers {
				if entry.Name() == m {
					isMarker = true
					break
				}
			}
			if !isMarker {
				subagents = append(subagents, strings.TrimSuffix(entry.Name(), ".md"))
			}
		}
	}
	res["subagents"] = subagents
	return res
}

func SubagentsStatus(sourceDir string, targets map[string]string, cfg ...*SubagentsConfig) map[string]any {
	var config *SubagentsConfig
	if len(cfg) > 0 && cfg[0] != nil {
		config = cfg[0]
	}

	listData := SubagentsList(sourceDir)
	allSubagents, _ := listData["subagents"].([]string)

	statusByTarget := make(map[string]any)
	unsyncedTotal := 0

	for agentName, targetDir := range targets {
		agentSubagents := allSubagents
		if config != nil {
			agentSubagents = config.FilteredSubagents(agentName, allSubagents)
		}

		targetDir = tx.ExpandUser(targetDir)
		targetInfo := map[string]any{
			"expected_count": len(agentSubagents),
			"unsynced":       []string{},
		}

		var unsynced []string
		ext := getTargetExt(agentName)
		for _, sa := range agentSubagents {
			targetPath := filepath.Join(targetDir, sa+ext)
			if _, err := os.Stat(targetPath); os.IsNotExist(err) {
				unsynced = append(unsynced, sa+" (missing)")
			}
		}
		targetInfo["unsynced"] = unsynced
		targetInfo["unsynced_count"] = len(unsynced)
		unsyncedTotal += len(unsynced)
		statusByTarget[agentName] = targetInfo
	}

	return map[string]any{
		"targets":        statusByTarget,
		"unsynced_total": unsyncedTotal,
	}
}

func SubagentsSync(sourceDir string, targets map[string]string, stateDir string, dryRun bool, cfg *SubagentsConfig) map[string]any {
	res := map[string]any{
		"actions": []string{},
		"errors":  []string{},
	}
	var actions []string
	var errs []string

	stateSubDir := filepath.Join(stateDir, "subagents")
	if !dryRun {
		if err := os.MkdirAll(stateSubDir, 0755); err != nil {
			res["errors"] = []string{fmt.Sprintf("mkdir state: %v", err)}
			return res
		}
		lock, err := tx.AcquireLock(filepath.Join(stateSubDir, ".lock"), 30)
		if err != nil {
			res["errors"] = []string{fmt.Sprintf("acquire lock: %v", err)}
			return res
		}
		defer tx.ReleaseLock(lock)
	}

	stateFile := filepath.Join(stateSubDir, "managed.json")
	state := make(map[string]map[string]map[string]string)
	if !dryRun {
		if data, err := os.ReadFile(stateFile); err == nil {
			_ = json.Unmarshal(data, &state)
		}
	}

	listData := SubagentsList(sourceDir)
	allSubagents, _ := listData["subagents"].([]string)
	sourceDir = tx.ExpandUser(sourceDir)

	for agentName, targetDir := range targets {
		agentSubagents := allSubagents
		if cfg != nil {
			agentSubagents = cfg.FilteredSubagents(agentName, allSubagents)
		}

		if state[agentName] == nil {
			state[agentName] = make(map[string]map[string]string)
		}

		targetDir = tx.ExpandUser(targetDir)
		if !dryRun {
			if err := os.MkdirAll(targetDir, 0755); err != nil {
				errs = append(errs, fmt.Sprintf("%s: create target dir %v", agentName, err))
				continue
			}
		}

		active := make(map[string]bool)
		ext := getTargetExt(agentName)

		for _, sa := range agentSubagents {
			active[sa] = true
			sourcePath := filepath.Join(sourceDir, sa+".md")
			h, err := fileHash(sourcePath)
			if err != nil {
				errs = append(errs, fmt.Sprintf("%s: read source %s: %v", agentName, sa, err))
				continue
			}

			lastState, ok := state[agentName][sa]
			targetPath := filepath.Join(targetDir, sa+ext)
			targetMissing := false
			if _, err := os.Stat(targetPath); os.IsNotExist(err) {
				targetMissing = true
			}

			if !ok || lastState["source_hash"] != h || targetMissing {
				if dryRun {
					actions = append(actions, fmt.Sprintf("would sync %s to %s", sa, agentName))
				} else {
					content, err := os.ReadFile(sourcePath)
					if err != nil {
						errs = append(errs, fmt.Sprintf("%s: read source %s: %v", agentName, sa, err))
						continue
					}

					converted, tgtExt, err := ConvertForAgent(content, agentName, cfg)
					if err != nil {
						errs = append(errs, fmt.Sprintf("%s: convert %s: %v", agentName, sa, err))
						continue
					}

					actualTargetPath := filepath.Join(targetDir, sa+tgtExt)
					if err := tx.WriteTextAtomic(actualTargetPath, string(converted)); err != nil {
						errs = append(errs, fmt.Sprintf("%s: write %s: %v", agentName, sa, err))
						continue
					}
					state[agentName][sa] = map[string]string{
						"source_hash": h,
						"synced_at":   time.Now().Format(time.RFC3339),
					}
					actions = append(actions, fmt.Sprintf("synced %s to %s", sa, agentName))
				}
			}
		}

		for sa := range state[agentName] {
			if !active[sa] {
				targetPath := filepath.Join(targetDir, sa+ext)
				if dryRun {
					actions = append(actions, fmt.Sprintf("would remove %s from %s", sa, agentName))
				} else {
					os.Remove(targetPath)
					delete(state[agentName], sa)
					actions = append(actions, fmt.Sprintf("removed %s from %s", sa, agentName))
				}
			}
		}
	}

	if !dryRun {
		if data, err := json.MarshalIndent(state, "", "  "); err == nil {
			if err := tx.WriteTextAtomic(stateFile, string(data)+"\n"); err != nil {
				errs = append(errs, fmt.Sprintf("write state: %v", err))
			}
		}
	}

	res["actions"] = actions
	res["errors"] = errs
	return res
}
