package backup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

type failingS3Client struct {
	puts, deletes []string
	failMetadata  bool
	failArchive   bool
}

type receiptS3Client struct {
	objects  map[string]string
	metadata map[string]map[string]string
	deletes  []string
	gets     []string
	heads    []string
}

func (*receiptS3Client) PutObject(context.Context, *s3.PutObjectInput, ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	return nil, errors.New("unused")
}
func (c *receiptS3Client) GetObject(_ context.Context, input *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	c.gets = append(c.gets, aws.ToString(input.Key))
	value, ok := c.objects[aws.ToString(input.Key)]
	if !ok {
		return nil, ErrNotFound
	}
	return &s3.GetObjectOutput{Body: io.NopCloser(strings.NewReader(value)), Metadata: c.metadata[aws.ToString(input.Key)]}, nil
}
func (c *receiptS3Client) HeadObject(_ context.Context, input *s3.HeadObjectInput, _ ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	c.heads = append(c.heads, aws.ToString(input.Key))
	value, ok := c.objects[aws.ToString(input.Key)]
	if !ok {
		return nil, &smithy.GenericAPIError{Code: "NotFound", Message: "Not Found"}
	}
	return &s3.HeadObjectOutput{ContentLength: aws.Int64(int64(len(value))), Metadata: c.metadata[aws.ToString(input.Key)]}, nil
}
func (c *receiptS3Client) DeleteObject(_ context.Context, input *s3.DeleteObjectInput, _ ...func(*s3.Options)) (*s3.DeleteObjectOutput, error) {
	c.deletes = append(c.deletes, aws.ToString(input.Key))
	return &s3.DeleteObjectOutput{}, nil
}

func TestS3DiscardRequiresArchiveOwnershipMarker(t *testing.T) {
	id := "019551d0-e9c0-7000-8000-000000000001"
	archiveKey := id + ".tar.gz"
	client := &receiptS3Client{objects: map[string]string{archiveKey: "foreign"}, metadata: map[string]map[string]string{}}
	repository := &S3Repository{bucket: "bucket", client: client}
	if err := repository.Discard(context.Background(), id); !errors.Is(err, ErrStorageConflict) {
		t.Fatalf("foreign archive discard=%v", err)
	}
	if len(client.deletes) != 0 {
		t.Fatalf("foreign archive deleted: %v", client.deletes)
	}
	client.metadata[archiveKey] = map[string]string{"pgbase-format": s3StorageFormat, "pgbase-id": id}
	client.objects[id+".json"] = `{}`
	if err := repository.Discard(context.Background(), id); err != nil {
		t.Fatalf("owned archive discard=%v", err)
	}
	if len(client.deletes) != 1 || client.deletes[0] != archiveKey {
		t.Fatalf("owned archive with foreign metadata deletes=%v", client.deletes)
	}
	client.objects[id+".json"] = `{"id":"` + id + `","storageFormat":"pgbase-backup-v1","size":1,"sha256":"0000000000000000000000000000000000000000000000000000000000000000"}`
	if err := repository.Discard(context.Background(), id); err != nil {
		t.Fatalf("owned pair discard=%v", err)
	}
	if len(client.deletes) != 3 {
		t.Fatalf("owned pair deletes=%v", client.deletes)
	}
}
func (c *receiptS3Client) ListObjectsV2(context.Context, *s3.ListObjectsV2Input, ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	contents := make([]types.Object, 0, len(c.objects))
	for key := range c.objects {
		contents = append(contents, types.Object{Key: aws.String(key)})
	}
	return &s3.ListObjectsV2Output{Contents: contents}, nil
}

func (c *failingS3Client) PutObject(_ context.Context, input *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	key := *input.Key
	c.puts = append(c.puts, key)
	if c.failArchive && strings.HasSuffix(key, ".tar.gz") {
		return nil, errors.New("precondition failed")
	}
	_, _ = io.Copy(io.Discard, input.Body)
	if c.failMetadata && key[len(key)-5:] == ".json" {
		return nil, errors.New("metadata failed")
	}
	return &s3.PutObjectOutput{}, nil
}
func (c *failingS3Client) GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	return nil, errors.New("unused")
}
func (c *failingS3Client) HeadObject(context.Context, *s3.HeadObjectInput, ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	return nil, errors.New("unused")
}
func (c *failingS3Client) DeleteObject(_ context.Context, input *s3.DeleteObjectInput, _ ...func(*s3.Options)) (*s3.DeleteObjectOutput, error) {
	c.deletes = append(c.deletes, *input.Key)
	return &s3.DeleteObjectOutput{}, nil
}
func (c *failingS3Client) ListObjectsV2(context.Context, *s3.ListObjectsV2Input, ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	return nil, errors.New("unused")
}

func TestS3PublishWritesMetadataLastAndRetainsArchiveOnFailure(t *testing.T) {
	client := &failingS3Client{failMetadata: true}
	repository := &S3Repository{bucket: "bucket", prefix: "backups", client: client}
	entry := Entry{ID: "019551d0-e9c0-7000-8000-000000000001"}
	if err := repository.Publish(context.Background(), entry, bytes.NewReader([]byte("archive"))); err == nil {
		t.Fatal("metadata failure accepted")
	}
	if len(client.puts) != 2 || client.puts[0] != "backups/"+entry.ID+".tar.gz" || client.puts[1] != "backups/"+entry.ID+".json" {
		t.Fatalf("put order=%v", client.puts)
	}
	if len(client.deletes) != 0 {
		t.Fatalf("cleanup deletes=%v", client.deletes)
	}
}

func TestS3PublishDoesNotDeleteExistingPairAfterArchiveConflict(t *testing.T) {
	client := &failingS3Client{failArchive: true}
	repository := &S3Repository{bucket: "bucket", prefix: "backups", client: client}
	entry := Entry{ID: "019551d0-e9c0-7000-8000-000000000001"}
	if err := repository.Publish(context.Background(), entry, bytes.NewReader(nil)); err == nil {
		t.Fatal("archive conflict accepted")
	}
	if len(client.deletes) != 0 {
		t.Fatalf("existing objects deleted: %v", client.deletes)
	}
}

func TestVerifiedReaderRejectsArchiveDigestMismatch(t *testing.T) {
	reader := newVerifiedReadCloser(io.NopCloser(bytes.NewReader([]byte("tampered"))), Entry{Size: 8, SHA256: "0000000000000000000000000000000000000000000000000000000000000000"})
	if _, err := io.ReadAll(reader); err == nil {
		t.Fatal("tampered archive accepted")
	}
}

func TestS3ReceiptOwnershipAndCorruptionAreDistinguished(t *testing.T) {
	id := "019551d0-e9c0-7000-8000-000000000001"
	key := id + ".json"
	repository := &S3Repository{bucket: "bucket", client: &receiptS3Client{objects: map[string]string{key: `{}`}}}
	if _, err := repository.Get(context.Background(), id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign JSON receipt=%v", err)
	}
	repository.client = &receiptS3Client{objects: map[string]string{key: `{"storageFormat":"pgbase-backup-v1"} trailing`}}
	if _, err := repository.Get(context.Background(), id); !errors.Is(err, ErrInvalidStorage) {
		t.Fatalf("trailing owned receipt=%v", err)
	}
	repository.client = &receiptS3Client{objects: map[string]string{key: `{"id":"` + id + `","storageFormat":"pgbase-backup-v1","size":1,"sha256":"short"}`}}
	if _, err := repository.List(context.Background()); !errors.Is(err, ErrInvalidStorage) {
		t.Fatalf("corrupt owned receipt list=%v", err)
	}
}

func TestS3ListAndDiscardCheckArchivesWithoutDownloadingThem(t *testing.T) {
	id, missing := "019551d0-e9c0-7000-8000-000000000001", "019551d0-e9c0-7000-8000-000000000002"
	receipt := func(id string) string {
		return `{"id":"` + id + `","storageFormat":"pgbase-backup-v1","size":7,"sha256":"0000000000000000000000000000000000000000000000000000000000000000"}`
	}
	client := &receiptS3Client{
		objects:  map[string]string{"backups/" + id + ".json": receipt(id), "backups/" + id + ".tar.gz": "archive", "backups/" + missing + ".json": receipt(missing)},
		metadata: map[string]map[string]string{"backups/" + id + ".tar.gz": {"pgbase-format": s3StorageFormat, "pgbase-id": id}},
	}
	repository := &S3Repository{bucket: "bucket", prefix: "backups", client: client}
	entries, err := repository.List(context.Background())
	if err != nil || len(entries) != 1 || entries[0].ID != id {
		t.Fatalf("list=%v err=%v", entries, err)
	}
	if err := repository.Discard(context.Background(), missing); err != nil {
		t.Fatalf("discard without archive=%v", err)
	}
	if err := repository.Discard(context.Background(), id); err != nil {
		t.Fatalf("owned discard=%v", err)
	}
	for _, key := range client.gets {
		if strings.HasSuffix(key, ".tar.gz") {
			t.Fatalf("archive body requested for %s; gets=%v", key, client.gets)
		}
	}
	if len(client.heads) != 4 {
		t.Fatalf("archive HEAD requests=%v", client.heads)
	}
	if len(client.deletes) != 2 {
		t.Fatalf("deletes=%v", client.deletes)
	}
}

func TestS3ListExcludesProbeReceiptsBeforeCheckingArchives(t *testing.T) {
	id := "019551d0-e9c0-7000-8000-000000000001"
	client := &receiptS3Client{objects: map[string]string{
		id + ".json":   `{"id":"` + id + `","storageFormat":"pgbase-backup-v1","storageProbe":"attempt","size":5,"sha256":"0000000000000000000000000000000000000000000000000000000000000000"}`,
		id + ".tar.gz": "probe",
	}}
	repository := &S3Repository{bucket: "bucket", client: client}
	if stored, err := repository.Get(t.Context(), id); err != nil || stored.StorageProbe != "attempt" {
		t.Fatalf("probe receipt for cleanup = %+v, %v", stored, err)
	}
	if entries, err := repository.List(t.Context()); err != nil || len(entries) != 0 || len(client.heads) != 0 {
		t.Fatalf("listed = %+v, err = %v, HEAD requests = %v", entries, err, client.heads)
	}
}

func TestS3ProbeCleanupRequiresBodyAndOwnershipMetadata(t *testing.T) {
	id := "019551d0-e9c0-7000-8000-000000000001"
	entry := Entry{ID: id, StorageProbe: "attempt"}
	body := []byte(storageProbeBody + ":" + entry.StorageProbe)
	archive := id + ".tar.gz"
	client := &receiptS3Client{
		objects:  map[string]string{archive: string(body), id + ".json": `{}`},
		metadata: map[string]map[string]string{},
	}
	repository := &S3Repository{bucket: "bucket", client: client}
	discardRepositoryProbe(t.Context(), repository, entry, body)
	if len(client.deletes) != 0 {
		t.Fatalf("unmarked archive removed: %v", client.deletes)
	}
	client.metadata[archive] = map[string]string{"pgbase-format": s3StorageFormat, "pgbase-id": id}
	client.objects[archive] = "another probe"
	discardRepositoryProbe(t.Context(), repository, entry, body)
	if len(client.deletes) != 0 {
		t.Fatalf("another writer's archive removed: %v", client.deletes)
	}
	client.objects[archive] = string(body)
	discardRepositoryProbe(t.Context(), repository, entry, body)
	if len(client.deletes) != 1 || client.deletes[0] != archive {
		t.Fatalf("owned probe archive with unrelated receipt: %v", client.deletes)
	}
}
