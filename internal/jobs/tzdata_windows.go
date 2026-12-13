//go:build windows

package jobs

// Standalone Windows installations have neither an IANA zoneinfo directory
// nor the Go toolchain's zoneinfo.zip for calendar schedules.
import _ "time/tzdata"
