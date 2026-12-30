package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/yakisoba0728/PgBase/internal/durablefile"
)

func encodeManifest(manifest Manifest) ([]byte, error) {
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(encoded, '\n'), nil
}

func decodeManifest(encoded []byte) (Manifest, error) {
	var manifest Manifest
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil || manifest.Format != FormatVersion || manifest.PostgreSQLMajor < 10 || manifest.Database.Path != "database.dump" {
		return Manifest{}, errors.New("invalid backup manifest")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return Manifest{}, errors.New("invalid backup manifest")
	}
	return manifest, nil
}

func checksum(ctx context.Context, path, name string) (File, error) {
	return copyFileChecksum(ctx, io.Discard, path, name)
}

func copyFileChecksum(ctx context.Context, destination io.Writer, path, name string) (result File, resultErr error) {
	f, err := os.Open(path)
	if err != nil {
		return File{}, err
	}
	defer func() { resultErr = errors.Join(resultErr, f.Close()) }()
	return copyChecksum(ctx, destination, f, name)
}

func copyChecksum(ctx context.Context, destination io.Writer, source io.Reader, name string) (File, error) {
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(destination, h), durablefile.ContextReader(ctx, source))
	return File{Path: name, Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}, err
}

func cleanRelative(name string) (string, error) {
	if name == "" || name == "." || strings.HasPrefix(name, "/") || filepath.IsAbs(name) || strings.ContainsRune(name, '\\') {
		return "", errors.New("invalid backup path")
	}
	clean := filepath.Clean(filepath.FromSlash(name))
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || filepath.ToSlash(clean) != name {
		return "", errors.New("invalid backup path")
	}
	return clean, nil
}

func safeTree(ctx context.Context, root string) ([]File, error) {
	result := []File{}
	err := walkBackupFiles(ctx, root, func(path, name string) error {
		item, err := checksum(ctx, path, name)
		if err == nil {
			result = append(result, item)
		}
		return err
	})
	sort.Slice(result, func(i, j int) bool { return result[i].Path < result[j].Path })
	return result, err
}

func walkBackupFiles(ctx context.Context, root string, visit func(path, name string) error) error {
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("file source must be a real directory")
	}
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return errors.New("file tree contains a symlink")
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return errors.New("file tree contains a non-regular file")
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(relative)
		if _, err = cleanRelative(name); err != nil {
			return err
		}
		return visit(path, name)
	})
}

// Verify validates a backup using a non-cancelable background context.
// Operations that already have a context should call VerifyContext.
func Verify(directory string) (Manifest, error) {
	return VerifyContext(context.Background(), directory)
}

// VerifyContext validates the manifest, hashes every artifact, and rejects
// extra files while honoring cancellation throughout potentially large trees.
func VerifyContext(ctx context.Context, directory string) (Manifest, error) {
	manifest, _, artifacts, err := readBackupLayout(ctx, directory)
	if err != nil {
		return Manifest{}, err
	}
	for _, entry := range artifacts {
		if err := copyVerifiedArtifact(ctx, io.Discard, directory, entry); err != nil {
			return Manifest{}, err
		}
	}
	return manifest, nil
}

// Verification and packing hash the exact bytes delivered to the destination.
func copyVerifiedArtifact(ctx context.Context, destination io.Writer, directory string, entry File) error {
	actual, err := copyFileChecksum(ctx, destination, filepath.Join(directory, filepath.FromSlash(entry.Path)), entry.Path)
	if err != nil {
		return err
	}
	if actual != entry {
		return errors.New("backup artifact hash mismatch")
	}
	return nil
}

// readBackupLayout validates the inventory without reading file contents.
// The artifact paths it returns are relative to the archive root.
func readBackupLayout(ctx context.Context, directory string) (Manifest, []byte, []File, error) {
	var manifest Manifest
	if err := ctx.Err(); err != nil {
		return manifest, nil, nil, err
	}
	root, err := os.Lstat(directory)
	if err != nil || !root.IsDir() || root.Mode()&os.ModeSymlink != 0 {
		return manifest, nil, nil, errors.New("backup must be a real directory")
	}
	manifestPath := filepath.Join(directory, "manifest.json")
	manifestInfo, err := os.Lstat(manifestPath)
	if err != nil || !manifestInfo.Mode().IsRegular() || manifestInfo.Mode()&os.ModeSymlink != 0 || manifestInfo.Size() > maximumManifestBytes {
		return manifest, nil, nil, errors.New("missing or unsafe backup manifest")
	}
	encoded, err := os.ReadFile(manifestPath)
	if err != nil {
		return manifest, nil, nil, err
	}
	manifest, err = decodeManifest(encoded)
	if err != nil {
		return Manifest{}, nil, nil, err
	}
	expected := make(map[string]struct{}, len(manifest.Files))
	artifacts := append([]File{manifest.Database}, manifest.Files...)
	for index, entry := range artifacts {
		if err := ctx.Err(); err != nil {
			return Manifest{}, nil, nil, err
		}
		_, err := cleanRelative(entry.Path)
		digest, digestErr := hex.DecodeString(entry.SHA256)
		if err != nil || entry.Size < 0 || digestErr != nil || len(digest) != sha256.Size {
			return Manifest{}, nil, nil, errors.New("invalid backup manifest")
		}
		if index > 0 {
			if _, duplicate := expected[entry.Path]; duplicate {
				return Manifest{}, nil, nil, errors.New("duplicate backup path")
			}
			if index > 1 && manifest.Files[index-2].Path > entry.Path {
				return Manifest{}, nil, nil, errors.New("backup file inventory mismatch")
			}
			expected[entry.Path] = struct{}{}
			artifacts[index].Path = "files/" + entry.Path
		}
		path := filepath.Join(directory, filepath.FromSlash(artifacts[index].Path))
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return Manifest{}, nil, nil, errors.New("missing or unsafe backup artifact")
		}
		if info.Size() != entry.Size {
			return Manifest{}, nil, nil, errors.New("backup artifact size mismatch")
		}
	}
	err = walkBackupFiles(ctx, filepath.Join(directory, "files"), func(_ string, name string) error {
		if _, present := expected[name]; !present {
			return errors.New("backup file inventory mismatch")
		}
		delete(expected, name)
		return nil
	})
	if err != nil {
		return Manifest{}, nil, nil, err
	}
	if len(expected) != 0 {
		return Manifest{}, nil, nil, errors.New("backup file inventory mismatch")
	}
	return manifest, encoded, artifacts, nil
}
