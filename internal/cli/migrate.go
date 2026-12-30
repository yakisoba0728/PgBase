package cli

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/migrate"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

func runMigrate(ctx context.Context, args []string, env environment, streams IO) error {
	return runMigrateWithCatalogPreflight(ctx, args, env, streams, schema.PreflightCatalog)
}

func runMigrateWithCatalogPreflight(
	ctx context.Context,
	args []string,
	env environment,
	streams IO,
	preflight func(context.Context, *database.Pool, *schema.Cache) error,
) error {
	invocation, err := parseMigrateInvocation(args)
	if err != nil {
		return configurationError{err: err, message: migrateUsage}
	}
	runtime, err := openDatabase(ctx, env, streams)
	if err != nil {
		return err
	}
	defer runtime.Close()
	if err := runtime.pool.Ping(ctx); err != nil {
		return operationError(runtime.logger, "ping PostgreSQL pool", err)
	}

	stdout := streams.stdout()
	runner := migrate.New(runtime.pool, runtime.logger)
	if invocation.operation == "up" {
		catalogCache := &schema.Cache{}
		if err := preflight(ctx, runtime.pool, catalogCache); err != nil {
			return operationError(runtime.logger, "preflight schema catalog", err)
		}
		var exactReceipt *migrate.UpThroughReceipt
		if invocation.exact {
			receipt, err := runner.UpThrough(ctx, invocation.through)
			if err != nil {
				return operationError(runtime.logger, "apply exact-target system migration", err)
			}
			exactReceipt = &receipt
		} else if err := runner.Up(ctx); err != nil {
			return operationError(runtime.logger, "apply system migrations", err)
		}
		if err := preflight(ctx, runtime.pool, catalogCache); err != nil {
			return operationError(runtime.logger, "preflight schema catalog", err)
		}
		if exactReceipt != nil {
			if err := writeMigrationReceipt(stdout, *exactReceipt); err != nil {
				return operationError(runtime.logger, "write migration receipt", err)
			}
			return nil
		}
	}
	status, err := runner.Status(ctx)
	if err != nil {
		return operationError(runtime.logger, "read system migration status", err)
	}
	_, err = fmt.Fprintf(stdout, "system migrations: current=%d latest=%d dirty=%t\n", status.Current, status.Latest, status.Dirty)
	if err != nil {
		return operationError(runtime.logger, "write migration status", err)
	}
	return nil
}

type migrationReceiptJSON struct {
	ReceiptVersion int                        `json:"receiptVersion"`
	Target         migrationReceiptTarget     `json:"target"`
	Before         migrationReceiptCheckpoint `json:"before"`
	After          migrationReceiptCheckpoint `json:"after"`
}

type migrationReceiptTarget struct {
	Version  int64  `json:"version"`
	Checksum string `json:"checksum"`
}

type migrationReceiptCheckpoint struct {
	Version  int64   `json:"version"`
	Checksum *string `json:"checksum"`
	Dirty    bool    `json:"dirty"`
}

func writeMigrationReceipt(destination io.Writer, receipt migrate.UpThroughReceipt) error {
	after := receiptCheckpoint(receipt.After)
	if after.Checksum == nil {
		return errors.New("exact-target receipt has no target checksum")
	}
	payload, err := json.Marshal(migrationReceiptJSON{
		ReceiptVersion: 1,
		Target: migrationReceiptTarget{
			Version:  receipt.Target,
			Checksum: *after.Checksum,
		},
		Before: receiptCheckpoint(receipt.Before),
		After:  after,
	})
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	written, err := destination.Write(payload)
	if err == nil && written != len(payload) {
		err = io.ErrShortWrite
	}
	return err
}

func receiptCheckpoint(state migrate.HistoryState) migrationReceiptCheckpoint {
	return migrationReceiptCheckpoint{
		Version: state.Version, Checksum: migrationChecksum(state), Dirty: state.Dirty,
	}
}

func migrationChecksum(state migrate.HistoryState) *string {
	if state.Version == 0 {
		return nil
	}
	encoded := hex.EncodeToString(state.Checksum[:])
	return &encoded
}

const migrateUsage = "usage: pgbase migrate status | pgbase migrate up [--through VERSION]"

type migrateInvocation struct {
	operation string
	through   int64
	exact     bool
}

func parseMigrationTarget(raw string) (int64, error) {
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value <= 0 {
		return 0, errors.New("migration target must be a positive integer")
	}
	return value, nil
}

func parseMigrateInvocation(args []string) (migrateInvocation, error) {
	if len(args) == 1 && args[0] == "status" {
		return migrateInvocation{operation: "status"}, nil
	}
	if len(args) == 1 && args[0] == "up" {
		return migrateInvocation{operation: "up"}, nil
	}
	var rawTarget string
	switch {
	case len(args) == 3 && args[0] == "up" && args[1] == "--through":
		rawTarget = args[2]
	case len(args) == 2 && args[0] == "up" && strings.HasPrefix(args[1], "--through="):
		rawTarget = strings.TrimPrefix(args[1], "--through=")
	default:
		return migrateInvocation{}, errors.New("invalid migrate usage")
	}
	through, err := parseMigrationTarget(rawTarget)
	if err != nil {
		return migrateInvocation{}, err
	}
	return migrateInvocation{operation: "up", through: through, exact: true}, nil
}
