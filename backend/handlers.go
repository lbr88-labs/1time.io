package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

const fileStorageDirEnv = "FILE_STORAGE_DIR"

type storedShare struct {
	Encrypted      bool   `json:"encrypted"`
	Message        string `json:"message,omitempty"`
	FileURI        string `json:"fileUri,omitempty"`
	HashedKey      string `json:"hashedKey"`
	AuditEnabled   bool   `json:"auditEnabled,omitempty"`
	AuditHashedKey string `json:"auditHashedKey,omitempty"`
	MaxViews       int    `json:"maxViews,omitempty"`
	ReadCount      int    `json:"readCount,omitempty"`
}

const (
	maxFileSize          = 10 * 1024 * 1024
	maxJSONBodySize      = 256 * 1024
	maxSecretMessageSize = 180_000
)

var fileStorageDir = os.Getenv(fileStorageDirEnv)

func buildAuditRecord(kind string, auditHashedKey string, createdAt time.Time, ttl time.Duration, maxViews int) AuditRecord {
	return AuditRecord{
		Kind:           kind,
		AuditHashedKey: auditHashedKey,
		CreatedAt:      createdAt.Unix(),
		ExpiresAt:      createdAt.Add(ttl).Unix(),
		MaxViews:       normalizeMaxViews(maxViews),
	}
}

func apiSaveSecret(r *http.Request) (int, []byte) {
	var payload struct {
		SecretMessage  string `json:"secretMessage"`
		HashedKey      string `json:"hashedKey"`
		Duration       int    `json:"duration"`
		AuditEnabled   bool   `json:"auditEnabled"`
		AuditHashedKey string `json:"auditHashedKey"`
		MaxViews       int    `json:"maxViews"`
	}
	if err := decodeJSON(r, &payload); err != nil {
		return bodyError(err)
	}
	if len(payload.SecretMessage) > maxSecretMessageSize {
		return apiError(http.StatusRequestEntityTooLarge, "Request too large")
	}
	if payload.SecretMessage == "" || !validVerifier(payload.HashedKey) ||
		!validOptionalAuditVerifier(payload.AuditEnabled, payload.AuditHashedKey) {
		return apiError(http.StatusBadRequest, "Invalid secret or verifier")
	}

	record := storedShare{
		Encrypted:      true,
		Message:        payload.SecretMessage,
		HashedKey:      payload.HashedKey,
		AuditEnabled:   payload.AuditEnabled,
		AuditHashedKey: payload.AuditHashedKey,
		MaxViews:       normalizeMaxViews(payload.MaxViews),
	}
	now := time.Now().UTC()
	ttl := shareTTL(payload.Duration)
	ctx := r.Context()
	value, _ := json.Marshal(record)
	id, err := saveToStorage(ctx, value, ttl)
	if err != nil {
		return storageFailure("Saving secret")
	}
	if record.AuditEnabled {
		if err := saveAuditRecord(ctx, shareKindText, id, buildAuditRecord(shareKindText, record.AuditHashedKey, now, ttl, record.MaxViews), ttl); err != nil {
			deleteShare(ctx, getStoreKey(id))
			return storageFailure("Saving text audit record")
		}
	}
	if err := incrementStoredCounter(ctx, storedCounterText, now); err != nil {
		log.Print("Incrementing text stats failed")
	}
	return savedShare(id)
}

func shareTTL(seconds int) time.Duration {
	if seconds <= 0 || seconds > maxDuration {
		seconds = defaultDuration
	}
	return time.Duration(seconds) * time.Second
}

func validOptionalAuditVerifier(enabled bool, verifier string) bool {
	if verifier == "" {
		return !enabled
	}
	return validVerifier(verifier)
}

func deleteShare(ctx context.Context, key string) {
	ctx, cancel := context.WithTimeout(ctx, redisTimeout)
	defer cancel()
	if err := redisClient.Del(ctx, key).Err(); err != nil {
		log.Print("Removing share after audit write failure failed")
	}
}

func savedShare(id string) (int, []byte) {
	body, _ := json.Marshal(struct {
		Status string `json:"status"`
		NewID  string `json:"newId"`
	}{"ok", id})
	return http.StatusOK, body
}

type readPayload struct {
	ID        string `json:"id"`
	HashedKey string `json:"hashedKey"`
}

func (p readPayload) valid() bool {
	return validStorageID(p.ID) && validVerifier(p.HashedKey)
}

func apiGetMessage(r *http.Request) (int, []byte) {
	var payload readPayload
	if err := decodeJSON(r, &payload); err != nil {
		return bodyError(err)
	}
	if !payload.valid() {
		return apiError(http.StatusBadRequest, "Invalid ID or verifier")
	}

	record, status, _, err := consumeShare(r.Context(), getStoreKey(payload.ID), payload.HashedKey)
	if err != nil {
		return storageFailure("Reading secret")
	}
	message := "0"
	switch status {
	case "ok":
		message = record.Message
		recordAuditEvent(r, record.AuditEnabled, shareKindText, payload.ID, "reveal_success")
	case "wrong key":
		recordAuditEvent(r, record.AuditEnabled, shareKindText, payload.ID, "wrong_key")
	}
	body, _ := json.Marshal(struct {
		Status         string `json:"status"`
		CryptedMessage string `json:"cryptedMessage"`
	}{status, message})
	return http.StatusOK, body
}

func recordAuditEvent(r *http.Request, enabled bool, kind, id, eventType string) {
	if enabled {
		if err := appendAuditEvent(r.Context(), kind, id, newAuditEvent(r, eventType)); err != nil {
			log.Print("Recording audit event failed")
		}
	}
}

func apiSaveSecretFile(r *http.Request) (int, []byte) {
	if err := r.ParseMultipartForm(maxFileSize); err != nil {
		return bodyError(err)
	}
	defer func() {
		if err := r.MultipartForm.RemoveAll(); err != nil {
			log.Print("Removing temporary multipart files failed")
		}
	}()

	file, header, err := r.FormFile("file")
	if err != nil {
		return apiError(http.StatusBadRequest, "Missing file")
	}
	defer file.Close()
	if header.Size > maxFileSize {
		return apiError(http.StatusRequestEntityTooLarge, "Request too large")
	}

	record := storedShare{
		Encrypted:      true,
		HashedKey:      r.PostFormValue("hashedKey"),
		AuditHashedKey: r.PostFormValue("auditHashedKey"),
	}
	record.AuditEnabled, _ = strconv.ParseBool(r.PostFormValue("auditEnabled"))
	if !validVerifier(record.HashedKey) || !validOptionalAuditVerifier(record.AuditEnabled, record.AuditHashedKey) {
		return apiError(http.StatusBadRequest, "Invalid verifier")
	}
	maxViews, _ := strconv.Atoi(r.PostFormValue("maxViews"))
	record.MaxViews = normalizeMaxViews(maxViews)
	duration, _ := strconv.Atoi(r.PostFormValue("duration"))
	ttl := shareTTL(duration)

	if err := os.MkdirAll(fileStorageDir, 0750); err != nil {
		return storageFailure("Preparing file storage")
	}
	ctx := r.Context()
	for range maxStorageIDAttempts {
		now := time.Now().UTC()
		id, err := generateStorageID()
		if err != nil {
			return storageFailure("Generating file ID")
		}
		record.FileURI = filepath.Join(fileStorageDir, id+".enc")
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return storageFailure("Reading upload")
		}
		if err := writeEncryptedFile(record.FileURI, file, now, now.Add(ttl)); err != nil {
			if errors.Is(err, os.ErrExist) {
				continue
			}
			return storageFailure("Writing encrypted file")
		}

		value, _ := json.Marshal(record)
		key := getFileStoreKey(id)
		writeCtx, cancel := context.WithTimeout(ctx, redisTimeout)
		ok, err := redisClient.SetNX(writeCtx, key, value, ttl).Result()
		cancel()
		if !ok || err != nil {
			removeEncryptedFile(record.FileURI)
			if err != nil {
				return storageFailure("Saving file metadata")
			}
			continue
		}
		if record.AuditEnabled {
			if err := saveAuditRecord(ctx, shareKindFile, id, buildAuditRecord(shareKindFile, record.AuditHashedKey, now, ttl, record.MaxViews), ttl); err != nil {
				deleteShare(ctx, key)
				removeEncryptedFile(record.FileURI)
				return storageFailure("Saving file audit record")
			}
		}
		if err := incrementStoredCounter(ctx, storedCounterFile, now); err != nil {
			log.Print("Incrementing file stats failed")
		}
		return savedShare(id)
	}
	return storageFailure("Allocating file ID")
}

func writeEncryptedFile(path string, src io.Reader, now, expiresAt time.Time) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(f, src)
	closeErr := f.Close()
	err = errors.Join(copyErr, closeErr)
	if err == nil {
		err = os.Chtimes(path, now, expiresAt)
	}
	if err != nil {
		removeEncryptedFile(path)
	}
	return err
}

func removeEncryptedFile(path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Print("Removing encrypted file failed")
	}
}

func apiGetShareInfo(r *http.Request, storageKey func(string) string) (int, []byte) {
	var payload struct {
		ID string `json:"id"`
	}
	if err := decodeJSON(r, &payload); err != nil {
		return bodyError(err)
	}
	if !validStorageID(payload.ID) {
		return apiError(http.StatusBadRequest, "Invalid ID")
	}
	info, status, err := getShareInfo(r.Context(), storageKey(payload.ID))
	if err != nil {
		return storageFailure("Reading share info")
	}
	body, _ := json.Marshal(struct {
		Status       string `json:"status"`
		AuditEnabled bool   `json:"auditEnabled"`
	}{status, info.AuditEnabled})
	return http.StatusOK, body
}

func (h apiHandler) getAudit(r *http.Request) (int, []byte) {
	jResponse := struct {
		Status          string       `json:"status"`
		Kind            string       `json:"kind"`
		CreatedAt       int64        `json:"createdAt"`
		ExpiresAt       int64        `json:"expiresAt"`
		SuccessfulReads int          `json:"successfulReads"`
		Events          []AuditEvent `json:"events"`
	}{}

	var payload struct {
		Id             string `json:"id"`
		Kind           string `json:"kind"`
		AuditHashedKey string `json:"auditHashedKey"`
	}
	if err := decodeJSON(r, &payload); err != nil {
		return bodyError(err)
	}
	if !validStorageID(payload.Id) || !validVerifier(payload.AuditHashedKey) {
		return apiError(http.StatusBadRequest, "Invalid ID or verifier")
	}
	switch payload.Kind {
	case shareKindFile:
		if !h.fileSharing {
			return fileSharingDisabled()
		}
	case shareKindText:
	default:
		return apiError(http.StatusBadRequest, "Invalid share kind")
	}

	ctx := r.Context()
	record, ok, err := loadAuditRecord(ctx, payload.Kind, payload.Id)
	if err != nil {
		return storageFailure("Reading audit record")
	}
	if !ok {
		jResponse.Status = "no message"
		body, _ := json.Marshal(jResponse)
		return http.StatusOK, body
	}
	if !isValidAuditAccess(record, payload.AuditHashedKey) {
		jResponse.Status = "wrong key"
		body, _ := json.Marshal(jResponse)
		return http.StatusOK, body
	}

	events, err := loadAuditEvents(ctx, payload.Kind, payload.Id)
	if err != nil {
		return storageFailure("Reading audit events")
	}

	jResponse.Status = "ok"
	jResponse.Kind = record.Kind
	jResponse.CreatedAt = record.CreatedAt
	jResponse.ExpiresAt = record.ExpiresAt
	jResponse.SuccessfulReads = countSuccessfulReads(events)
	jResponse.Events = sanitizeAuditEvents(ctx, events)

	body, _ := json.Marshal(jResponse)
	return http.StatusOK, body
}

// apiGetFile writes directly to ResponseWriter (binary stream)
func apiGetFile(w http.ResponseWriter, r *http.Request) {
	var payload readPayload
	if err := decodeJSON(r, &payload); err != nil {
		code, body := bodyError(err)
		writeAPIResponse(w, code, body)
		return
	}
	if !payload.valid() {
		code, body := apiError(http.StatusBadRequest, "Invalid ID or verifier")
		writeAPIResponse(w, code, body)
		return
	}

	record, status, finalRead, err := consumeShare(r.Context(), getFileStoreKey(payload.ID), payload.HashedKey)
	if err != nil {
		code, body := storageFailure("Reading file metadata")
		writeAPIResponse(w, code, body)
		return
	}
	if status != "ok" {
		if status == "wrong key" {
			recordAuditEvent(r, record.AuditEnabled, shareKindFile, payload.ID, "wrong_key")
		}
		body, _ := json.Marshal(struct {
			Status string `json:"status"`
		}{status})
		writeAPIResponse(w, http.StatusOK, body)
		return
	}

	f, err := os.Open(record.FileURI)
	if err != nil {
		code, body := storageFailure("Opening encrypted file")
		writeAPIResponse(w, code, body)
		return
	}
	defer f.Close()
	if finalRead {
		defer removeEncryptedFile(record.FileURI)
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, f); err != nil {
		log.Print("Streaming encrypted file failed")
		return
	}
	recordAuditEvent(r, record.AuditEnabled, shareKindFile, payload.ID, "download_success")
}

func decodeJSON(r *http.Request, payload any) error {
	dec := json.NewDecoder(r.Body)
	err := dec.Decode(payload)
	if err == io.EOF {
		return err
	}
	if err == nil {
		// Confirm EOF, including trailing whitespace, before using the payload.
		if _, err := dec.Token(); err == io.EOF {
			return nil
		}
	}
	// Malformed JSON can be rejected while bytes remain unread. Give the
	// body limit precedence, including for streamed requests.
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		return err
	}
	return errors.New("invalid JSON")
}

func apiError(code int, description string) (int, []byte) {
	body, _ := json.Marshal(struct {
		Code        int    `json:"code"`
		Description string `json:"description"`
	}{code, description})
	return code, body
}

func bodyError(err error) (int, []byte) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return apiError(http.StatusRequestEntityTooLarge, "Request too large")
	}
	return apiError(http.StatusBadRequest, "Invalid request body")
}

func storageFailure(operation string) (int, []byte) {
	log.Print(operation + " failed")
	return apiError(http.StatusServiceUnavailable, "Storage unavailable")
}

func fileSharingDisabled() (int, []byte) {
	return apiError(http.StatusNotFound, "File sharing is disabled")
}

func writeAPIResponse(w http.ResponseWriter, code int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if len(body) != 0 {
		if _, err := w.Write(body); err != nil {
			log.Print("Writing API response failed")
		}
	}
}

type apiHandler struct {
	debug       bool
	fileSharing bool
}

func (h apiHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.debug {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "content-type, accept")
	}

	switch r.URL.Path {
	case "/api/saveFile", "/api/getFile", "/api/fileInfo":
		if !h.fileSharing {
			code, body := fileSharingDisabled()
			writeAPIResponse(w, code, body)
			return
		}
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		code, body := apiError(http.StatusMethodNotAllowed, "Only POST is allowed for API endpoints")
		writeAPIResponse(w, code, body)
		return
	}

	limit := int64(maxJSONBodySize)
	if r.URL.Path == "/api/saveFile" {
		limit = maxFileSize + 1024 // encrypted file plus multipart fields
	}
	var code int
	var body []byte
	if r.ContentLength > limit {
		code, body = apiError(http.StatusRequestEntityTooLarge, "Request too large")
		writeAPIResponse(w, code, body)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)

	switch r.URL.Path {
	case "/api/saveSecret":
		code, body = apiSaveSecret(r)
	case "/api/get":
		code, body = apiGetMessage(r)
	case "/api/info":
		code, body = apiGetShareInfo(r, getStoreKey)
	case "/api/saveFile":
		code, body = apiSaveSecretFile(r)
	case "/api/getFile":
		apiGetFile(w, r)
		return
	case "/api/fileInfo":
		code, body = apiGetShareInfo(r, getFileStoreKey)
	case "/api/audit":
		code, body = h.getAudit(r)
	case "/api/stat":
		code, body = apiStat(r)
	case "/api/ss":
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			code, body = bodyError(err)
		} else {
			code, body = apiStatSnapshot()
		}
	default:
		code, body = apiError(http.StatusBadRequest, "Not implemented yet")
	}
	writeAPIResponse(w, code, body)
}
