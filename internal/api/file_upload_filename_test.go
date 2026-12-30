package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"testing"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/filestore"
	"github.com/yakisoba0728/PgBase/internal/identity"
)

type uploadFilenameFiles struct {
	FileService
	filename string
}

func (*uploadFilenameFiles) CollectionID(context.Context, string) (uuid.UUID, error) {
	return uuid.New(), nil
}

func (f *uploadFilenameFiles) Upload(_ context.Context, _ identity.Subject, upload filestore.Upload) (filestore.File, error) {
	f.filename = upload.Filename
	return filestore.File{ID: uuid.New(), Filename: upload.Filename}, nil
}

func (f *uploadFilenameFiles) Stage(_ context.Context, _ identity.Subject, upload filestore.Upload) (filestore.StagedFile, error) {
	f.filename = upload.Filename
	return filestore.StagedFile{}, nil
}

func TestManagedUploadUsesClientFilename(t *testing.T) {
	admin := validSession().Administrator
	for _, test := range []struct{ name, supplied, want string }{
		{"drive", `C:\fakepath\한글 보고서.txt`, "한글 보고서.txt"},
		{"drive-relative", "C:보고서.txt", "보고서.txt"},
		{"drive-relative-lowercase", "d:notes.txt", "notes.txt"},
		{"drive-only", "C:", ""},
		{"unc", `\\server\share\notes\메모.txt`, "메모.txt"},
		{"mixed", `C:\자료/하위\원본.txt`, "원본.txt"},
		{"posix", "/tmp/공유 파일.txt", "공유 파일.txt"},
		{"plain", "표 50% +.txt", "표 50% +.txt"},
		{"missing-windows-leaf", `C:\folder\`, ""},
		{"missing-posix-leaf", "/folder/", ""},
	} {
		for _, mode := range []string{"single", "batch"} {
			t.Run(mode+"/"+test.name, func(t *testing.T) {
				var body bytes.Buffer
				writer := multipart.NewWriter(&body)
				if mode == "batch" {
					if err := writer.WriteField("requests", `{"requests":[{"method":"POST","url":"/api/v1/collections/posts/records","body":{"attachment":{"$file":"file"}}}]}`); err != nil {
						t.Fatal(err)
					}
				}
				part, err := writer.CreatePart(textproto.MIMEHeader{
					"Content-Disposition": {multipart.FileContentDisposition("file", test.supplied)},
					"Content-Type":        {"text/plain"},
				})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := io.WriteString(part, "x"); err != nil {
					t.Fatal(err)
				}
				if err := writer.Close(); err != nil {
					t.Fatal(err)
				}
				request := httptest.NewRequest(http.MethodPost, "/api/admin/collections/posts", &body)
				request.Header.Set("Content-Type", writer.FormDataContentType())
				files := &uploadFilenameFiles{}
				if mode == "batch" {
					_, err := (recordEndpoints{files: files}).decodeBatch(request, identity.Subject{Kind: identity.Administrator, ID: admin.ID}, namedStagedFiles{})
					if (err != nil) != (test.want == "") {
						t.Fatalf("decodeBatch error=%v", err)
					}
				} else {
					request = request.WithContext(context.WithValue(request.Context(), adminPrincipalKey{}, AdminPrincipal{Administrator: admin}))
					request.SetPathValue("collection", "posts")
					request.SetPathValue("id", uuid.NewString())
					request.SetPathValue("field", "attachment")
					digest := sha256.Sum256([]byte("x"))
					request.Header.Set("X-PgBase-File-Size", "1")
					request.Header.Set("X-PgBase-File-SHA256", hex.EncodeToString(digest[:]))
					response := httptest.NewRecorder()
					(fileEndpoints{service: files, administrator: true}).upload(response, request)
					status := http.StatusCreated
					if test.want == "" {
						status = http.StatusBadRequest
					}
					if response.Code != status {
						t.Fatalf("status=%d body=%s", response.Code, response.Body)
					}
				}
				if files.filename != test.want {
					t.Fatalf("filename=%q want %q", files.filename, test.want)
				}
			})
		}
	}
}
