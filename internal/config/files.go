package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/yakisoba0728/PgBase/pgbase"
)

func loadFiles(lookup func(string) (string, bool), options *pgbase.Options) error {
	driver, _ := value(lookup, "PGBASE_FILES_DRIVER")
	files := pgbase.FileOptions{Driver: driver}
	files.LocalDirectory, _ = value(lookup, "PGBASE_FILES_LOCAL_DIRECTORY")
	files.MigrationScratchDirectory, _ = value(lookup, "PGBASE_FILES_MIGRATION_SCRATCH_DIRECTORY")
	files.S3Bucket, _ = value(lookup, "PGBASE_FILES_S3_BUCKET")
	files.S3Region, _ = value(lookup, "PGBASE_FILES_S3_REGION")
	files.S3Endpoint, _ = value(lookup, "PGBASE_FILES_S3_ENDPOINT")
	files.S3AccessKey, _ = value(lookup, "PGBASE_FILES_S3_ACCESS_KEY")
	files.S3SecretKey, _ = value(lookup, "PGBASE_FILES_S3_SECRET_KEY")
	if err := parseSetting(lookup, "PGBASE_FILES_S3_PATH_STYLE", &files.S3UsePathStyle, strconv.ParseBool); err != nil {
		return err
	}
	if err := parseSetting(lookup, "PGBASE_FILES_S3_ALLOW_INSECURE_LOOPBACK", &files.S3AllowInsecureLoopback, strconv.ParseBool); err != nil {
		return err
	}
	if err := parseSetting(lookup, "PGBASE_FILES_MAX_BYTES", &files.MaximumBytes, parseFileLimit); err != nil {
		return err
	}
	if err := parseSetting(lookup, "PGBASE_FILES_MAX_IMAGE_PIXELS", &files.MaximumImagePixels, parseFileLimit); err != nil {
		return err
	}
	var thumbnail int64
	if err := parseSetting(lookup, "PGBASE_FILES_THUMBNAIL_DIMENSION", &thumbnail, parseFileLimit); err != nil {
		return err
	}
	files.ThumbnailDimension = int(thumbnail)
	if err := parseSetting(lookup, "PGBASE_FILES_DOWNLOAD_TOKEN_TTL", &files.DownloadTokenTTL, time.ParseDuration); err != nil {
		return err
	}
	if raw, ok := value(lookup, "PGBASE_FILES_ALLOWED_TYPES"); ok && raw != "" {
		for _, item := range strings.Split(raw, ",") {
			contentType := strings.TrimSpace(item)
			if contentType == "" {
				return fmt.Errorf("PGBASE_FILES_ALLOWED_TYPES: contains an empty type")
			}
			files.AllowedTypes = append(files.AllowedTypes, contentType)
		}
	}
	options.Files = files
	return nil
}

func parseFileLimit(raw string) (int64, error) {
	parsed, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || parsed < 1 {
		return 0, fmt.Errorf("must be a positive integer")
	}
	return parsed, nil
}
