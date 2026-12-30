package migrate

import (
	"errors"
	"testing"

	"github.com/yakisoba0728/PgBase/migrations/system"
)

func TestHistoryInspectionPreservesIssuePrecedenceAndCurrentChecksum(t *testing.T) {
	manifest := []system.Migration{
		{Version: 2, Name: "first", SHA256: [32]byte{2}},
		{Version: 5, Name: "middle", SHA256: [32]byte{5}},
		{Version: 9, Name: "last", SHA256: [32]byte{9}},
	}
	wrong := [32]byte{42}
	for _, tc := range []struct {
		name    string
		ledger  map[int64][]byte
		kind    HistoryIssueKind
		version int64
	}{
		{"unknown before gap", map[int64][]byte{7: wrong[:], 3: wrong[:], 9: wrong[:]}, HistoryIssueUnknownVersion, 3},
		{"gap before later checksum", map[int64][]byte{2: manifest[0].SHA256[:], 9: wrong[:]}, HistoryIssueGap, 5},
		{"early checksum before gap", map[int64][]byte{2: wrong[:], 9: wrong[:]}, HistoryIssueChecksumMismatch, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			history := inspectHistory(manifest, tc.ledger)
			var issue *HistoryIssue
			if !history.state.Dirty || history.state.Version != 9 || history.state.Checksum != wrong ||
				!errors.As(history.cleanError(), &issue) || issue.Kind != tc.kind || issue.Version != tc.version {
				t.Fatalf("state=%+v issue=%v", history.state, history.cleanError())
			}
		})
	}
}

func TestExactTargetUsesLatestLockedObservation(t *testing.T) {
	manifest := []system.Migration{{Version: 2, SHA256: [32]byte{2}}, {Version: 5, SHA256: [32]byte{5}}}
	receipt := UpThroughReceipt{Target: 5}
	target := exactTarget{receipt: &receipt, previousVersion: 2}
	if err := target.check(inspectHistory(manifest, nil)); err == nil {
		t.Fatal("accepted more than one pending migration")
	}
	ledger := map[int64][]byte{2: manifest[0].SHA256[:]}
	if err := target.check(inspectHistory(manifest, ledger)); err != nil || receipt.Before.Version != 2 {
		t.Fatalf("preflight=%+v err=%v", receipt.Before, err)
	}
	ledger[5] = manifest[1].SHA256[:]
	if err := target.check(inspectHistory(manifest, ledger)); err != nil || receipt.Before.Version != 5 || receipt.Before.Checksum != manifest[1].SHA256 {
		t.Fatalf("locked=%+v err=%v", receipt.Before, err)
	}
	ledger[5] = []byte("changed")
	var issue *HistoryIssue
	if err := target.check(inspectHistory(manifest, ledger)); !errors.As(err, &issue) || issue.Kind != HistoryIssueChecksumMismatch || !receipt.Before.Dirty {
		t.Fatalf("changed ledger=%+v err=%v", receipt.Before, err)
	}
}
