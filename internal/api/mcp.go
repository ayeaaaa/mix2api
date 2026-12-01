package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/ayeaaaa/mix2api-v2/internal/platform/media"
)

const mcpProtocolVersion = "2025-06-18"

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type mcpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpError       `json:"error,omitempty"`
}

// handleMCP serves the stateless MCP 2025-06-18 JSON-RPC subset. It deliberately
// has no session state: every request is authenticated by the normal API-key
// gate and each tool call reuses the media service's account, limit and usage
// paths.
func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	if s == nil || s.opts.Media == nil || !s.mcpEnabled() {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeV1Error(w, http.StatusMethodNotAllowed, "invalid_request_error", "method not allowed")
		return
	}
	defer func() { _ = r.Body.Close() }()
	body := http.MaxBytesReader(w, r.Body, s.mediaPayloadLimit())
	decoder := json.NewDecoder(body)
	decoder.UseNumber()
	var request mcpRequest
	if err := decoder.Decode(&request); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeMCPError(w, nil, -32600, "request body too large")
			return
		}
		writeMCPError(w, nil, -32700, "parse error")
		return
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		writeMCPError(w, nil, -32700, "parse error")
		return
	}
	id := request.ID
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	if request.JSONRPC != "2.0" || strings.TrimSpace(request.Method) == "" {
		writeMCPError(w, id, -32600, "invalid request")
		return
	}
	// MCP notifications have no id. initialized/cancelled need no work in a
	// stateless server; return 202 with an empty body.
	if len(request.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	switch request.Method {
	case "initialize":
		writeMCPResult(w, id, map[string]any{
			"protocolVersion": mcpProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "mix2api", "version": s.opts.Version},
		})
	case "ping":
		writeMCPResult(w, id, map[string]any{})
	case "tools/list":
		writeMCPResult(w, id, map[string]any{"tools": mcpTools()})
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if len(request.Params) == 0 || json.Unmarshal(request.Params, &params) != nil || strings.TrimSpace(params.Name) == "" {
			writeMCPError(w, id, -32602, "invalid params")
			return
		}
		args := map[string]any{}
		if len(params.Arguments) > 0 && string(params.Arguments) != "null" {
			decoder := json.NewDecoder(strings.NewReader(string(params.Arguments)))
			decoder.UseNumber()
			if err := decoder.Decode(&args); err != nil {
				writeMCPError(w, id, -32602, "invalid params")
				return
			}
		}
		writeMCPResult(w, id, s.mcpCallTool(r.Context(), r, params.Name, args))
	default:
		writeMCPError(w, id, -32601, "method not found")
	}
}

func (s *Server) mcpEnabled() bool {
	if s == nil || s.settings == nil || s.settings.Store == nil {
		return false
	}
	data, err := s.settings.Store.Load()
	if err != nil {
		return false
	}
	enabled, _ := data["mcp_enabled"].(bool)
	return enabled
}

func writeMCPResult(w http.ResponseWriter, id json.RawMessage, result any) {
	writeMCPResponse(w, http.StatusOK, mcpResponse{JSONRPC: "2.0", ID: id, Result: result})
}

func writeMCPError(w http.ResponseWriter, id json.RawMessage, code int, message string) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	writeMCPResponse(w, http.StatusOK, mcpResponse{
		JSONRPC: "2.0", ID: id, Error: &mcpError{Code: code, Message: message},
	})
}

func writeMCPResponse(w http.ResponseWriter, status int, response mcpResponse) {
	w.Header().Set("MCP-Protocol-Version", mcpProtocolVersion)
	writeJSONResponse(w, status, response)
}

func mcpToolJSON(value any) map[string]any {
	encoded, err := json.Marshal(value)
	if err != nil {
		return mcpToolError("response encoding failed")
	}
	return map[string]any{
		"content": []any{map[string]any{"type": "text", "text": string(encoded)}},
	}
}

func mcpToolError(message string) map[string]any {
	return map[string]any{
		"content": []any{map[string]any{"type": "text", "text": message}},
		"isError": true,
	}
}

func (s *Server) mcpCallTool(ctx context.Context, r *http.Request, name string, args map[string]any) map[string]any {
	if s == nil || s.opts.Media == nil {
		return mcpToolError("media service is unavailable")
	}
	service := s.opts.Media
	keyID := s.requestKeyID(r)
	bound := s.requestBoundRealm(r)
	allowed := keyAllowedAccounts(r)
	switch name {
	case "list_media_models":
		body, err := service.Models(ctx, stringPayload(args, "realm"), stringPayload(args, "tag"))
		if err != nil {
			return mcpToolError(err.Error())
		}
		return mcpToolJSON(body)
	case "generate_image":
		prompt := strings.TrimSpace(stringPayload(args, "prompt"))
		if prompt == "" {
			return mcpToolError("prompt is required")
		}
		if allowedImage, wait := service.AllowImage(keyID); !allowedImage {
			return mcpToolError("image rate limit reached; retry in " + itoa(wait) + " seconds")
		}
		request := media.ImageRequest{
			KeyID: keyID, BoundRealm: bound, AllowedAccounts: allowed,
			Model: stringPayload(args, "model"), Prompt: prompt,
			Size: stringPayload(args, "size"), ResponseFormat: stringPayload(args, "response_format"),
		}
		if n, ok := wholePayloadInt(args["n"]); ok && n > 0 {
			request.N = n
		}
		response, err := service.GenerateImage(ctx, request)
		if err != nil {
			return mcpToolError(err.Error())
		}
		return mcpToolJSON(response)
	case "edit_image":
		prompt := strings.TrimSpace(stringPayload(args, "prompt"))
		if prompt == "" {
			return mcpToolError("prompt is required")
		}
		images := mediaImages(args["image"])
		if len(images) == 0 {
			return mcpToolError("image is required")
		}
		if allowedImage, wait := service.AllowImage(keyID); !allowedImage {
			return mcpToolError("image rate limit reached; retry in " + itoa(wait) + " seconds")
		}
		request := media.ImageRequest{
			KeyID: keyID, BoundRealm: bound, AllowedAccounts: allowed,
			Model: stringPayload(args, "model"), Prompt: prompt,
			Size: stringPayload(args, "size"), ResponseFormat: stringPayload(args, "response_format"),
			Images: images,
		}
		if n, ok := wholePayloadInt(args["n"]); ok && n > 0 {
			request.N = n
		}
		response, err := service.EditImage(ctx, request)
		if err != nil {
			return mcpToolError(err.Error())
		}
		return mcpToolJSON(response)
	case "generate_video":
		payload := map[string]any{}
		for key, value := range args {
			payload[key] = value
		}
		if strings.TrimSpace(stringPayload(payload, "prompt")) == "" {
			return mcpToolError("prompt is required")
		}
		submission, err := service.SubmitVideo(ctx, media.VideoRequest{
			KeyID: keyID, BoundRealm: bound, AllowedAccounts: allowed, Payload: payload,
		})
		if err != nil {
			return mcpToolError(err.Error())
		}
		public := taskPublic(service, submission.Task)
		public["queued"] = submission.Queued
		if submission.Queued {
			public["queue_position"] = submission.QueuePosition
		}
		return mcpToolJSON(public)
	case "get_video":
		id := strings.TrimSpace(stringPayload(args, "id"))
		if id == "" {
			return mcpToolError("id is required")
		}
		task, ok := service.Task(id)
		if !ok || (!s.isPanelRequest(r) && task.Key != keyID) {
			return mcpToolError("video task not found")
		}
		return mcpToolJSON(taskPublic(service, task))
	case "strip_watermark":
		if !service.Config().StripWatermark {
			return mcpToolError("image watermark strip is disabled")
		}
		raw := strings.TrimSpace(stringPayload(args, "image"))
		data, failure := decodeWatermarkImage(raw)
		if failure != nil {
			return mcpToolError(failure.Message)
		}
		out, result, err := media.StripBottomWhitePNG(data)
		if err != nil {
			return mcpToolError(err.Error())
		}
		return map[string]any{
			"content": []any{
				map[string]any{"type": "text", "text": mcpJSONText(result)},
				map[string]any{"type": "image", "data": base64.StdEncoding.EncodeToString(out), "mimeType": "image/png"},
			},
		}
	default:
		return mcpToolError("unknown tool: " + name)
	}
}

func mcpJSONText(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "{}"
	}
	return string(encoded)
}

func itoa(value int) string {
	return strconv.Itoa(value)
}

func mcpTools() []map[string]any {
	object := func(properties map[string]any, required ...string) map[string]any {
		schema := map[string]any{"type": "object", "properties": properties, "additionalProperties": true}
		if len(required) > 0 {
			schema["required"] = required
		}
		return schema
	}
	return []map[string]any{
		{
			"name":        "list_media_models",
			"description": "List image/video models available through the configured media realm.",
			"inputSchema": object(map[string]any{
				"realm": map[string]any{"type": "string", "enum": []string{"cn", "intl"}},
				"tag":   map[string]any{"type": "string"},
			}),
		},
		{
			"name":        "generate_image",
			"description": "Generate an image through the existing media chain and charge the normal account credits.",
			"inputSchema": object(map[string]any{
				"prompt":          map[string]any{"type": "string"},
				"model":           map[string]any{"type": "string"},
				"size":            map[string]any{"type": "string"},
				"n":               map[string]any{"type": "integer", "minimum": 1},
				"response_format": map[string]any{"type": "string", "enum": []string{"url", "b64_json"}},
			}, "prompt"),
		},
		{
			"name":        "edit_image",
			"description": "Edit an image through the existing media chain and charge the normal account credits.",
			"inputSchema": object(map[string]any{
				"prompt": map[string]any{"type": "string"},
				"image": map[string]any{
					"oneOf": []any{
						map[string]any{"type": "string", "description": "Image URL or data URL"},
						map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					},
				},
				"model":           map[string]any{"type": "string"},
				"size":            map[string]any{"type": "string"},
				"n":               map[string]any{"type": "integer", "minimum": 1},
				"response_format": map[string]any{"type": "string", "enum": []string{"url", "b64_json"}},
			}, "prompt", "image"),
		},
		{
			"name":        "generate_video",
			"description": "Submit an asynchronous video task through the existing media queue.",
			"inputSchema": object(map[string]any{
				"prompt":       map[string]any{"type": "string"},
				"model":        map[string]any{"type": "string"},
				"seconds":      map[string]any{"type": "string"},
				"resolution":   map[string]any{"type": "string"},
				"aspect_ratio": map[string]any{"type": "string"},
				"image":        map[string]any{"type": "string"},
				"enable_audio": map[string]any{"type": "boolean"},
			}, "prompt"),
		},
		{
			"name":        "get_video",
			"description": "Read one video task submitted by this API key.",
			"inputSchema": object(map[string]any{
				"id": map[string]any{"type": "string"},
			}, "id"),
		},
		{
			"name":        "strip_watermark",
			"description": "Crop trailing opaque-white rows from a PNG locally; no upstream call or credit spend.",
			"inputSchema": object(map[string]any{
				"image": map[string]any{"type": "string", "description": "data:image/png;base64,... or bare base64"},
			}, "image"),
		},
	}
}
