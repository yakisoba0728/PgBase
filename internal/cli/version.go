package cli

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/yakisoba0728/PgBase/internal/buildinfo"
)

const versionUsage = "usage: pgbase version --json"

// The updater probes this command without network or database access.
func runVersion(_ context.Context, args []string, _ environment, streams IO) error {
	flags := commandFlags("version")
	jsonOutput := flags.Bool("json", false, "")
	if !parseFlagsOnly(flags, args) || !*jsonOutput {
		return configurationError{err: errors.New("invalid version usage"), message: versionUsage}
	}
	return json.NewEncoder(streams.stdout()).Encode(buildinfo.Current())
}
