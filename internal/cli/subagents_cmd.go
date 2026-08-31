package cli

import (
	"fmt"
	"os"
	"strings"

	"agentctl/internal/agents"
	"agentctl/internal/subagents"

	"github.com/spf13/cobra"
)

func newSubagentsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "subagents",
		Short: "Subagents sync commands",
	}
	cmd.AddCommand(newSubagentsListCmd())
	cmd.AddCommand(newSubagentsStatusCmd())
	cmd.AddCommand(newSubagentsSyncCmd())
	cmd.AddCommand(newSubagentsApplyCmd())
	return cmd
}

func newSubagentsListCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List source subagents",
		RunE: func(cmd *cobra.Command, args []string) error {
			sourceDir := getSubagentsSource(cmd)
			data := subagents.SubagentsList(sourceDir)

			if names, ok := data["subagents"].([]string); ok {
				headers := []string{"Source", "Count"}
				rows := [][]string{{sourceDir, fmt.Sprintf("%v", len(names))}}
				PrintTable("Subagents Source", headers, rows)

				for _, name := range names {
					fmt.Println("- " + name)
				}
			}
			return nil
		},
	}
	addSubagentsFlags(cmd)
	return cmd
}

func newSubagentsStatusCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Check sync status",
		RunE: func(cmd *cobra.Command, args []string) error {
			sourceDir := getSubagentsSource(cmd)
			targets := getSubagentsTargets(cmd)
			output, _ := cmd.Flags().GetString("output")
			targetFilter, _ := cmd.Flags().GetString("target")

			if targetFilter != "" {
				targets = filterSubagentsTargets(targets, targetFilter)
			}

			configDir := DefaultConfigDir()
			subagentsCfg := subagents.LoadSubagentsConfig(configDir)
			data := subagents.SubagentsStatus(sourceDir, targets, subagentsCfg)

			if output == "json" {
				PrintJSON(data)
			} else {
				headers := []string{"Target", "Expected", "Unsynced"}
				var rows [][]string
				if targetMap, ok := data["targets"].(map[string]any); ok {
					for agentName, infoAny := range targetMap {
						if info, ok := infoAny.(map[string]any); ok {
							rows = append(rows, []string{
								agentName,
								fmt.Sprintf("%v", info["expected_count"]),
								fmt.Sprintf("%v", info["unsynced_count"]),
							})
						}
					}
				}
				PrintTable("Subagents Status", headers, rows)
				fmt.Printf("unsynced_total=%v\n", data["unsynced_total"])
			}

			if total, ok := data["unsynced_total"].(int); ok && total > 0 {
				os.Exit(1)
			}
			return nil
		},
	}
	cmd.Flags().String("output", "text", "Output format: text|json")
	cmd.Flags().String("target", "", "Filter to specific target")
	addSubagentsFlags(cmd)
	return cmd
}

func newSubagentsSyncCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Sync subagents to targets",
		RunE:  runSubagentsSync,
	}
	cmd.Flags().Bool("dry-run", false, "Dry run mode")
	cmd.Flags().String("output", "text", "Output format: text|json")
	cmd.Flags().String("target", "", "Filter to specific target")
	addSubagentsFlags(cmd)
	return cmd
}

func runSubagentsSync(cmd *cobra.Command, args []string) error {
	sourceDir := getSubagentsSource(cmd)
	stateDir := DefaultStateDir()
	if st, _ := cmd.Flags().GetString("state-dir"); st != "" {
		stateDir = st
	}
	targets := getSubagentsTargets(cmd)
	dryRun, _ := cmd.Flags().GetBool("dry-run")
	output, _ := cmd.Flags().GetString("output")
	targetFilter, _ := cmd.Flags().GetString("target")

	if targetFilter != "" {
		targets = filterSubagentsTargets(targets, targetFilter)
	}

	configDir := DefaultConfigDir()
	subagentsCfg := subagents.LoadSubagentsConfig(configDir)
	data := subagents.SubagentsSync(sourceDir, targets, stateDir, dryRun, subagentsCfg)

	if output == "json" {
		PrintJSON(data)
		return nil
	}

	if errorsRaw, ok := data["errors"]; ok {
		if errList, ok := errorsRaw.([]string); ok && len(errList) > 0 {
			fmt.Println(red("subagents sync had errors") + ":")
			for _, e := range errList {
				fmt.Println("  - " + e)
			}
			os.Exit(1)
		}
	}
	fmt.Printf("%s actions=%v dry_run=%v\n", green("subagents sync"), data["actions"], dryRun)
	return nil
}

func newSubagentsApplyCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "apply",
		Short: "Alias for 'subagents sync'",
		RunE:  runSubagentsSync,
	}
	cmd.Flags().Bool("dry-run", false, "Dry run mode")
	cmd.Flags().String("output", "text", "Output format: text|json")
	cmd.Flags().String("target", "", "Filter to specific target")
	addSubagentsFlags(cmd)
	return cmd
}

func filterSubagentsTargets(targets map[string]string, target string) map[string]string {
	if dir, ok := targets[target]; ok {
		return map[string]string{target: dir}
	}
	registry := agents.LoadAgentRegistry("")
	aliasMap := agents.BuildAliasMap(registry)
	canonical, ok := aliasMap[strings.ToLower(target)]
	if !ok {
		return map[string]string{}
	}
	for key, dir := range targets {
		if keyCanonical, ok := aliasMap[strings.ToLower(key)]; ok && keyCanonical == canonical {
			return map[string]string{key: dir}
		}
	}
	if dir, ok := agents.BuildSubagentsTargets(registry)[canonical]; ok {
		return map[string]string{canonical: dir}
	}
	return map[string]string{}
}
