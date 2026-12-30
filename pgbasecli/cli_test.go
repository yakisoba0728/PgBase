package pgbasecli_test

import (
	"context"
	"testing"

	"github.com/yakisoba0728/PgBase/pgbasecli"
)

func TestEmbeddedDispatcherPreservesProcessExitCodes(t *testing.T) {
	// An invalid configuration must not affect commands that run offline.
	t.Setenv("PGBASE_DATABASE_URL", "")
	for _, tc := range []struct {
		args []string
		exit int
	}{
		{[]string{"version", "--json"}, 0},
		{[]string{"update", "status", "--state-dir", "relative"}, 1},
		{[]string{"migrate", "status"}, 2},
		{[]string{"unknown"}, 2},
	} {
		if got := pgbasecli.Execute(context.Background(), tc.args); got != tc.exit {
			t.Errorf("Execute(%v) = %d, want %d", tc.args, got, tc.exit)
		}
	}
}
