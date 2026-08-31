package subagents

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

type SubagentsConfig struct {
	AgentFilter map[string][]string          `json:"agent_filter"`
	ModelMap    map[string]map[string]string `json:"model_map"`
}

func canonicalAgentName(name string) string {
	lower := strings.ToLower(name)
	switch lower {
	case "claude":
		return "claude-code"
	case "gemini":
		return "antigravity"
	default:
		return lower
	}
}

func LoadSubagentsConfig(configDir string) *SubagentsConfig {
	cfgFile := filepath.Join(configDir, "subagents", "config.json")
	cfg := &SubagentsConfig{
		AgentFilter: make(map[string][]string),
		ModelMap:    make(map[string]map[string]string),
	}
	data, err := os.ReadFile(cfgFile)
	if err != nil {
		return cfg
	}
	_ = json.Unmarshal(data, cfg)
	return cfg
}

func (c *SubagentsConfig) FilteredSubagents(agentName string, allSubagents []string) []string {
	if c == nil || c.AgentFilter == nil {
		return allSubagents
	}
	canonical := canonicalAgentName(agentName)
	filter, ok := c.AgentFilter[canonical]
	if !ok {
		filter, ok = c.AgentFilter[agentName]
	}
	if !ok || len(filter) == 0 {
		return allSubagents
	}
	for _, f := range filter {
		if f == "*" {
			return allSubagents
		}
	}
	allowed := make(map[string]bool)
	for _, f := range filter {
		allowed[f] = true
	}
	var res []string
	for _, sub := range allSubagents {
		if allowed[sub] {
			res = append(res, sub)
		}
	}
	return res
}

func (c *SubagentsConfig) ResolveModel(modelTier, agentName string) string {
	if c == nil || c.ModelMap == nil {
		return modelTier
	}
	tierMap, ok := c.ModelMap[modelTier]
	if !ok {
		return modelTier
	}
	canonical := canonicalAgentName(agentName)
	if model, ok := tierMap[canonical]; ok && model != "" {
		return model
	}
	if model, ok := tierMap[agentName]; ok && model != "" {
		return model
	}
	return modelTier
}
