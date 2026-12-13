package api

import (
	"context"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/filestore"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/userauth"
)

type transformedDownloadFiles struct {
	FileService
	file filestore.File
	body string
}

func (*transformedDownloadFiles) SupportsRanges() bool { return true }

type legacyPublicDownloadFiles struct {
	FileService
	file filestore.File
	body string
}

type interruptedVariantFiles struct{ FileService }

func (interruptedVariantFiles) OpenPublic(context.Context, uuid.UUID, filestore.Variant) (filestore.File, io.ReadCloser, error) {
	return filestore.File{Filename: "variant.png"}, io.NopCloser(&interruptedVariantReader{Reader: strings.NewReader("image")}), nil
}

type interruptedVariantReader struct {
	io.Reader
	interrupted bool
}

func (r *interruptedVariantReader) Read(buffer []byte) (int, error) {
	if !r.interrupted {
		r.interrupted = true
		return 0, io.ErrUnexpectedEOF
	}
	return r.Reader.Read(buffer)
}

func TestDownloadDoesNotSwallowVariantPrefixReadError(t *testing.T) {
	server := httptest.NewServer(mustRouter(t, Dependencies{Files: interruptedVariantFiles{}, MaximumFileUploadBytes: 1024}))
	t.Cleanup(server.Close)
	response, err := server.Client().Get(server.URL + "/api/files/" + uuid.NewString() + "?variant=thumbnail")
	if err == nil {
		defer response.Body.Close()
		t.Fatalf("download returned %d despite its read error", response.StatusCode)
	}
}

func (files *legacyPublicDownloadFiles) OpenPublic(context.Context, uuid.UUID, filestore.Variant) (filestore.File, io.ReadCloser, error) {
	return files.file, io.NopCloser(strings.NewReader(files.body)), nil
}

func TestCustomStoreWithoutRangeCapabilityFallsBackToFullResponse(t *testing.T) {
	fileID := uuid.New()
	files := &legacyPublicDownloadFiles{file: filestore.File{ID: fileID, Filename: "legacy.bin", ContentType: "application/octet-stream", Size: 10}, body: "0123456789"}
	server := httptest.NewServer(mustRouter(t, Dependencies{Files: files, MaximumFileUploadBytes: 1024}))
	t.Cleanup(server.Close)
	request, err := http.NewRequest(http.MethodGet, server.URL+"/api/files/"+fileID.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Range", "bytes=2-5")
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || string(body) != "0123456789" || response.Header.Get("Accept-Ranges") != "" || response.Header.Get("Content-Range") != "" {
		t.Fatalf("status=%d body=%q accept-ranges=%q content-range=%q", response.StatusCode, body, response.Header.Get("Accept-Ranges"), response.Header.Get("Content-Range"))
	}
}

func TestManagedDownloadSupportsSingleByteRanges(t *testing.T) {
	fileID := uuid.New()
	files := &transformedDownloadFiles{file: filestore.File{ID: fileID, Filename: "sample.bin", ContentType: "application/octet-stream", Size: 10}, body: "0123456789"}
	for _, test := range []struct {
		name, value, body, contentRange string
		status                          int
	}{
		{"closed", "bytes=2-5", "2345", "bytes 2-5/10", http.StatusPartialContent},
		{"mixed-case-unit", "ByTeS=2-5", "2345", "bytes 2-5/10", http.StatusPartialContent},
		{"non-ascii-unit", "byteſ=2-5", "", "bytes */10", http.StatusRequestedRangeNotSatisfiable},
		{"open-ended", "bytes=7-", "789", "bytes 7-9/10", http.StatusPartialContent},
		{"suffix", "bytes=-3", "789", "bytes 7-9/10", http.StatusPartialContent},
		{"large-end", "bytes=7-18446744073709551615", "789", "bytes 7-9/10", http.StatusPartialContent},
		{"large-suffix", "bytes=-18446744073709551615", "0123456789", "bytes 0-9/10", http.StatusPartialContent},
		{"large-start", "bytes=18446744073709551615-", "", "bytes */10", http.StatusRequestedRangeNotSatisfiable},
		{"malformed-large-end", "bytes=1-18446744073709551615x", "", "bytes */10", http.StatusRequestedRangeNotSatisfiable},
		{"unsatisfiable", "bytes=20-", "", "bytes */10", http.StatusRequestedRangeNotSatisfiable},
		{"empty", "", "", "bytes */10", http.StatusRequestedRangeNotSatisfiable},
		{"malformed", "bytes=wrong", "", "bytes */10", http.StatusRequestedRangeNotSatisfiable},
		{"signed-start", "bytes=+1-3", "", "bytes */10", http.StatusRequestedRangeNotSatisfiable},
		{"signed-end", "bytes=1-+3", "", "bytes */10", http.StatusRequestedRangeNotSatisfiable},
		{"signed-suffix", "bytes=-+2", "", "bytes */10", http.StatusRequestedRangeNotSatisfiable},
		{"multiple", "bytes=0-1,4-5", "", "bytes */10", http.StatusRequestedRangeNotSatisfiable},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/files/"+fileID.String(), nil)
			request.SetPathValue("fileId", fileID.String())
			request.Header.Set("Range", test.value)
			response := httptest.NewRecorder()
			(fileEndpoints{service: files}).publicDownload(response, request)
			if response.Code != test.status || response.Body.String() != test.body || response.Header().Get("Content-Range") != test.contentRange {
				t.Fatalf("status=%d body=%q content-range=%q", response.Code, response.Body.String(), response.Header().Get("Content-Range"))
			}
			if response.Header().Get("Accept-Ranges") != "bytes" {
				t.Fatalf("accept-ranges=%q", response.Header().Get("Accept-Ranges"))
			}
			if test.status == http.StatusPartialContent && response.Header().Get("Content-Length") != strconv.Itoa(len(test.body)) {
				t.Fatalf("content-length=%q", response.Header().Get("Content-Length"))
			}
		})
	}
}

func TestPrivateRangeErrorsRemainNoStore(t *testing.T) {
	response := httptest.NewRecorder()
	serveFileRange(response, httptest.NewRequest(http.MethodGet, "/file", nil), filestore.File{}, filestore.Original, filestore.RangeRead{Size: 10}, filestore.ErrRangeNotSatisfiable, true)
	if response.Code != http.StatusRequestedRangeNotSatisfiable || response.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("status=%d cache-control=%q", response.Code, response.Header().Get("Cache-Control"))
	}
}

func TestManagedDownloadIgnoresRangeWhenIfRangeIsPresent(t *testing.T) {
	fileID := uuid.New()
	files := &transformedDownloadFiles{file: filestore.File{ID: fileID, Filename: "sample.bin", ContentType: "application/octet-stream", Size: 10}, body: "0123456789"}
	request := httptest.NewRequest(http.MethodGet, "/files/"+fileID.String(), nil)
	request.SetPathValue("fileId", fileID.String())
	request.Header.Set("Range", "bytes=2-5")
	request.Header.Set("If-Range", `"unsupported-validator"`)
	response := httptest.NewRecorder()
	(fileEndpoints{service: files}).publicDownload(response, request)
	if response.Code != http.StatusOK || response.Body.String() != "0123456789" || response.Header().Get("Content-Range") != "" {
		t.Fatalf("status=%d body=%q content-range=%q", response.Code, response.Body.String(), response.Header().Get("Content-Range"))
	}
}

func TestManagedDownloadHEADUsesGETRangeContractWithoutBody(t *testing.T) {
	fileID := uuid.New()
	files := &transformedDownloadFiles{file: filestore.File{ID: fileID, Filename: "sample.bin", ContentType: "application/octet-stream", Size: 10}, body: "0123456789"}
	server := httptest.NewServer(mustRouter(t, Dependencies{Files: files, MaximumFileUploadBytes: 1024}))
	t.Cleanup(server.Close)
	request, err := http.NewRequest(http.MethodHead, server.URL+"/api/files/"+fileID.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Range", "bytes=2-5")
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusPartialContent || len(body) != 0 || response.Header.Get("Content-Range") != "bytes 2-5/10" || response.ContentLength != 4 {
		t.Fatalf("status=%d body=%q range=%q length=%d", response.StatusCode, body, response.Header.Get("Content-Range"), response.ContentLength)
	}
}

func TestFullFileLengthUsesOnlyOriginalMetadata(t *testing.T) {
	file := filestore.File{ID: uuid.New(), Filename: "image.png", ContentType: "image/png", Size: 8192}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		for _, test := range []struct{ variant, body, want string }{
			{"original", strings.Repeat("x", int(file.Size)), "8192"},
			{"thumbnail", "\x89PNG\r\n\x1a\nrendered", ""},
		} {
			files := &transformedDownloadFiles{file: file, body: test.body}
			request := httptest.NewRequest(method, "/files/"+file.ID.String()+"?variant="+test.variant, nil)
			request.SetPathValue("fileId", file.ID.String())
			response := httptest.NewRecorder()
			(fileEndpoints{service: files}).publicDownload(response, request)
			if response.Code != http.StatusOK || response.Header().Get("Content-Length") != test.want {
				t.Fatalf("%s %s: status=%d length=%q", method, test.variant, response.Code, response.Header().Get("Content-Length"))
			}
		}
	}
}

func (files *transformedDownloadFiles) OpenPublic(context.Context, uuid.UUID, filestore.Variant) (filestore.File, io.ReadCloser, error) {
	return files.file, io.NopCloser(strings.NewReader(files.body)), nil
}

func (files *transformedDownloadFiles) Open(context.Context, identity.Subject, uuid.UUID, filestore.Variant, string) (filestore.File, io.ReadCloser, error) {
	return files.file, io.NopCloser(strings.NewReader(files.body)), nil
}

func (files *transformedDownloadFiles) OpenPublicRange(_ context.Context, _ uuid.UUID, _ filestore.Variant, requested filestore.ByteRange) (filestore.File, filestore.RangeRead, error) {
	start, end, err := filestore.ResolveByteRange(requested, int64(len(files.body)))
	result := filestore.RangeRead{Size: int64(len(files.body))}
	if err != nil {
		return files.file, result, err
	}
	result.Start, result.End = start, end
	result.Body = io.NopCloser(strings.NewReader(files.body[start : end+1]))
	result.Prefix = []byte(files.body)
	return files.file, result, nil
}

func (files *transformedDownloadFiles) OpenRange(ctx context.Context, _ identity.Subject, id uuid.UUID, variant filestore.Variant, _ string, requested filestore.ByteRange) (filestore.File, filestore.RangeRead, error) {
	return files.OpenPublicRange(ctx, id, variant, requested)
}

func serveTestFileDownload(t *testing.T, files FileService, audience string, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	endpoint := fileEndpoints{service: files, administrator: audience == "admin"}
	switch audience {
	case "public":
		endpoint.publicDownload(response, request)
		return response
	case "user":
		request = request.WithContext(context.WithValue(request.Context(), userPrincipalKey{}, authenticatedUser{principal: userauth.Principal{User: userauth.User{ID: uuid.New()}}}))
	case "admin":
		request = request.WithContext(context.WithValue(request.Context(), adminPrincipalKey{}, AdminPrincipal{Administrator: validSession().Administrator}))
	default:
		t.Fatalf("unknown file audience %q", audience)
	}
	query := request.URL.Query()
	query.Set("token", "download-token")
	request.URL.RawQuery = query.Encode()
	endpoint.download(response, request)
	return response
}

func TestManagedDownloadRangeHeadersAndFilename(t *testing.T) {
	file := filestore.File{ID: uuid.New(), Filename: "한글 보고서 50% +.txt", ContentType: "text/plain", Size: 10}
	files := &transformedDownloadFiles{file: file, body: "0123456789"}
	for _, audience := range []string{"public", "user", "admin"} {
		for _, test := range []struct {
			name, body, contentRange string
			repeated, ifRange        bool
			status                   int
		}{
			{"single", "12", "bytes 1-2/10", false, false, http.StatusPartialContent},
			{"repeated", "", "bytes */10", true, false, http.StatusRequestedRangeNotSatisfiable},
			{"if-range", files.body, "", true, true, http.StatusOK},
		} {
			t.Run(audience+"/"+test.name, func(t *testing.T) {
				request := httptest.NewRequest(http.MethodGet, "/files/"+file.ID.String(), nil)
				request.SetPathValue("fileId", file.ID.String())
				request.Header.Add("Range", "bytes=1-2")
				if test.repeated {
					request.Header.Add("Range", "bytes=4-5")
				}
				if test.ifRange {
					request.Header.Set("If-Range", `"unsupported-validator"`)
				}
				response := serveTestFileDownload(t, files, audience, request)
				if response.Code != test.status || response.Body.String() != test.body || response.Header().Get("Content-Range") != test.contentRange {
					t.Fatalf("status=%d body=%q content-range=%q", response.Code, response.Body.String(), response.Header().Get("Content-Range"))
				}
				if test.status != http.StatusRequestedRangeNotSatisfiable {
					disposition, params, err := mime.ParseMediaType(response.Header().Get("Content-Disposition"))
					if err != nil || disposition != "attachment" || params["filename"] != file.Filename {
						t.Fatalf("content-disposition=%q, err=%v", response.Header().Get("Content-Disposition"), err)
					}
				}
			})
		}
	}
}

func TestManagedFileDownloadCORS(t *testing.T) {
	const origin = "https://client.example"
	handler := corsMiddleware([]string{origin}, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusPartialContent)
	}))
	preflight := func(path, method, headers string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodOptions, path, nil)
		request.Header.Set("Origin", origin)
		request.Header.Set("Access-Control-Request-Method", method)
		request.Header.Set("Access-Control-Request-Headers", headers)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	for _, prefix := range []string{"/api/files/", "/api/v1/user/files/", "/api/admin/files/"} {
		path := prefix + uuid.NewString()
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			response := preflight(path, method, "authorization, range")
			if response.Code != http.StatusNoContent || response.Header().Get("Access-Control-Allow-Methods") != "GET, HEAD" ||
				!strings.Contains(response.Header().Get("Access-Control-Allow-Headers"), "Range") {
				t.Fatalf("%s %s: preflight status=%d headers=%v", method, path, response.Code, response.Header())
			}
			request := httptest.NewRequest(method, path, nil)
			request.Header.Set("Origin", origin)
			response = httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			for _, name := range []string{"Accept-Ranges", "Content-Range", "Content-Disposition"} {
				if !strings.Contains(response.Header().Get("Access-Control-Expose-Headers"), name) {
					t.Fatalf("%s %s: missing exposed header %s", method, path, name)
				}
			}
		}
	}
	path := "/api/v1/user/files/" + uuid.NewString()
	for _, test := range []struct{ path, method, headers string }{
		{path, http.MethodGet, "if-range"},
		{path, http.MethodDelete, "range"},
		{path + "/token", http.MethodPost, "range"},
		{"/api/admin/backups/" + uuid.NewString(), http.MethodGet, "range"},
	} {
		if response := preflight(test.path, test.method, test.headers); response.Code != http.StatusForbidden {
			t.Fatalf("unexpected preflight status %d for %+v", response.Code, test)
		}
	}
}

func TestTransformedDownloadsAdvertiseRenderedJPEGContentType(t *testing.T) {
	fileID := uuid.New()
	for _, original := range []string{"image/gif", "image/webp"} {
		for _, variant := range []filestore.Variant{filestore.Thumbnail, filestore.Variant("320x240")} {
			for _, audience := range []string{"public", "user", "admin"} {
				t.Run(original+"/"+string(variant)+"/"+audience, func(t *testing.T) {
					jpeg := "\xff\xd8\xff\xe0\x00\x10JFIF\x00rendered"
					files := &transformedDownloadFiles{file: filestore.File{ID: fileID, Filename: "rendered.jpg", ContentType: original}, body: jpeg}
					request := httptest.NewRequest(http.MethodGet, "/files/"+fileID.String()+"?variant="+string(variant), nil)
					request.SetPathValue("fileId", fileID.String())
					response := serveTestFileDownload(t, files, audience, request)
					if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "image/jpeg" || response.Body.String() != jpeg {
						t.Fatalf("status=%d content-type=%q body=%q", response.Code, response.Header().Get("Content-Type"), response.Body.String())
					}
				})
			}
		}
	}
}

func TestOriginalDownloadKeepsStoredContentType(t *testing.T) {
	fileID := uuid.New()
	files := &transformedDownloadFiles{file: filestore.File{ID: fileID, Filename: "image.webp", ContentType: "image/webp"}, body: "webp-bytes"}
	request := httptest.NewRequest(http.MethodGet, "/files/"+fileID.String(), nil)
	request.SetPathValue("fileId", fileID.String())
	response := httptest.NewRecorder()
	(fileEndpoints{service: files}).publicDownload(response, request)
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "image/webp" {
		t.Fatalf("status=%d content-type=%q", response.Code, response.Header().Get("Content-Type"))
	}
}

func TestTransformedDownloadSniffsPNGForFullAndRangedResponses(t *testing.T) {
	fileID := uuid.New()
	png := "\x89PNG\r\n\x1a\ntransformed-pixels"
	for _, original := range []string{"image/gif", "image/webp"} {
		files := &transformedDownloadFiles{file: filestore.File{ID: fileID, Filename: "rendered.png", ContentType: original}, body: png}
		for _, rangeValue := range []string{"", "bytes=8-"} {
			request := httptest.NewRequest(http.MethodGet, "/files/"+fileID.String()+"?variant=thumbnail", nil)
			request.SetPathValue("fileId", fileID.String())
			if rangeValue != "" {
				request.Header.Set("Range", rangeValue)
			}
			response := httptest.NewRecorder()
			(fileEndpoints{service: files}).publicDownload(response, request)
			if response.Header().Get("Content-Type") != "image/png" {
				t.Fatalf("original=%s range=%q content-type=%q", original, rangeValue, response.Header().Get("Content-Type"))
			}
		}
	}
}
