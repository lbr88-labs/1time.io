package main

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestAPIHandlerRequiresPOST(t *testing.T) {
	tests := []string{
		"/api/saveSecret",
		"/api/get",
		"/api/unknown",
	}

	for _, path := range tests {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()

		apiHandler{}.ServeHTTP(rec, req)

		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s: got status %d, want %d", path, rec.Code, http.StatusMethodNotAllowed)
		}
		if got := rec.Header().Get("Allow"); got != http.MethodPost {
			t.Fatalf("%s: got Allow header %q, want %q", path, got, http.MethodPost)
		}
	}
}

func TestAPIFileSharingDisabled(t *testing.T) {
	for _, path := range []string{"/api/saveFile", "/api/getFile", "/api/fileInfo"} {
		t.Run(path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("not a file request"))
			apiHandler{}.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound || rec.Body.String() != `{"code":404,"description":"File sharing is disabled"}` {
				t.Fatalf("got %d %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestAPIPayloadLimits(t *testing.T) {
	verifier := strings.Repeat("a", 64)
	tests := []struct{ path, body string }{
		{"/api/saveSecret", `{"secretMessage":"` + strings.Repeat("x", 180001) + `","hashedKey":"` + verifier + `"}`},
		{"/api/info", `{"id":"` + strings.Repeat("x", 256*1024) + `"}`},
		{"/api/stat", `{"page":"home"}` + strings.Repeat(" ", 256*1024)},
		{"/api/ss", strings.Repeat(" ", 256*1024+1)},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tt.path, strings.NewReader(tt.body))
			req.ContentLength = -1 // A streamed body must be bounded too.
			rec := httptest.NewRecorder()
			apiHandler{}.ServeHTTP(rec, req)
			if rec.Code != http.StatusRequestEntityTooLarge || rec.Body.String() != `{"code":413,"description":"Request too large"}` {
				t.Fatalf("got %d %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestAPIRejectsInvalidInputsBeforeStorage(t *testing.T) {
	const id = "aBcd0123_-aBcd0123_-aA"
	verifier := strings.Repeat("a", 64)
	tests := []struct{ path, body string }{
		{"/api/saveSecret", `{"secretMessage":"x","hashedKey":"` + strings.ToUpper(verifier) + `"}`},
		{"/api/saveSecret", `{"secretMessage":"x","hashedKey":"` + verifier + `","auditEnabled":true}`},
		{"/api/saveSecret", `{"secretMessage":"x","hashedKey":"` + verifier + `","auditHashedKey":"invalid"}`},
		{"/api/get", `{"id":"bad/ID","hashedKey":"` + verifier + `"}`},
		{"/api/getFile", `{"id":"bad/ID","hashedKey":"` + verifier + `"}`},
		{"/api/fileInfo", `{"id":"bad/ID"}`},
		{"/api/get", `{"id":"` + id + `","hashedKey":"` + verifier[:63] + `"}`},
		{"/api/info", `{"id":"` + id + `"} {}`},
		{"/api/audit", `{"id":"` + id + `","kind":"text","auditHashedKey":"` + strings.Repeat("g", 64) + `"}`},
		{"/api/stat", `{"page":"home"} extra`},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tt.path, strings.NewReader(tt.body))
			rec := httptest.NewRecorder()
			apiHandler{fileSharing: true}.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("got %d %s, want 400", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestAPIFileAuditDisabled(t *testing.T) {
	const id = "aBcd0123_-aBcd0123_-aA"
	verifier := strings.Repeat("a", 64)
	req := httptest.NewRequest(http.MethodPost, "/api/audit",
		strings.NewReader(`{"id":"`+id+`","kind":"file","auditHashedKey":"`+verifier+`"}`))
	rec := httptest.NewRecorder()
	apiHandler{}.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound || rec.Body.String() != `{"code":404,"description":"File sharing is disabled"}` {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestAPISaveSecretFileCleansMultipartTempFiles(t *testing.T) {
	tempDir := t.TempDir()
	t.Setenv("TMPDIR", tempDir)

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)

	fileWriter, err := writer.CreateFormFile("file", "oversized.bin")
	if err != nil {
		t.Fatalf("CreateFormFile error: %v", err)
	}

	chunk := bytes.Repeat([]byte("a"), 1024*1024)
	remaining := maxFileSize + 1
	for remaining > 0 {
		nextChunk := len(chunk)
		if remaining < nextChunk {
			nextChunk = remaining
		}
		if _, err := fileWriter.Write(chunk[:nextChunk]); err != nil {
			t.Fatalf("Write file chunk error: %v", err)
		}
		remaining -= nextChunk
	}

	if err := writer.WriteField("duration", "86400"); err != nil {
		t.Fatalf("WriteField error: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("Close writer error: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/saveFile", bytes.NewReader(body.Bytes()))
	req.Header.Set("Content-Type", writer.FormDataContentType())

	rec := httptest.NewRecorder()
	apiHandler{fileSharing: true}.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("got %d %s, want 413", rec.Code, rec.Body.String())
	}

	entries, err := os.ReadDir(tempDir)
	if err != nil {
		t.Fatalf("ReadDir error: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("temporary multipart files were not cleaned up: %v", entries)
	}
}
