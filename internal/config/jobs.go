package config

import (
	"strconv"

	"github.com/yakisoba0728/PgBase/pgbase"
)

func loadJobs(lookup func(string) (string, bool), opts *pgbase.Options) error {
	return parseSetting(lookup, "PGBASE_JOBS_ENABLED", &opts.JobsEnabled, strconv.ParseBool)
}
