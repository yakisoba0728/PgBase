package doctor

import (
	"testing"

	"github.com/yakisoba0728/PgBase/internal/schema"
)

func TestRequiredComparisonLeavesExtraTablesForDoctor(t *testing.T) {
	snapshot := physicalSnapshot{tables: map[schema.PhysicalObjectRef]schema.TableSpec{
		tableRef("app", "local_data"): {Namespace: "app", Name: "local_data"},
	}}
	var report Report
	comparison := compareRequiredPhysicalSchema(schema.ExpectedPhysicalSchema{}, snapshot, nil, &report)
	if len(report.Findings) != 0 {
		t.Fatalf("extra user table rejected by migration check: %+v", report.Findings)
	}
	comparison.reportOrphans()
	if len(report.Findings) != 1 || report.Findings[0].Code != "collection_table_orphaned" {
		t.Fatalf("doctor findings = %+v", report.Findings)
	}
}

func TestLegacyShapesAreScopedToTableAndClaimedOnce(t *testing.T) {
	index := schema.IndexSpec{Namespace: "app", Table: "items", Name: "current_index", Method: "btree"}
	constraint := schema.ConstraintSpec{Namespace: "app", Table: "items", Name: "current_pk", Kind: "p", Columns: []string{"id"}}
	indexes := map[schema.PhysicalObjectRef]schema.IndexSpec{}
	constraints := map[schema.PhysicalObjectRef]schema.ConstraintSpec{}
	for _, location := range [][2]string{{"app", "items"}, {"other", "items"}, {"app", "other"}} {
		i, c := index, constraint
		i.Namespace, i.Table, i.Name = location[0], location[1], "legacy_index"
		c.Namespace, c.Table, c.Name = location[0], location[1], "legacy_pk"
		indexes[indexRef(i.Namespace, i.Table, i.Name)] = i
		constraints[constraintRef(c.Namespace, c.Table, c.Name)] = c
	}
	var report Report
	comparison := compareRequiredPhysicalSchema(schema.ExpectedPhysicalSchema{}, physicalSnapshot{
		indexes: indexes, constraints: constraints,
	}, nil, &report)
	comparison.compareIndexes([]schema.IndexSpec{index})
	comparison.compareConstraints([]schema.ConstraintSpec{constraint})
	if len(report.Findings) != 0 || len(comparison.matched) != 2 {
		t.Fatalf("expected two legacy matches, got %+v and findings %+v", comparison.matched, report.Findings)
	}
	index.Name, constraint.Name = "second_index", "second_pk"
	comparison.compareIndexes([]schema.IndexSpec{index})
	comparison.compareConstraints([]schema.ConstraintSpec{constraint})
	if len(report.Findings) != 2 || report.Findings[0].Code != "collection_index_missing" ||
		report.Findings[1].Code != "collection_primary_key_missing" {
		t.Fatalf("an existing or unrelated shape satisfied another object: %+v", report.Findings)
	}
}

func TestNamedMismatchClaimsObjectWithoutOrphanFinding(t *testing.T) {
	ref := tableRef("app", "items")
	var report Report
	comparison := compareRequiredPhysicalSchema(schema.ExpectedPhysicalSchema{}, physicalSnapshot{
		tables: map[schema.PhysicalObjectRef]schema.TableSpec{ref: {Namespace: "app", Name: "items", Kind: "v"}},
	}, nil, &report)
	comparison.compareTables([]schema.TableSpec{{Namespace: "app", Name: "items", Kind: "r"}})
	comparison.reportOrphans()
	if len(report.Findings) != 1 || report.Findings[0].Code != "collection_table_missing" {
		t.Fatalf("wrong-kind table findings = %+v", report.Findings)
	}
}

func TestIncompleteReportPreservesAdvisoriesAndMarksFailureLast(t *testing.T) {
	report := Report{OK: true, Findings: []Finding{warning("first", "advisory")}}
	report.MarkIncomplete()
	if report.OK || len(report.Findings) != 2 || report.Findings[0].Code != "first" ||
		report.Findings[1].Code != "diagnostic_failed" || report.Findings[1].Severity != "error" {
		t.Fatalf("incomplete report = %+v", report)
	}
}
