package backup

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/yakisoba0728/PgBase/internal/durablefile"
)

type identifiedRepository interface{ RepositoryIdentity() string }
type repositoryIdentity struct {
	Identity string `json:"identity"`
}

func ensureRepositoryIdentity(directory string, repository Repository) error {
	identified, ok := repository.(identifiedRepository)
	if !ok {
		return nil
	}
	path := filepath.Join(directory, "repository.json")
	want := repositoryIdentity{Identity: identified.RepositoryIdentity()}
	if err := want.check(path); !os.IsNotExist(err) {
		return err
	}
	return want.initialize(path)
}

func (want repositoryIdentity) check(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var stored repositoryIdentity
	if json.Unmarshal(raw, &stored) != nil || stored != want {
		return errors.New("backup repository configuration differs from the durable workspace")
	}
	return nil
}

func (want repositoryIdentity) initialize(path string) error {
	if want.Identity != "local" {
		matches, err := receiptPaths(filepath.Dir(path), ".json")
		if err != nil {
			return err
		}
		for _, match := range matches {
			if match != path {
				// The winner may already have written its first job between
				// our initial identity lookup and this directory scan.
				if err := want.check(path); !os.IsNotExist(err) {
					return err
				}
				return errors.New("backup repository cannot change while the durable workspace contains backups or jobs")
			}
		}
	}
	err := writeReceipt(path, want, durablefile.PublishExclusive)
	if errors.Is(err, os.ErrExist) {
		// A concurrent initializer won. Accept it only for this repository.
		return want.check(path)
	}
	return err
}
