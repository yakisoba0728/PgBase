//go:build windows

package backup

import "os"

// FlushFileBuffers requires a handle with write access on Windows.
const syncOpenFlag = os.O_RDWR
