package subagents

import (
	"bufio"
	"bytes"
	"fmt"
	"strings"
)

func ParseSubagentMD(content []byte) (map[string]any, string, error) {
	frontmatter := make(map[string]any)
	body := ""

	scanner := bufio.NewScanner(bytes.NewReader(content))
	inFrontmatter := false
	frontmatterDone := false
	var bodyLines []string

	for scanner.Scan() {
		line := scanner.Text()
		if !frontmatterDone {
			if strings.TrimSpace(line) == "---" {
				if !inFrontmatter {
					inFrontmatter = true
					continue
				} else {
					frontmatterDone = true
					continue
				}
			}
			if inFrontmatter {
				parts := strings.SplitN(line, ":", 2)
				if len(parts) == 2 {
					key := strings.TrimSpace(parts[0])
					val := strings.TrimSpace(parts[1])
					if key == "tools" && strings.HasPrefix(val, "[") && strings.HasSuffix(val, "]") {
						val = strings.Trim(val, "[]")
						var toolList []string
						for _, t := range strings.Split(val, ",") {
							toolList = append(toolList, strings.TrimSpace(t))
						}
						frontmatter[key] = toolList
					} else {
						frontmatter[key] = val
					}
				}
				continue
			}
		}
		bodyLines = append(bodyLines, line)
	}
	if err := scanner.Err(); err != nil {
		return nil, "", err
	}
	body = strings.Join(bodyLines, "\n")
	return frontmatter, body, nil
}

func ConvertForAgent(sourceContent []byte, agentName string, cfg *SubagentsConfig) ([]byte, string, error) {
	fm, body, err := ParseSubagentMD(sourceContent)
	if err != nil {
		return nil, "", err
	}

	name, _ := fm["name"].(string)
	desc, _ := fm["description"].(string)
	modelTier, _ := fm["model_tier"].(string)
	resolvedModel := cfg.ResolveModel(modelTier, agentName)
	toolsRaw, _ := fm["tools"]
	reasoning, _ := fm["reasoning_effort"].(string)
	sandbox, _ := fm["sandbox"].(string)

	canonical := canonicalAgentName(agentName)

	switch canonical {
	case "codex", "smartwork":
		var buf bytes.Buffer
		buf.WriteString(fmt.Sprintf("name = \"%s\"\n", escapeTOMLString(name)))
		buf.WriteString(fmt.Sprintf("description = \"%s\"\n", escapeTOMLString(desc)))
		buf.WriteString(fmt.Sprintf("model = \"%s\"\n", escapeTOMLString(resolvedModel)))
		if reasoning != "" {
			buf.WriteString(fmt.Sprintf("model_reasoning_effort = \"%s\"\n", escapeTOMLString(reasoning)))
		}
		if sandbox != "" {
			buf.WriteString(fmt.Sprintf("sandbox_mode = \"%s\"\n", escapeTOMLString(sandbox)))
		}
		buf.WriteString("developer_instructions = \"\"\"\n")
		buf.WriteString(body)
		if !strings.HasSuffix(body, "\n") {
			buf.WriteString("\n")
		}
		buf.WriteString("\"\"\"\n")
		return buf.Bytes(), ".toml", nil

	case "claude-code":
		var buf bytes.Buffer
		buf.WriteString("---\n")
		buf.WriteString(fmt.Sprintf("name: %s\n", name))
		buf.WriteString(fmt.Sprintf("description: %s\n", desc))
		buf.WriteString(fmt.Sprintf("model: %s\n", resolvedModel))
		if reasoning != "" {
			buf.WriteString(fmt.Sprintf("effort: %s\n", reasoning))
		}
		if toolsList, ok := toolsRaw.([]string); ok && len(toolsList) > 0 {
			buf.WriteString("tools:\n")
			for _, t := range toolsList {
				buf.WriteString(fmt.Sprintf("  - %s\n", t))
			}
		}
		buf.WriteString("---\n")
		buf.WriteString(body)
		if !strings.HasSuffix(body, "\n") {
			buf.WriteString("\n")
		}
		return buf.Bytes(), ".md", nil

	case "antigravity":
		var buf bytes.Buffer
		buf.WriteString("---\n")
		buf.WriteString(fmt.Sprintf("name: %s\n", name))
		buf.WriteString(fmt.Sprintf("description: %s\n", desc))
		buf.WriteString(fmt.Sprintf("model: %s\n", resolvedModel))
		if reasoning != "" {
			buf.WriteString(fmt.Sprintf("effort: %s\n", reasoning))
		}
		buf.WriteString("subagent: true\n")
		buf.WriteString("---\n")
		buf.WriteString(body)
		if !strings.HasSuffix(body, "\n") {
			buf.WriteString("\n")
		}
		return buf.Bytes(), ".md", nil

	default:
		var buf bytes.Buffer
		buf.WriteString("---\n")
		buf.WriteString(fmt.Sprintf("name: %s\n", name))
		buf.WriteString(fmt.Sprintf("description: %s\n", desc))
		buf.WriteString(fmt.Sprintf("model: %s\n", resolvedModel))
		if reasoning != "" {
			buf.WriteString(fmt.Sprintf("effort: %s\n", reasoning))
		}
		buf.WriteString("---\n")
		buf.WriteString(body)
		if !strings.HasSuffix(body, "\n") {
			buf.WriteString("\n")
		}
		return buf.Bytes(), ".md", nil
	}
}

func escapeTOMLString(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "\"", "\\\"")
	s = strings.ReplaceAll(s, "\n", "\\n")
	return s
}
