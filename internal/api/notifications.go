package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/ayeaaaa/mix2api-v2/internal/platform/notify"
)

// NotificationHandlers owns the notification center panel routes. The gate is
// the panel session middleware; a nil gate fails closed through the server's
// panelGate during production composition. Raw notification configuration is
// never exposed: the service returns a masked view.
type NotificationHandlers struct {
	Service *notify.Service
	Gate    func(http.Handler) http.Handler
}

// NewNotificationHandlers builds the notification route group.
func NewNotificationHandlers(service *notify.Service, gate func(http.Handler) http.Handler) *NotificationHandlers {
	return &NotificationHandlers{Service: service, Gate: gate}
}

// Register mounts the notification settings, save, test and status routes.
func (h *NotificationHandlers) Register(mux *http.ServeMux) {
	if h == nil || mux == nil || h.Service == nil {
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
	register("/notifications/settings", http.MethodGet, h.handleSettings)
	register("/notifications/save", http.MethodPost, h.handleSave)
	register("/notifications/test", http.MethodPost, h.handleTest)
	register("/notifications/status", http.MethodGet, h.handleStatus)
}

func (h *NotificationHandlers) handleSettings(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		writeV1Error(w, http.StatusServiceUnavailable, "server_error", "notification service unavailable")
		return
	}
	writeJSONResponse(w, http.StatusOK, h.Service.View())
}

func (h *NotificationHandlers) handleStatus(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		writeV1Error(w, http.StatusServiceUnavailable, "server_error", "notification service unavailable")
		return
	}
	writeJSONResponse(w, http.StatusOK, h.Service.Status())
}

func (h *NotificationHandlers) handleSave(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		writeV1Error(w, http.StatusServiceUnavailable, "server_error", "notification service unavailable")
		return
	}
	body := r.Body
	if body == nil {
		body = http.NoBody
	}
	defer func() { _ = body.Close() }()
	decoder := json.NewDecoder(http.MaxBytesReader(w, body, 1<<20))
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
		writeV1Error(w, notificationErrorStatus(err), "invalid_request_error", err.Error())
		return
	}
	writeJSONResponse(w, http.StatusOK, reply)
}

func (h *NotificationHandlers) handleTest(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		writeV1Error(w, http.StatusServiceUnavailable, "server_error", "notification service unavailable")
		return
	}
	channel := ""
	if r.Body != nil {
		defer func() { _ = r.Body.Close() }()
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		decoder.UseNumber()
		var payload map[string]any
		err := decoder.Decode(&payload)
		if err != nil && !errors.Is(err, io.EOF) {
			writeV1Error(w, http.StatusBadRequest, "invalid_request_error", "invalid JSON body")
			return
		}
		if raw, ok := payload["channel"]; ok {
			value, ok := raw.(string)
			if !ok {
				writeV1Error(w, http.StatusBadRequest, "invalid_request_error", "channel must be a string")
				return
			}
			channel = value
		}
	}
	if err := h.Service.Test(r.Context(), channel); err != nil {
		status := http.StatusBadGateway
		message := strings.ToLower(err.Error())
		for _, marker := range []string{
			"unknown channel", "not enabled", "no enabled channels", "is not configured",
		} {
			if strings.Contains(message, marker) {
				status = http.StatusBadRequest
				break
			}
		}
		writeV1Error(w, status, "invalid_request_error", err.Error())
		return
	}
	writeJSONResponse(w, http.StatusOK, map[string]any{"ok": true, "channel": channel})
}

// notificationErrorStatus distinguishes a rejected patch from a filesystem
// failure. Validation text names fields only; it never echoes a stored secret.
func notificationErrorStatus(err error) int {
	if err == nil {
		return http.StatusBadRequest
	}
	message := strings.ToLower(err.Error())
	for _, marker := range []string{
		"load config", "read config", "write config", "create config directory", "encode config",
	} {
		if strings.Contains(message, marker) {
			return http.StatusInternalServerError
		}
	}
	return http.StatusBadRequest
}
