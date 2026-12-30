package doctor

import (
	"context"
	"fmt"

	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

// ValidateRequiredPhysicalSchema verifies every planner-owned object while
// allowing unrelated user objects. It is intended for the pre-commit check of
// a user-authored migration, where the transaction can still be rolled back.
func ValidateRequiredPhysicalSchema(ctx context.Context, db database.DBTX, manifest schema.ExpectedPhysicalSchema) error {
	snapshot, err := readPhysicalSnapshot(ctx, db, manifest.ManagedNamespaces())
	if err != nil {
		return err
	}
	report := Report{Findings: []Finding{}}
	compareRequiredPhysicalSchema(manifest, snapshot, nil, &report)
	if len(report.Findings) != 0 {
		return fmt.Errorf("managed physical schema is inconsistent: %s", report.Findings[0].Code)
	}
	return nil
}
