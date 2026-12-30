package selfupdate

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

const probeLimit = 64 << 10

func sameBuild(left, right Build) bool {
	return left.Version == right.Version && left.Commit == right.Commit && left.GOOS == right.GOOS && left.GOARCH == right.GOARCH &&
		left.SchemaMin == right.SchemaMin && left.SchemaMax == right.SchemaMax
}

// ProbeBinary executes only the requested path's network-free version command.
func ProbeBinary(ctx context.Context, path string) (Build, error) {
	probeContext, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	command := exec.CommandContext(probeContext, path, "version", "--json")
	stdout := &limitedBuffer{limit: probeLimit}
	command.Stdout, command.Stderr = stdout, io.Discard
	if err := command.Run(); err != nil || stdout.exceeded {
		return Build{}, ErrProbeFailed
	}
	decoder := json.NewDecoder(strings.NewReader(stdout.String()))
	decoder.DisallowUnknownFields()
	var build Build
	if err := decoder.Decode(&build); err != nil || decoder.Decode(&struct{}{}) != io.EOF || !validBuild(build) {
		return Build{}, ErrProbeFailed
	}
	return build, nil
}

func validBuild(build Build) bool {
	if build.Version == "dev" && build.Commit == "unknown" {
		return validIdentifier(build.GOOS) && validIdentifier(build.GOARCH)
	}
	return validVersion(build.Version) && validCommit(build.Commit) && validIdentifier(build.GOOS) && validIdentifier(build.GOARCH)
}

type limitedBuffer struct {
	bytes    []byte
	limit    int
	exceeded bool
}

func (b *limitedBuffer) Write(value []byte) (int, error) {
	if len(b.bytes)+len(value) > b.limit {
		b.exceeded = true
		return 0, fmt.Errorf("probe output exceeded limit")
	}
	b.bytes = append(b.bytes, value...)
	return len(value), nil
}
func (b *limitedBuffer) String() string { return string(b.bytes) }
