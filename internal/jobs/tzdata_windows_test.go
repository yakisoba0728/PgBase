//go:build windows

package jobs

import (
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestCalendarScheduleWithoutWindowsGoInstallation(t *testing.T) {
	if os.Getenv("PGBASE_TEST_NO_ZONEINFO") != "1" {
		// The runtime reads GOROOT from the process's initial environment.
		empty := t.TempDir()
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$")
		cmd.Env = append(os.Environ(), "GOROOT="+empty, "ZONEINFO="+empty, "PGBASE_TEST_NO_ZONEINFO=1")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("schedule without external zoneinfo: %v\n%s", err, output)
		}
		return
	}

	schedule, err := ParseScheduleInLocation("30 9 * * *", "Asia/Seoul")
	if err != nil {
		t.Fatal(err)
	}
	after := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if got, want := schedule.Next(after), after.Add(30*time.Minute); !got.Equal(want) {
		t.Fatalf("Seoul next = %s, want %s", got, want)
	}
}
