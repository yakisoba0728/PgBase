// Package doctor performs read-only pgBase consistency diagnostics.
package doctor

// SeverityWarning marks an advisory finding that leaves Report.OK unchanged.
const SeverityWarning = "warning"

// Finding identifies one detected consistency problem without exposing
// connection details or SQL diagnostics.
type Finding struct {
	Severity string `json:"severity"`
	Code     string `json:"code"`
	Message  string `json:"message"`
}

type Report struct {
	OK       bool      `json:"ok"`
	Findings []Finding `json:"findings"`
}

// MarkIncomplete preserves the collected findings and puts a final error
// after them so consumers can distinguish a partial report from a full run.
func (report *Report) MarkIncomplete() {
	report.Findings = append(report.Findings, finding("diagnostic_failed", "Database diagnostics could not be completed"))
	report.OK = false
}

func finding(code, message string) Finding {
	return Finding{Severity: "error", Code: code, Message: message}
}

func warning(code, message string) Finding {
	return Finding{Severity: SeverityWarning, Code: code, Message: message}
}

// appendUniqueFinding records each code once. Finding
// codes name no collection, field or object, so a second copy tells an operator
// nothing and only grows the payload a badly drifted database produces.
func appendUniqueFinding(report *Report, code, message string) {
	for _, existing := range report.Findings {
		if existing.Code == code {
			return
		}
	}
	report.Findings = append(report.Findings, finding(code, message))
}
