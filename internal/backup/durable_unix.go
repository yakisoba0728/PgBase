//go:build !windows

package backup

import "os"

// POSIX fsync needs no write access. pg_dump may leave its output read-only.
const syncOpenFlag = os.O_RDONLY
