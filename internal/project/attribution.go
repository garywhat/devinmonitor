package project

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/garywhat/devinmonitor/internal/analytics"
	"github.com/garywhat/devinmonitor/internal/i18n"
	"github.com/garywhat/devinmonitor/internal/model"
	"github.com/garywhat/devinmonitor/internal/report"
	"github.com/garywhat/devinmonitor/internal/ui"
)

// ---- Project Cost Attribution (#96) ----

var cmdProjects = func() *cobra.Command {
	var attribution bool
	c := &cobra.Command{
		Use:   "projects",
		Short: i18n.T("cmd.projects"),
		Run: func(cmd *cobra.Command, args []string) {
			r := openReader(cmd)
			defer r.Close()
			ss, err := r.Sessions()
			if err != nil {
				fmt.Fprintf(os.Stderr, "%v\n", err)
				os.Exit(1)
			}
			rows := report.BuildProjectRows(ss)
			if attribution {
				printProjectAttribution(rows)
			} else {
				printProjectsBasic(rows)
			}
		},
	}
	c.Flags().BoolVar(&attribution, "attribution", false, "show cost attribution as percentage of total")
	return c
}

func printProjectsBasic(rows []report.ProjectRow) {
	t := ui.NewTable(
		i18n.T("common.project"), i18n.T("common.sessions"), i18n.T("common.requests"), i18n.T("common.input"), i18n.T("common.output"), i18n.T("common.total"), i18n.T("common.cost"), i18n.T("common.model"),
	).RightAlign(1, 2, 3, 4, 5)
	var totSessions, totReqs int
	var totInput, totOutput, totTotal int64
	var totCost float64
	totFree := true
	for _, row := range rows {
		totSessions += row.Sessions
		totReqs += row.Requests
		totInput += row.InputTok
		totOutput += row.OutputTok
		totTotal += row.InputTok + row.OutputTok + row.CacheRead + row.CacheWrite
		totCost += row.Cost
		if !row.IsFree {
			totFree = false
		}
		t.Row(
			row.Name,
			fmt.Sprintf("%d", row.Sessions),
			fmt.Sprintf("%d", row.Requests),
			report.FormatTok(row.InputTok),
			report.FormatTok(row.OutputTok),
			report.FormatTok(row.InputTok+row.OutputTok+row.CacheRead+row.CacheWrite),
			report.FormatCostState(row.Cost, row.IsFree, row.CostUnknown),
			compactModels(row.Models),
		)
	}
	t.TotalRow(i18n.T("common.totals"),
		fmt.Sprintf("%d", totSessions),
		fmt.Sprintf("%d", totReqs),
		report.FormatTok(totInput),
		report.FormatTok(totOutput),
		report.FormatTok(totTotal),
		report.FormatCost(totCost, totFree),
		"")
	fmt.Println(t.String())
}

func printProjectAttribution(rows []report.ProjectRow) {
	var totalCost float64
	for _, row := range rows {
		totalCost += row.Cost
	}
	t := ui.NewTable(
		i18n.T("common.project"), i18n.T("common.sessions"), i18n.T("common.cost"), i18n.T("common.costPct"), i18n.T("common.share"),
	).RightAlign(1, 2, 3, 4)
	for _, row := range rows {
		pct := 0.0
		if totalCost > 0 {
			pct = row.Cost / totalCost * 100
		}
		bar := ui.ProgressBar(pct, 30)
		t.Row(
			row.Name,
			fmt.Sprintf("%d", row.Sessions),
			fmt.Sprintf("$%.2f", row.Cost),
			fmt.Sprintf("%.1f%%", pct),
			bar,
		)
	}
	t.TotalRow(i18n.T("common.totals"), "", fmt.Sprintf("$%.2f", totalCost), "100.0%", "")
	fmt.Println(t.String())
}

func compactModels(models []string) string {
	if len(models) == 0 {
		return "-"
	}
	return strings.Join(models, ", ")
}

// ---- Tool Cost Attribution (#98) ----

var cmdTools = func() *cobra.Command {
	var sessionID string
	var all bool
	c := &cobra.Command{
		Use:   "tools [--session <id>|--all]",
		Short: i18n.T("cmd.tools"),
		Run: func(cmd *cobra.Command, args []string) {
			r := openReader(cmd)
			defer r.Close()
			if sessionID != "" {
				s, err := r.Session(sessionID)
				if err != nil {
					fmt.Fprintf(os.Stderr, "%v\n", err)
					os.Exit(1)
				}
				printToolAttribution([]model.Session{*s})
				return
			}
			ss, err := r.Sessions()
			if err != nil {
				fmt.Fprintf(os.Stderr, "%v\n", err)
				os.Exit(1)
			}
			printToolAttribution(ss)
		},
	}
	c.Flags().StringVar(&sessionID, "session", "", "attribution for a specific session")
	c.Flags().BoolVar(&all, "all", true, "attribution across all sessions")
	return c
}

func printToolAttribution(ss []model.Session) {
	// Aggregate tool calls across sessions.
	toolCalls := map[string]int{}
	toolTokens := map[string]int64{}
	var totalCalls int
	var totalCost float64

	for _, s := range ss {
		cost, _ := report.SessionCost(&s)
		totalCost += cost
		for tool, count := range s.ToolCalls {
			toolCalls[tool] += count
			totalCalls += count
		}
		// Estimate token contribution per tool (proportional to call count).
		totalTokens := s.InputTokens + s.OutputTokens
		for tool, count := range s.ToolCalls {
			if s.AssistantCount > 0 {
				toolTokens[tool] += totalTokens * int64(count) / int64(s.AssistantCount)
			}
		}
	}

	if totalCalls == 0 {
		fmt.Println("No tool calls found.")
		return
	}

	type row struct {
		tool      string
		calls     int
		costShare float64
		tokens    int64
	}
	var rows []row
	for tool, calls := range toolCalls {
		// Distribute cost proportionally by call count.
		costShare := 0.0
		if totalCalls > 0 {
			costShare = totalCost * float64(calls) / float64(totalCalls)
		}
		rows = append(rows, row{tool, calls, costShare, toolTokens[tool]})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].calls > rows[j].calls })

	t := ui.NewTable(i18n.T("common.tool"), i18n.T("common.calls"), "Cost Share", "Tokens (est)").RightAlign(1, 2, 3)
	var totTokens int64
	for _, r := range rows {
		totTokens += r.tokens
		t.Row(r.tool,
			fmt.Sprintf("%d", r.calls),
			fmt.Sprintf("$%.4f", r.costShare),
			report.FormatTok(r.tokens))
	}
	t.TotalRow(i18n.T("common.totals"),
		fmt.Sprintf("%d", totalCalls),
		fmt.Sprintf("$%.4f", totalCost),
		report.FormatTok(totTokens))
	fmt.Println(t.String())
}

// ---- MCP Server Breakdown (#99) ----

var cmdMCPUsage = func() *cobra.Command {
	return &cobra.Command{
		Use:   "mcp-stats",
		Short: i18n.T("cmd.mcpStats"),
		Run: func(cmd *cobra.Command, args []string) {
			r := openReader(cmd)
			defer r.Close()
			ss, err := r.Sessions()
			if err != nil {
				fmt.Fprintf(os.Stderr, "%v\n", err)
				os.Exit(1)
			}
			mcpTools := []string{"mcp_call_tool", "mcp_list_tools", "mcp_read_resource"}
			serverCalls := map[string]int{}
			serverByTool := map[string]map[string]int{}

			for _, s := range ss {
				for _, m := range s.Messages {
					if m.Role != "assistant" {
						continue
					}
					for _, tc := range m.ToolCalls {
						if !contains(mcpTools, tc.Name) {
							continue
						}
						server := extractMCPServerName(tc.Arguments)
						if server == "" {
							server = "(unknown)"
						}
						serverCalls[server]++
						if serverByTool[server] == nil {
							serverByTool[server] = map[string]int{}
						}
						serverByTool[server][tc.Name]++
					}
				}
			}

			if len(serverCalls) == 0 {
				fmt.Println("No MCP tool calls found.")
				return
			}

			type row struct {
				server string
				calls  int
				byTool map[string]int
			}
			var rows []row
			for srv, calls := range serverCalls {
				rows = append(rows, row{srv, calls, serverByTool[srv]})
			}
			sort.Slice(rows, func(i, j int) bool { return rows[i].calls > rows[j].calls })

			t := ui.NewTable(i18n.T("common.server"), "Total Calls", "call_tool", "list_tools", "read_resource").RightAlign(1, 2, 3, 4)
			var totCalls, totCallTool, totListTools, totReadResource int
			for _, r := range rows {
				totCalls += r.calls
				totCallTool += r.byTool["mcp_call_tool"]
				totListTools += r.byTool["mcp_list_tools"]
				totReadResource += r.byTool["mcp_read_resource"]
				t.Row(r.server,
					fmt.Sprintf("%d", r.calls),
					fmt.Sprintf("%d", r.byTool["mcp_call_tool"]),
					fmt.Sprintf("%d", r.byTool["mcp_list_tools"]),
					fmt.Sprintf("%d", r.byTool["mcp_read_resource"]))
			}
			t.TotalRow(i18n.T("common.totals"),
				fmt.Sprintf("%d", totCalls),
				fmt.Sprintf("%d", totCallTool),
				fmt.Sprintf("%d", totListTools),
				fmt.Sprintf("%d", totReadResource))
			fmt.Println(t.String())
		},
	}
}

// extractMCPServerName parses tool call arguments JSON to find server_name.
func extractMCPServerName(argsJSON string) string {
	if argsJSON == "" {
		return ""
	}
	var args map[string]interface{}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return ""
	}
	// Try common field names.
	for _, key := range []string{"server_name", "serverName", "server", "name"} {
		if v, ok := args[key]; ok {
			if s, ok := v.(string); ok {
				return s
			}
		}
	}
	return ""
}

// ---- Shell Commands Breakdown (#100) ----

var cmdShellUsage = func() *cobra.Command {
	return &cobra.Command{
		Use:   "shell-usage",
		Short: i18n.T("cmd.shellUsage"),
		Run: func(cmd *cobra.Command, args []string) {
			r := openReader(cmd)
			defer r.Close()
			ss, err := r.Sessions()
			if err != nil {
				fmt.Fprintf(os.Stderr, "%v\n", err)
				os.Exit(1)
			}
			shellTools := []string{"exec", "shell_command", "run_command"}
			categoryCalls := map[string]int{}
			categoryCommands := map[string]map[string]bool{}

			for _, s := range ss {
				for _, m := range s.Messages {
					if m.Role != "assistant" {
						continue
					}
					for _, tc := range m.ToolCalls {
						if !contains(shellTools, tc.Name) {
							continue
						}
						cmdStr := extractShellCommand(tc.Arguments)
						category := categorizeCommand(cmdStr)
						categoryCalls[category]++
						if categoryCommands[category] == nil {
							categoryCommands[category] = map[string]bool{}
						}
						if cmdStr != "" {
							categoryCommands[category][firstWord(cmdStr)] = true
						}
					}
				}
			}

			if len(categoryCalls) == 0 {
				fmt.Println("No shell/exec tool calls found.")
				return
			}

			type row struct {
				category string
				calls    int
				commands []string
			}
			var rows []row
			for cat, calls := range categoryCalls {
				var cmds []string
				for c := range categoryCommands[cat] {
					cmds = append(cmds, c)
				}
				sort.Strings(cmds)
				rows = append(rows, row{cat, calls, cmds})
			}
			sort.Slice(rows, func(i, j int) bool { return rows[i].calls > rows[j].calls })

			t := ui.NewTable(i18n.T("common.category"), i18n.T("common.calls"), i18n.T("common.commands")).RightAlign(1)
			var totCalls int
			for _, r := range rows {
				totCalls += r.calls
				cmdList := strings.Join(r.commands, ", ")
				if len(cmdList) > 50 {
					cmdList = cmdList[:47] + "..."
				}
				t.Row(r.category, fmt.Sprintf("%d", r.calls), cmdList)
			}
			t.TotalRow(i18n.T("common.totals"), fmt.Sprintf("%d", totCalls), "")
			fmt.Println(t.String())
		},
	}
}

// extractShellCommand parses tool call arguments to find the command string.
func extractShellCommand(argsJSON string) string {
	if argsJSON == "" {
		return ""
	}
	var args map[string]interface{}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return ""
	}
	for _, key := range []string{"command", "cmd", "shell_command", "script"} {
		if v, ok := args[key]; ok {
			if s, ok := v.(string); ok {
				return s
			}
		}
	}
	return ""
}

// categorizeCommand categorizes a shell command into a tool category.
func categorizeCommand(cmd string) string {
	cmd = strings.TrimSpace(strings.ToLower(cmd))
	// Strip leading env vars (e.g. "FOO=bar baz").
	for strings.Contains(cmd, "=") && !strings.HasPrefix(cmd, " ") {
		parts := strings.SplitN(cmd, " ", 2)
		if strings.Contains(parts[0], "=") && !isKnownCommand(parts[0]) {
			// No command after the assignment (e.g. "FOO=bar"): stop to avoid
			// an infinite loop, since cmd can never be reassigned.
			if len(parts) <= 1 {
				break
			}
			cmd = parts[1]
		} else {
			break
		}
	}
	first := firstWord(cmd)
	switch first {
	case "git":
		return "git"
	case "npm", "npx", "yarn", "pnpm", "bun", "node":
		return "node/js"
	case "go":
		return "go"
	case "python", "python3", "pip", "pip3", "poetry", "uv":
		return "python"
	case "docker", "docker-compose":
		return "docker"
	case "make":
		return "make"
	case "cargo", "rustc":
		return "rust"
	case "kubectl", "helm":
		return "k8s"
	case "terraform":
		return "terraform"
	case "ssh", "scp":
		return "ssh"
	case "curl", "wget":
		return "http"
	case "grep", "rg", "find", "fd", "sed", "awk":
		return "search"
	case "cat", "ls", "dir", "cp", "mv", "rm", "mkdir", "touch", "chmod":
		return "filesystem"
	case "echo", "printf", "export":
		return "shell-builtin"
	default:
		return "other"
	}
}

func isKnownCommand(s string) bool {
	known := []string{"git", "npm", "go", "python", "docker", "make", "cargo", "kubectl", "ssh", "curl"}
	for _, k := range known {
		if s == k {
			return true
		}
	}
	return false
}

func firstWord(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, " \t\n"); i >= 0 {
		return s[:i]
	}
	return s
}

// ---- Per-Activity Breakdown (#101) ----

var cmdActivities = func() *cobra.Command {
	return &cobra.Command{
		Use:   "activities",
		Short: i18n.T("cmd.activities"),
		Run: func(cmd *cobra.Command, args []string) {
			r := openReader(cmd)
			defer r.Close()
			ss, err := r.Sessions()
			if err != nil {
				fmt.Fprintf(os.Stderr, "%v\n", err)
				os.Exit(1)
			}
			categoryStats := map[string]*model.TaskCategory{}
			for _, s := range ss {
				cat := categorizeSession(s)
				st := categoryStats[cat]
				if st == nil {
					st = &model.TaskCategory{Name: cat}
					categoryStats[cat] = st
				}
				st.Count++
				cost, _ := report.SessionCost(&s)
				st.Cost += cost
			}

			if len(categoryStats) == 0 {
				fmt.Println("No sessions found.")
				return
			}

			type row struct {
				category string
				count    int
				cost     float64
			}
			var rows []row
			for _, st := range categoryStats {
				rows = append(rows, row{st.Name, st.Count, st.Cost})
			}
			// Cost is the primary ordering, but `rows` came from a map, so with equal
			// costs (every free-tier session) the tie order was whatever Go's map
			// iteration produced — the same command could print two different orders
			// on two runs, and `tasks` (which orders by count) had no chance of
			// matching it. Break ties by count and then by name: deterministic, and
			// aligned with the `tasks` breakdown the user compares this table to.
			sort.Slice(rows, func(i, j int) bool {
				if rows[i].cost != rows[j].cost {
					return rows[i].cost > rows[j].cost
				}
				if rows[i].count != rows[j].count {
					return rows[i].count > rows[j].count
				}
				return rows[i].category < rows[j].category
			})

			var totalCost float64
			var totalSessions int
			t := ui.NewTable(i18n.T("common.activity"), i18n.T("common.sessions"), i18n.T("common.cost"), i18n.T("common.avgSess")).RightAlign(1, 2, 3)
			for _, r := range rows {
				avg := 0.0
				if r.count > 0 {
					avg = r.cost / float64(r.count)
				}
				t.Row(r.category,
					fmt.Sprintf("%d", r.count),
					fmt.Sprintf("$%.2f", r.cost),
					fmt.Sprintf("$%.2f", avg))
				totalCost += r.cost
				totalSessions += r.count
			}
			t.TotalRow(i18n.T("common.totals"),
				fmt.Sprintf("%d", totalSessions),
				fmt.Sprintf("$%.2f", totalCost), "")
			fmt.Println(t.String())
		},
	}
}

// categorizeSession classifies a session by its work type for `activities`.
//
// It delegates to analytics.ClassifySession — the same taxonomy `tasks` uses —
// because the two commands read the same sessions and are read side by side. A
// second, title-keyword classifier lived here and disagreed with `tasks` on
// everything: on the project's own database it reported Coding 7/7 (100%) while
// `tasks` reported Debugging 5 / Planning 1 / Coding 1, because a session whose
// title contains none of the magic words falls through to "Coding" no matter
// what the session actually did.
//
// The title heuristic itself did not disappear: it moved INTO the shared
// classifier as a last resort (analytics.classifyFromTitle), which is what lets
// a session with pruned messages still be named while guaranteeing that the two
// commands can only ever print the same category names.
//
// The function stays as the seam rather than being inlined at its one call site
// so that the classification `activities` shows is discoverable in one place,
// and so a future change has an obvious single caller to redirect.
func categorizeSession(s model.Session) string {
	return analytics.ClassifySession(&s)
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}
