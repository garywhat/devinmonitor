package integration

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/garywhat/devinmonitor/internal/config"
	"github.com/garywhat/devinmonitor/internal/export"
	"github.com/garywhat/devinmonitor/internal/i18n"
	"github.com/garywhat/devinmonitor/internal/model"
	"github.com/garywhat/devinmonitor/internal/reader"
	"github.com/garywhat/devinmonitor/internal/report"
	"github.com/garywhat/devinmonitor/internal/state"
	"github.com/garywhat/devinmonitor/internal/status"
	"github.com/garywhat/devinmonitor/internal/ui"
)

// ---- Snapshot Command (#81) ----

var cmdSnapshot = func() *cobra.Command {
	var (
		asJSON     bool
		compact    bool
		statusline bool
		writeState bool
		stateFile  string
		semExit    bool
		limitTok   int64
		limitACU   float64
	)
	c := &cobra.Command{
		Use:   "snapshot",
		Short: i18n.T("cmd.snapshot"),
		Run: func(cmd *cobra.Command, args []string) {
			// A statusline payload on stdin is an authoritative source, so it
			// must be captured before the snapshot is assembled.
			if statusline {
				captureUpstreamStatusline()
			}

			now := time.Now()
			cfg := config.Global()

			r, err := reader.Open(dataDirFrom(cmd))
			if err != nil {
				fmt.Fprintf(os.Stderr, "%v\n", err)
				os.Exit(snapshotFailureCode(semExit))
			}
			defer r.Close()
			ss, err := r.Sessions()
			if err != nil {
				fmt.Fprintf(os.Stderr, "%v\n", err)
				os.Exit(snapshotFailureCode(semExit))
			}

			snap := buildProtocolSnapshot(ss, now, protocolOpts{
				LimitTokens: limitTok,
				LimitACU:    limitACU,
			}, cfg)

			if writeState {
				path := stateFile
				if path == "" {
					path = state.DefaultStatePath()
				}
				data, err := status.EncodeJSON(snap)
				if err != nil {
					fmt.Fprintf(os.Stderr, "encode snapshot: %v\n", err)
					os.Exit(snapshotFailureCode(semExit))
				}
				if err := state.WriteAtomic(path, data); err != nil {
					fmt.Fprintf(os.Stderr, "write state: %v\n", err)
					os.Exit(snapshotFailureCode(semExit))
				}
			}

			switch {
			case asJSON, compact, statusline:
				if asJSON {
					data, err := status.EncodeJSON(snap)
					if err != nil {
						fmt.Fprintf(os.Stderr, "encode snapshot: %v\n", err)
						os.Exit(snapshotFailureCode(semExit))
					}
					_, _ = os.Stdout.Write(data)
				} else {
					fmt.Println(status.RenderCompact(snap))
				}
			default:
				renderSnapshotPanel(ss, now, cfg)
			}

			if semExit {
				os.Exit(snap.Status.Code)
			}
		},
	}
	c.Flags().BoolVar(&asJSON, "json", false, i18n.T("help.snapJSON"))
	c.Flags().BoolVar(&compact, "compact", false, i18n.T("help.snapCompact"))
	c.Flags().BoolVar(&statusline, "statusline", false, i18n.T("help.snapStatusline"))
	c.Flags().BoolVar(&writeState, "write-state", false, i18n.T("help.snapState"))
	c.Flags().StringVar(&stateFile, "state-file", "", i18n.T("help.snapStateFile"))
	c.Flags().BoolVar(&semExit, "exit-code", false, i18n.T("help.snapExitCode"))
	c.Flags().Int64Var(&limitTok, "limit-tokens", 0, i18n.T("help.snapLimitTokens"))
	c.Flags().Float64Var(&limitACU, "limit-acu", 0, i18n.T("help.snapLimitACU"))
	return c
}

// snapshotFailureCode picks the exit code for a fatal failure: the protocol's
// "no data or config error" code when semantic exit codes were requested, and
// the conventional 1 otherwise.
func snapshotFailureCode(semantic bool) int {
	if semantic {
		return status.CodeNoData
	}
	return 1
}

// renderSnapshotPanel prints the human-facing snapshot panel.
//
// Its numbers are unchanged, but each cost figure now carries its cost basis
// and the panel ends with the basis legend. That is a deliberate, documented
// departure from "byte-for-byte compatible": the panel used to print
// "[official]" beside today's cost, which answers "is it an estimate?" and not
// "is it the same unit as the month figure below it?" — and a single unlabelled
// figure is exactly what a reader compares against an incomparable one.
func renderSnapshotPanel(ss []model.Session, now time.Time, cfg *config.Config) {
	sum := computeCostSummary(ss)

	var active []model.Session
	for _, s := range ss {
		if now.Sub(s.LastActivityAt) < 5*time.Minute {
			active = append(active, s)
		}
	}

	// The period boundaries and the strict `After` comparisons mirror
	// computeCostSummary exactly, so a figure's basis always describes the
	// sessions that produced that figure.
	todayStart := model.DayStart(now)
	weekStart := todayStart.AddDate(0, 0, -int(now.Weekday()))
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	todayBasis := export.CostBasisOfSessionsSince(ss, todayStart)
	weekBasis := export.CostBasisOfSessionsSince(ss, weekStart)
	monthBasis := export.CostBasisOfSessionsSince(ss, monthStart)
	allBasis := export.CostBasisOfSessions(ss)

	fmt.Println(ui.Panel(i18n.T("panel.status"), fmt.Sprintf(
		i18n.T("metric.activeSessions")+":  %d\n"+i18n.T("metric.todaysCost")+":     $%.2f  [%s] %s\n"+i18n.T("metric.weeksCost")+":      $%.2f  %s\n"+i18n.T("metric.monthsCost")+":     $%.2f  %s\n"+i18n.T("metric.totalCostLabel")+":       $%.2f  %s\n"+i18n.T("metric.totalSessions")+":   %d\n"+i18n.T("metric.totalRequests")+":   %d\n"+i18n.T("metric.budgetDaily")+":     $%.2f\n"+i18n.T("metric.budgetMonthly")+":   $%.2f\n"+i18n.T("metric.acuRate")+":         %.2f USD/ACU\n"+i18n.T("metric.planLabel")+":             %s",
		sum.ActiveSess,
		sum.TodayCost, sum.Provenance, todayBasis.Tag(),
		sum.WeekCost, weekBasis.Tag(),
		sum.MonthCost, monthBasis.Tag(),
		sum.TotalCost, allBasis.Tag(),
		sum.TotalSess,
		sum.TotalReqs,
		cfg.BudgetDaily,
		cfg.BudgetMonthly,
		cfg.ACURate,
		cfg.Plan,
	), 60))
	// The legend is what turns "[acu]" and "[token est]" into a usable warning;
	// it is printed against the combined basis so a panel that mixes both says so.
	fmt.Println(status.CombineCostBasis(todayBasis, weekBasis, monthBasis, allBasis).Legend())

	if len(active) > 0 {
		fmt.Println()
		t := ui.NewTable(i18n.T("common.id"), i18n.T("common.title"), i18n.T("common.model"), i18n.T("metric.lastActivity"))
		for _, s := range active {
			ago := now.Sub(s.LastActivityAt).Round(time.Second)
			t.Row(s.ID, s.Title, s.Model, fmt.Sprintf("%s ago", ago))
		}
		fmt.Println(t.String())
	}
}

var cmdAlerts = func() *cobra.Command {
	var jsonOut bool
	c := &cobra.Command{
		Use:   "alerts",
		Short: i18n.T("cmd.alerts"),
		Run: func(cmd *cobra.Command, args []string) {
			r := openReader(cmd)
			defer r.Close()
			ss, err := r.Sessions()
			if err != nil {
				fmt.Fprintf(os.Stderr, "%v\n", err)
				os.Exit(1)
			}
			alerts := detectAlerts(ss)
			if jsonOut {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				_ = enc.Encode(alerts)
			} else {
				if len(alerts) == 0 {
					fmt.Println("No alerts.")
					return
				}
				t := ui.NewTable("Kind", "Severity", "Message")
				for _, a := range alerts {
					t.Row(a.Kind, a.Severity, a.Message)
				}
				fmt.Println(t.String())
			}
		},
	}
	c.Flags().BoolVar(&jsonOut, "json", false, "output as JSON")
	return c
}

// detectAlerts scans sessions for alert conditions.
func detectAlerts(ss []model.Session) []model.AlertItem {
	var alerts []model.AlertItem
	now := time.Now()
	cfg := config.Global()

	// Budget alerts.
	todayCost := 0.0
	monthCost := 0.0
	todayStart := model.DayStart(now)
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	for _, s := range ss {
		cost, _ := report.SessionCost(&s)
		if s.LastActivityAt.After(todayStart) {
			todayCost += cost
		}
		if s.LastActivityAt.After(monthStart) {
			monthCost += cost
		}
	}
	if cfg.BudgetDaily > 0 && todayCost >= cfg.BudgetDaily {
		alerts = append(alerts, model.AlertItem{
			Kind:     "budget",
			Severity: "critical",
			Message:  fmt.Sprintf("Daily budget exceeded: $%.2f / $%.2f", todayCost, cfg.BudgetDaily),
		})
	} else if cfg.BudgetDaily > 0 && todayCost >= cfg.BudgetDaily*0.8 {
		alerts = append(alerts, model.AlertItem{
			Kind:     "budget",
			Severity: "warning",
			Message:  fmt.Sprintf("Approaching daily budget: $%.2f / $%.2f", todayCost, cfg.BudgetDaily),
		})
	}
	if cfg.BudgetMonthly > 0 && monthCost >= cfg.BudgetMonthly {
		alerts = append(alerts, model.AlertItem{
			Kind:     "budget",
			Severity: "critical",
			Message:  fmt.Sprintf("Monthly budget exceeded: $%.2f / $%.2f", monthCost, cfg.BudgetMonthly),
		})
	}

	// Idle/ghost session alerts.
	for _, s := range ss {
		age := now.Sub(s.LastActivityAt)
		if age > 2*time.Hour && s.AssistantCount > 0 {
			alerts = append(alerts, model.AlertItem{
				Kind:     "idle",
				Severity: "info",
				Message:  fmt.Sprintf("Session %s idle for %s: %s", s.ID, report.FormatDur(age), s.Title),
			})
		}
		if s.AssistantCount == 0 && age > 24*time.Hour {
			alerts = append(alerts, model.AlertItem{
				Kind:     "ghost",
				Severity: "info",
				Message:  fmt.Sprintf("Ghost session %s (no activity): %s", s.ID, s.Title),
			})
		}
	}

	return alerts
}
