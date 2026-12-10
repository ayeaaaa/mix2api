package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
	"github.com/ayeaaaa/mix2api-v2/internal/platform/backup"
	"github.com/ayeaaaa/mix2api-v2/internal/platform/keys"
	"github.com/ayeaaaa/mix2api-v2/internal/platform/settings"
)

// SettingsHandlers owns GET /settings, POST /settings/save and the reveal
// endpoint. The gate is the panel session middleware; a nil gate fails closed
// in production composition.
type SettingsHandlers struct {
	Service *settings.Service
	Keys    *keys.Store
	Gate    func(http.Handler) http.Handler
}

// NewSettingsHandlers builds the settings route group.
func NewSettingsHandlers(service *settings.Service, keyStore *keys.Store, gate func(http.Handler) http.Handler) *SettingsHandlers {
	return &SettingsHandlers{Service: service, Keys: keyStore, Gate: gate}
}

// Register mounts the v1 settings routes.
func (h *SettingsHandlers) Register(mux *http.ServeMux) {
	if h == nil || mux == nil {
		return
	}
	register := func(path string, method string, handler http.HandlerFunc) {
		var wrapped http.Handler = handler
		if h.Gate != nil {
			wrapped = h.Gate(wrapped)
		}
		if method == http.MethodPost {
			wrapped = methodPOST(wrapped)
		} else {
			wrapped = methodGET(wrapped)
		}
		mux.Handle(path, wrapped)
	}
	register("/settings", http.MethodGet, h.handleView)
	register("/settings/save", http.MethodPost, h.handleSave)
	register("/settings/reveal", http.MethodGet, h.handleReveal)
	register("/settings/backup", http.MethodGet, h.handleBackup)
	register("/settings/restore", http.MethodPost, h.handleRestore)
}

func (h *SettingsHandlers) handleBackup(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.Service == nil || strings.TrimSpace(h.Service.AccountsDir) == "" || strings.TrimSpace(h.Service.UsageDir) == "" {
		writeV1Error(w, http.StatusServiceUnavailable, "server_error", "backup is unavailable")
		return
	}
	archive, err := backup.Create(h.Service.AccountsDir, h.Service.UsageDir)
	if err != nil {
		writeV1Error(w, http.StatusInternalServerError, "server_error", "backup failed")
		return
	}
	defer func() { _ = os.Remove(archive) }()
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="mix2api-backup-`+time.Now().Format("20060102-150405")+`.zip"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeFile(w, r, archive)
}

func (h *SettingsHandlers) handleRestore(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.Service == nil || strings.TrimSpace(h.Service.AccountsDir) == "" {
		writeV1Error(w, http.StatusServiceUnavailable, "server_error", "restore is unavailable")
		return
	}
	defer func() { _ = r.Body.Close() }()
	if err := os.MkdirAll(h.Service.AccountsDir, 0o700); err != nil {
		writeV1Error(w, http.StatusInternalServerError, "server_error", "restore staging failed")
		return
	}
	temp, err := os.CreateTemp(h.Service.AccountsDir, ".restore-upload-*.zip")
	if err != nil {
		writeV1Error(w, http.StatusInternalServerError, "server_error", "restore staging failed")
		return
	}
	tempName := temp.Name()
	defer func() { _ = os.Remove(tempName) }()
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		writeV1Error(w, http.StatusInternalServerError, "server_error", "restore staging failed")
		return
	}
	body := http.MaxBytesReader(w, r.Body, backup.MaxArchiveBytes+1)
	_, copyErr := io.Copy(temp, body)
	closeErr := temp.Close()
	if copyErr != nil {
		var maxErr *http.MaxBytesError
		if errors.As(copyErr, &maxErr) {
			writeV1Error(w, http.StatusRequestEntityTooLarge, "invalid_request_error", "backup archive is too large")
			return
		}
		writeV1Error(w, http.StatusBadRequest, "invalid_request_error", "could not read backup archive")
		return
	}
	if closeErr != nil {
		writeV1Error(w, http.StatusInternalServerError, "server_error", "restore staging failed")
		return
	}
	if info, err := os.Stat(tempName); err != nil || info.Size() > backup.MaxArchiveBytes {
		writeV1Error(w, http.StatusRequestEntityTooLarge, "invalid_request_error", "backup archive is too large")
		return
	}
	if err := backup.Stage(tempName, h.Service.AccountsDir); err != nil {
		writeV1Error(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	writeJSONResponse(w, http.StatusOK, map[string]any{
		"ok": true, "restart_required": true,
		"message": "backup validated; restart the gateway to apply it",
	})
}

func (h *SettingsHandlers) handleView(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		writeV1Error(w, http.StatusServiceUnavailable, "server_error", "settings service unavailable")
		return
	}
	view, err := h.Service.View(r.Context())
	if err != nil {
		writeV1Error(w, http.StatusInternalServerError, "server_error", "settings load failed")
		return
	}
	writeJSONResponse(w, http.StatusOK, view)
}

func (h *SettingsHandlers) handleSave(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		writeV1Error(w, http.StatusServiceUnavailable, "server_error", "settings service unavailable")
		return
	}
	defer func() { _ = r.Body.Close() }()
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20))
	decoder.UseNumber()
	var patch map[string]any
	if err := decoder.Decode(&patch); err != nil {
		writeV1Error(w, http.StatusBadRequest, "invalid_request_error", "invalid JSON body")
		return
	}
	if patch == nil {
		writeV1Error(w, http.StatusBadRequest, "invalid_request_error", "expected a JSON object")
		return
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		writeV1Error(w, http.StatusBadRequest, "invalid_request_error", "invalid JSON body")
		return
	}
	reply, err := h.Service.Save(r.Context(), patch)
	if err != nil {
		var corrupt *config.CorruptError
		if errors.As(err, &corrupt) {
			// The settings file exists but cannot be parsed. Writing would
			// destroy the operator's copy, so report the preserved backup and
			// leave the bytes untouched.
			writeV1Error(w, http.StatusInternalServerError, "server_error", corrupt.Error())
			return
		}
		status := http.StatusBadRequest
		if strings.HasPrefix(err.Error(), "settings: save") || strings.Contains(err.Error(), "settings: load") {
			status = http.StatusInternalServerError
		}
		writeV1Error(w, status, "invalid_request_error", err.Error())
		return
	}
	writeJSONResponse(w, http.StatusOK, reply)
}

func (h *SettingsHandlers) handleReveal(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		writeV1Error(w, http.StatusServiceUnavailable, "server_error", "settings service unavailable")
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	key, ok := h.Service.RevealKey(id)
	if !ok {
		writeV1Error(w, http.StatusNotFound, "invalid_request_error", "no such key")
		return
	}
	writeJSONResponse(w, http.StatusOK, map[string]any{"id": id, "key": key})
}

// RealmHandlers owns GET/POST /realm. GET follows v1 and is reachable with an
// API key or panel session; POST changes the global exit and requires panel.
type RealmHandlers struct {
	Service  *settings.RealmService
	Gate     func(http.Handler) http.Handler
	ReadGate func(http.Handler) http.Handler
}

// NewRealmHandlers builds the realm route group. The optional read gate is the
// API-key gate; omitting it keeps the panel gate for both methods.
func NewRealmHandlers(service *settings.RealmService, gate func(http.Handler) http.Handler, readGates ...func(http.Handler) http.Handler) *RealmHandlers {
	var readGate func(http.Handler) http.Handler
	if len(readGates) > 0 {
		readGate = readGates[0]
	}
	if readGate == nil {
		readGate = gate
	}
	return &RealmHandlers{Service: service, Gate: gate, ReadGate: readGate}
}

// Register mounts the realm routes.
func (h *RealmHandlers) Register(mux *http.ServeMux) {
	if h == nil || mux == nil || h.Service == nil {
		return
	}
	get := http.Handler(http.HandlerFunc(h.handleGet))
	if h.ReadGate != nil {
		get = h.ReadGate(get)
	}
	get = methodGET(get)
	post := http.Handler(http.HandlerFunc(h.handlePost))
	if h.Gate != nil {
		post = h.Gate(post)
	}
	post = methodPOST(post)
	mux.Handle("/realm", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			get.ServeHTTP(w, r)
		case http.MethodPost:
			post.ServeHTTP(w, r)
		default:
			w.Header().Set("Allow", "GET, POST")
			writeV1Error(w, http.StatusMethodNotAllowed, "invalid_request_error", "method not allowed")
		}
	}))
}

func (h *RealmHandlers) handleGet(w http.ResponseWriter, r *http.Request) {
	writeJSONResponse(w, http.StatusOK, map[string]any{
		"current": h.Service.Active(r.Context()),
		"options": h.Service.Options(),
	})
}

func (h *RealmHandlers) handlePost(w http.ResponseWriter, r *http.Request) {
	defer func() { _ = r.Body.Close() }()
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	var payload map[string]any
	if err := decoder.Decode(&payload); err != nil {
		writeV1Error(w, http.StatusBadRequest, "invalid_request_error", "invalid JSON body")
		return
	}
	realm := strings.TrimSpace(textField(payload["realm"]))
	if err := h.Service.Set(r.Context(), realm); err != nil {
		message := err.Error()
		if message == "" {
			message = "realm must be intl or cn"
		}
		writeV1Error(w, http.StatusBadRequest, "invalid_request_error", message)
		return
	}
	writeJSONResponse(w, http.StatusOK, map[string]any{
		"ok": true, "current": h.Service.Active(r.Context()), "persisted": true,
	})
}

func textField(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case json.Number:
		return typed.String()
	default:
		return ""
	}
}
