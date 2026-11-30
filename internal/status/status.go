// Package status formats current integration facts for local frontends.
package status

import (
	"fmt"
	"strings"

	"github.com/kybernata/ky/application"
)

// Lines renders facts without treating a successful report as task completion.
// Callers escape terminal controls and fit lines to their own display.
func Lines(integrations []application.IntegrationStatus) []string {
	lines := []string{"Integration status · current snapshot"}
	if len(integrations) == 0 {
		return append(lines, "No integrations attached.")
	}
	for _, s := range integrations {
		report := "unknown"
		if s.LastReportOK != nil {
			if *s.LastReportOK {
				report = "ok"
			} else {
				report = "failed"
			}
		}
		line := fmt.Sprintf("%s · attached: %t · resume: %s · last report: %s", s.Name, s.Attached, s.Resume, report)
		if s.ReasonCode != "" {
			line += " · " + s.ReasonCode
		}
		if s.Reason != "" {
			line += " · " + strings.ReplaceAll(s.Reason, "\n", " ")
		}
		lines = append(lines, line)
	}
	return lines
}
