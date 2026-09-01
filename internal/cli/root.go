package cli

import (
	"fmt"
	"os"
	"strings"
	"time"

	"agentctl/internal/agents"
	"agentctl/internal/content"
	"agentctl/internal/engine"
	"agentctl/internal/skills"
	"agentctl/internal/subagents"
	"agentctl/internal/validate"

	"github.com/spf13/cobra"
)

// NewRootCmd creates the root cobra command.
func NewRootCmd(version string) *cobra.Command {
	root := &cobra.Command{
		Use:     "agentctl",
		Short:   "agentctl - multi-agent control plane CLI",
		Version: version,
	}

	root.PersistentFlags().String("config-dir", DefaultConfigDir(), "Config directory")
	root.PersistentFlags().String("secrets-dir", DefaultSecretsDir(), "Secrets directory")
	root.PersistentFlags().String("state-dir", DefaultStateDir(), "State directory")

	root.AddCommand(newInitCmd())
	root.AddCommand(newValidateCmd())
	root.AddCommand(newApplyAllCmd())
	root.AddCommand(newStatusAllCmd())
	root.AddCommand(newDriftCmd())
	root.AddCommand(newReconcileCmd())
	root.AddCommand(newRollbackCmd())
	root.AddCommand(newDoctorCmd())
	root.AddCommand(newRunsCmd())
	root.AddCommand(newMigrateCmd())
	root.AddCommand(newStagebCmd())
	root.AddCommand(newMCPCmd())
	root.AddCommand(newSkillsCmd())
	root.AddCommand(newSubagentsCmd())
	root.AddCommand(newAgentsCmd())
	root.AddCommand(newContentCmd())

	for _, typeName := range []string{"rules", "hooks", "commands", "files", "ignore"} {
		root.AddCommand(newContentTypeCmd(typeName))
	}

	return root
}

// ── validate ─────────────────────────────────────────────────────────

func newValidateCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "validate",
		Short: "Validate config",
		RunE: func(cmd *cobra.Command, args []string) error {
			configDir, _ := cmd.Flags().GetString("config-dir")
			ok, findings := validate.ValidateConfig(configDir)
			if ok {
				fmt.Println(green("OK") + " config valid: " + configDir)
				// Warnings do not fail validation, but printing only "OK" would
				// hide them entirely — exactly the false green these checks exist
				// to remove.
				for _, f := range findings {
					fmt.Println("- " + f)
				}
				return nil
			}
			errors := findings
			fmt.Println(red("FAILED") + " config invalid: " + configDir)
			for _, e := range errors {
				fmt.Println("- " + e)
			}
			os.Exit(1)
			return nil
		},
	}
}

// ── apply all ────────────────────────────────────────────────────────

func newApplyAllCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "apply",
		Short: "Apply all: MCP + rules + hooks + commands + files + ignore + skills + subagents",
		RunE:  runApplyAll,
	}
	cmd.Flags().Bool("break-glass", false, "Emergency override")
	cmd.Flags().String("reason", "", "Reason for break-glass")
	cmd.Flags().Bool("best-effort", false, "Continue on failure")
	addSkillsFlags(cmd)
	addSubagentsFlags(cmd)
	return cmd
}

func runApplyAll(cmd *cobra.Command, args []string) error {
	configDir, _ := cmd.Flags().GetString("config-dir")
	secretsDir, _ := cmd.Flags().GetString("secrets-dir")
	stateDir, _ := cmd.Flags().GetString("state-dir")
	breakGlass, _ := cmd.Flags().GetBool("break-glass")
	reason, _ := cmd.Flags().GetString("reason")
	bestEffort, _ := cmd.Flags().GetBool("best-effort")

	if breakGlass && strings.TrimSpace(reason) == "" {
		fmt.Println(red("--break-glass requires --reason"))
		os.Exit(1)
	}

	// 0. Pre-flight validation gate
	if !breakGlass {
		ok, valErrs := validate.ValidateConfig(configDir)
		if !ok || len(valErrs) > 0 {
			fmt.Println(red("Pre-flight validation failed before apply") + ":")
			for _, e := range valErrs {
				fmt.Println("  - " + e)
			}
			fmt.Println("\nAborting apply to prevent corrupting configuration.")
			fmt.Println("Fix the above errors or run with `agentctl apply --break-glass --reason \"...\"` to override.")
			os.Exit(1)
		}
	}

	var errs []string

	// 1. MCP apply
	mcpResult, err := engine.Apply(configDir, secretsDir, stateDir, breakGlass, reason, os.Getenv("USER"))
	if err != nil {
		fmt.Println(red("mcp apply failed") + ": " + err.Error())
		if !bestEffort {
			os.Exit(1)
		}
		errs = append(errs, "mcp: "+err.Error())
	} else {
		fmt.Printf("%s run_id=%s changed=%d\n", green("mcp apply"), mcpResult.RunID, len(mcpResult.ChangedFiles))
	}

	// 2. Content apply
	contentManifest, err := content.ContentApply(configDir, stateDir, content.ApplyOpts{
		BreakGlass: breakGlass, Reason: reason,
	})
	if err != nil {
		fmt.Println(red("content apply failed") + ": " + err.Error())
		if !bestEffort {
			os.Exit(1)
		}
		errs = append(errs, "content: "+err.Error())
	} else {
		changed := countMapChangedFiles(contentManifest)
		fmt.Printf("%s run_id=%s changed=%d\n", green("content apply"), contentManifest["run_id"], changed)
	}

	// 3. Skills sync (H5: errors propagated, not silently ignored)
	targets := getSkillsTargets(cmd)
	skillsCfg := skills.LoadSkillsConfig(configDir)
	skillsData := skills.SkillsSync(getSkillsSource(cmd), targets, stateDir, false, skillsCfg)
	if skillsErrors, ok := skillsData["errors"]; ok {
		if errList, ok := skillsErrors.([]string); ok && len(errList) > 0 {
			fmt.Println(red("skills sync had errors") + ":")
			for _, e := range errList {
				fmt.Println("  - " + e)
			}
			if !bestEffort {
				os.Exit(1)
			}
			errs = append(errs, "skills: "+strings.Join(errList, "; "))
		}
	}
	fmt.Printf("%s actions=%v\n", green("skills sync"), skillsData["actions"])

	// 3.5. Subagents sync
	subagentTargets := getSubagentsTargets(cmd)
	subagentCfg := subagents.LoadSubagentsConfig(configDir)
	subagentData := subagents.SubagentsSync(getSubagentsSource(cmd), subagentTargets, stateDir, false, subagentCfg)
	if subagentErrors, ok := subagentData["errors"]; ok {
		if errList, ok := subagentErrors.([]string); ok && len(errList) > 0 {
			fmt.Println(red("subagents sync had errors") + ":")
			for _, e := range errList {
				fmt.Println("  - " + e)
			}
			if !bestEffort {
				os.Exit(1)
			}
			errs = append(errs, "subagents: "+strings.Join(errList, "; "))
		}
	}
	fmt.Printf("%s actions=%v\n", green("subagents sync"), subagentData["actions"])

	// 4. MCP runtime health gate. This runs after every apply plane so a
	// successfully distributed but non-starting MCP server cannot be reported
	// as fully applied.
	checkResult, checkErr := runMCPCheck(configDir, secretsDir)
	runtimeHealth := summarizeMCPRuntimeHealth(checkResult, checkErr)
	printMCPRuntimeHealth(runtimeHealth)
	if mcpRuntimeUnhealthy(runtimeHealth) {
		runtimeErrs := mcpRuntimeFailureMessages(runtimeHealth)
		if !bestEffort {
			os.Exit(1)
		}
		errs = append(errs, runtimeErrs...)
	}

	if len(errs) > 0 {
		fmt.Printf("\n%s apply finished with %d error(s):\n", red("FAIL"), len(errs))
		for _, e := range errs {
			fmt.Println("  - " + e)
		}
		fmt.Println("\nRun `agentctl status` to inspect current state, or `agentctl rollback --run <id>` to revert.")
		os.Exit(1)
	}
	fmt.Println(green("All applied"))
	return nil
}

// ── status all ───────────────────────────────────────────────────────

func newStatusAllCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Status of all subsystems",
		RunE:  runStatusAll,
	}
	cmd.Flags().String("output", "text", "Output format: text|json")
	addSkillsFlags(cmd)
	addSubagentsFlags(cmd)
	return cmd
}

func runStatusAll(cmd *cobra.Command, args []string) error {
	configDir, _ := cmd.Flags().GetString("config-dir")
	secretsDir, _ := cmd.Flags().GetString("secrets-dir")
	output, _ := cmd.Flags().GetString("output")
	hasDrift := false

	// 1. MCP
	mcpResult, mcpErr := engine.Plan(configDir, secretsDir)
	mcpDrift := 0
	if mcpErr == nil {
		for _, a := range mcpResult.Agents {
			if a.Changed {
				mcpDrift++
			}
		}
		if mcpDrift > 0 {
			hasDrift = true
		}
	} else {
		hasDrift = true
	}
	checkResult, checkErr := runMCPCheck(configDir, secretsDir)
	runtimeHealth := summarizeMCPRuntimeHealth(checkResult, checkErr)
	runtimeUnhealthy := mcpRuntimeUnhealthy(runtimeHealth)

	// 2. Content
	contentData, contentErr := content.ContentPlan(configDir, content.PlanOpts{})
	contentDrift := 0
	if contentErr == nil {
		contentDrift = countMapChangedItems(contentData)
		if contentDrift > 0 {
			hasDrift = true
		}
	} else {
		hasDrift = true
	}

	// 3. Skills
	targets := getSkillsTargets(cmd)
	skillsCfg := skills.LoadSkillsConfig(configDir)
	skillsData := skills.SkillsStatus(getSkillsSource(cmd), targets, skillsCfg)
	skillsDrift := 0
	if total, ok := skillsData["unsynced_total"].(int); ok {
		skillsDrift = total
		if total > 0 {
			hasDrift = true
		}
	}

	// 4. Subagents
	subagentTargets := getSubagentsTargets(cmd)
	subagentCfg := subagents.LoadSubagentsConfig(configDir)
	subagentData := subagents.SubagentsStatus(getSubagentsSource(cmd), subagentTargets, subagentCfg)
	subagentDrift := 0
	if total, ok := subagentData["unsynced_total"].(int); ok {
		subagentDrift = total
		if total > 0 {
			hasDrift = true
		}
	}

	if output == "json" {
		result := map[string]any{
			"mcp": map[string]any{
				"drift":  mcpDrift,
				"error":  errStr(mcpErr),
				"health": runtimeHealth.toMap(),
			},
			"content":   map[string]any{"drift": contentDrift, "error": errStr(contentErr)},
			"skills":    map[string]any{"drift": skillsDrift},
			"subagents": map[string]any{"drift": subagentDrift},
			"healthy":   !hasDrift && !runtimeUnhealthy,
		}
		PrintJSON(result)
		if hasDrift || runtimeUnhealthy {
			os.Exit(1)
		}
		return nil
	}

	// Text output
	fmt.Println(bold("── MCP ──"))
	if mcpErr != nil {
		fmt.Println(red("mcp status failed") + ": " + mcpErr.Error())
	} else {
		printEnginePlanTable(mcpResult)
		if mcpDrift > 0 {
			fmt.Printf("%s: %d agent(s)\n", yellow("MCP drift"), mcpDrift)
		}
	}
	printMCPRuntimeHealth(runtimeHealth)

	fmt.Println(bold("\n── Content (rules/hooks/commands/files/ignore) ──"))
	if contentErr != nil {
		fmt.Println(red("content status failed") + ": " + contentErr.Error())
	} else {
		printContentPlanTable(contentData)
		if contentDrift > 0 {
			fmt.Printf("%s: %d item(s)\n", yellow("Content drift"), contentDrift)
		}
	}

	fmt.Println(bold("\n── Skills ──"))
	if skillsDrift > 0 {
		fmt.Printf("%s: %d unsynced\n", yellow("Skills drift"), skillsDrift)
	} else {
		fmt.Println(green("Skills: in sync"))
	}

	fmt.Println(bold("\n── Subagents ──"))
	if subagentDrift > 0 {
		fmt.Printf("%s: %d unsynced\n", yellow("Subagents drift"), subagentDrift)
	} else {
		fmt.Println(green("Subagents: in sync"))
	}

	if hasDrift {
		fmt.Println("\n" + yellow("Drift detected") + " — run `agentctl apply` to fix")
	}
	if runtimeUnhealthy {
		fmt.Println("\n" + red("MCP runtime unhealthy") + " — inspect the failed runtime health checks")
	}
	if hasDrift || runtimeUnhealthy {
		os.Exit(1)
	}
	fmt.Println("\n" + green("Healthy") + ": no drift across all subsystems")
	return nil
}

// errStr returns "" for nil errors, otherwise the error message.
func errStr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// ── drift ────────────────────────────────────────────────────────────

func newDriftCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "drift",
		Short: "Alias for 'mcp status'",
		RunE: func(cmd *cobra.Command, args []string) error {
			configDir, _ := cmd.Flags().GetString("config-dir")
			secretsDir, _ := cmd.Flags().GetString("secrets-dir")
			return runEngineMCPStatus(configDir, secretsDir)
		},
	}
}

// ── reconcile ────────────────────────────────────────────────────────

func newReconcileCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "reconcile",
		Short: "Reconcile MCP drift",
		RunE: func(cmd *cobra.Command, args []string) error {
			configDir, _ := cmd.Flags().GetString("config-dir")
			secretsDir, _ := cmd.Flags().GetString("secrets-dir")
			stateDir, _ := cmd.Flags().GetString("state-dir")
			fix, _ := cmd.Flags().GetBool("fix")

			if fix {
				result, err := engine.Apply(configDir, secretsDir, stateDir, false, "", os.Getenv("USER"))
				if err != nil {
					return err
				}
				fmt.Printf("%s run_id=%s changed=%d\n",
					green("reconcile fixed"), result.RunID, len(result.ChangedFiles))
				return nil
			}

			planResult, err := engine.Plan(configDir, secretsDir)
			if err != nil {
				return err
			}
			printEnginePlanTable(planResult)
			changed := 0
			for _, a := range planResult.Agents {
				if a.Changed {
					changed++
				}
			}
			if changed > 0 {
				fmt.Printf("%s: %d agent(s) need fix\n", yellow("reconcile dry-run"), changed)
				os.Exit(1)
			}
			fmt.Println(green("reconcile dry-run") + ": no changes needed")
			return nil
		},
	}
	cmd.Flags().Bool("dry-run", true, "Dry run mode")
	cmd.Flags().Bool("fix", false, "Fix drift")
	return cmd
}

// ── rollback ─────────────────────────────────────────────────────────

func newRollbackCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "rollback",
		Short: "Rollback last apply",
		RunE: func(cmd *cobra.Command, args []string) error {
			stateDir, _ := cmd.Flags().GetString("state-dir")
			runID, _ := cmd.Flags().GetString("run")
			agent, _ := cmd.Flags().GetString("agent")
			result, err := engine.Rollback(stateDir, runID, agent, os.Getenv("USER"))
			if err != nil {
				return err
			}
			fmt.Printf("%s run_id=%s source=%s restored=%d\n",
				yellow("rollback done"), result.RunID, result.SourceRunID, len(result.ChangedFiles))
			return nil
		},
	}
	cmd.Flags().String("run", "", "Run ID to rollback")
	cmd.MarkFlagRequired("run")
	cmd.Flags().String("agent", "", "Specific agent to rollback")
	return cmd
}

// ── doctor ───────────────────────────────────────────────────────────

func newDoctorCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Health check",
		RunE: func(cmd *cobra.Command, args []string) error {
			configDir, _ := cmd.Flags().GetString("config-dir")
			secretsDir, _ := cmd.Flags().GetString("secrets-dir")
			maxAgeDays, _ := cmd.Flags().GetInt("max-age-days")

			var warnings []string
			hasError := false

			// ── 1. Config validation ──
			fmt.Println(bold("── Config ──"))
			ok, validationErrs := validate.ValidateConfig(configDir)
			if !ok {
				fmt.Println(red("FAIL") + " config invalid")
				for _, e := range validationErrs {
					fmt.Println("  - " + e)
				}
				hasError = true
			} else {
				fmt.Println(green("OK") + " config valid")
			}

			// ── 2. Agent probe ──
			fmt.Println(bold("\n── Agents ──"))
			registry := agents.LoadAgentRegistry("")
			probes := agents.ProbeAll(registry)
			for _, p := range probes {
				status := green("OK")
				detail := ""
				if !p.Installed {
					status = yellow("--")
					detail = " (not installed)"
				} else if !p.ConfigFound {
					status = yellow("WARN")
					detail = " (no config file)"
					warnings = append(warnings, p.Name+": config file missing")
				} else if !p.ConfigWritable {
					status = red("FAIL")
					detail = " (config not writable)"
					warnings = append(warnings, p.Name+": config not writable")
				}
				fmt.Printf("  %s %-14s%s\n", status, p.Name, detail)
			}

			// ── 3. MCP preflight ──
			fmt.Println(bold("\n── MCP Preflight ──"))
			checkResult, checkErr := runMCPCheck(configDir, secretsDir)
			if checkErr != nil {
				fmt.Println(red("FAIL") + " " + checkErr.Error())
				hasError = true
			} else {
				rows, passed, failed := summarizeMCPPreflight(checkResult)
				for _, row := range rows {
					status := green("OK")
					detail := ""
					if !row.OK {
						status = red("FAIL")
						detail = " " + row.FailureDetail
						warnings = append(warnings, "mcp "+row.Name+": "+row.FailureDetail)
					}
					fmt.Printf("  %s %-24s health=%s%s\n",
						status, row.Name, row.HealthcheckStatus, detail)
				}
				if failed == 0 {
					fmt.Printf(green("OK")+" all %d servers passed preflight\n", passed)
				} else {
					fmt.Printf(yellow("WARN")+" %d passed, %d failed\n", passed, failed)
				}
			}

			// ── 4. Secrets ──
			fmt.Println(bold("\n── Secrets ──"))
			hasEnv := false
			entries, _ := os.ReadDir(secretsDir)
			for _, e := range entries {
				if !e.IsDir() && strings.HasSuffix(e.Name(), ".env") {
					hasEnv = true
					info, err := e.Info()
					if err != nil {
						continue
					}
					ageDays := int(time.Since(info.ModTime()).Hours() / 24)
					if ageDays > maxAgeDays {
						warnings = append(warnings, fmt.Sprintf("secrets file too old (%dd): %s", ageDays, e.Name()))
					}
				}
			}
			if !hasEnv {
				fmt.Println(yellow("WARN") + " no .env files found in " + ShortenPath(secretsDir))
			} else {
				fmt.Println(green("OK") + " secrets present")
			}

			// ── Summary ──
			fmt.Println()
			if hasError {
				fmt.Println(red("doctor failed"))
				os.Exit(1)
			}
			if len(warnings) > 0 {
				fmt.Println(yellow("doctor warnings") + fmt.Sprintf(" (%d)", len(warnings)))
				for _, w := range warnings {
					fmt.Println("  - " + w)
				}
				os.Exit(1)
			}
			fmt.Println(green("doctor ok"))
			return nil
		},
	}
	cmd.Flags().Int("max-age-days", 7, "Max age in days for secrets")
	return cmd
}

// ── Table printers ───────────────────────────────────────────────────

func printEnginePlanTable(result *engine.PlanResult) {
	headers := []string{"Agent", "Changed", "Current", "Desired", "Path"}
	var rows [][]string
	for _, a := range result.Agents {
		changed := "no"
		if a.Changed {
			changed = "yes"
		}
		rows = append(rows, []string{
			a.Agent, changed,
			fmt.Sprintf("%d", a.CurrentCount),
			fmt.Sprintf("%d", a.DesiredCount),
			a.Path,
		})
	}
	PrintTable("Plan", headers, rows)
}

func printContentPlanTable(data map[string]any) {
	items, ok := data["items"].([]map[string]any)
	if !ok {
		return
	}
	headers := []string{"Agent", "Type", "Target", "Changed"}
	var rows [][]string
	for _, item := range items {
		changed := "✗"
		if c, _ := item["changed"].(bool); c {
			changed = "✓"
		}
		path := ShortenPath(fmt.Sprint(item["path"]))
		rows = append(rows, []string{
			fmt.Sprint(item["agent"]),
			fmt.Sprint(item["type"]),
			path,
			changed,
		})
	}
	PrintTable("Content Plan", headers, rows)
}

// runEngineMCPStatus is reused by both drift and mcp status commands.
func runEngineMCPStatus(configDir, secretsDir string) error {
	result, err := engine.Plan(configDir, secretsDir)
	if err != nil {
		return err
	}
	printEnginePlanTable(result)
	changed := 0
	for _, a := range result.Agents {
		if a.Changed {
			changed++
		}
	}
	if changed > 0 {
		fmt.Printf("%s: %d agent(s)\n", yellow("Drift detected"), changed)
		os.Exit(1)
	}
	fmt.Println(green("Healthy") + ": no MCP drift")
	return nil
}

// ── Counting helpers ─────────────────────────────────────────────────

func countMapChangedFiles(m map[string]any) int {
	if cf, ok := m["changed_files"].([]map[string]any); ok {
		return len(cf)
	}
	if cf, ok := m["changed_files"].([]any); ok {
		return len(cf)
	}
	return 0
}

func countMapChangedItems(data map[string]any) int {
	items, ok := data["items"].([]map[string]any)
	if !ok {
		return 0
	}
	count := 0
	for _, item := range items {
		if c, _ := item["changed"].(bool); c {
			count++
		}
	}
	return count
}
