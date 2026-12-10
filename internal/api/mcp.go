package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/ayeaaaa/mix2api-v2/internal/platform/logs"
	"github.com/ayeaaaa/mix2api-v2/internal/platform/media"
	"github.com/ayeaaaa/mix2api-v2/internal/providers"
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
	case "get_credit_balance":
		realm, err := s.mcpPreflightRealm(ctx, r, args)
		if err != nil {
			return mcpToolError(err.Error())
		}
		return mcpToolJSON(s.mcpCreditBalance(ctx, realm, allowed))
	case "get_model_remaining":
		realm, err := s.mcpPreflightRealm(ctx, r, args)
		if err != nil {
			return mcpToolError(err.Error())
		}
		model, _, err := mcpOptionalString(args, "model")
		if err != nil {
			return mcpToolError(err.Error())
		}
		payload, err := s.mcpModelRemaining(ctx, realm, strings.ToLower(strings.TrimSpace(model)), allowed)
		if err != nil {
			return mcpToolError(err.Error())
		}
		return mcpToolJSON(payload)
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

func mcpOptionalString(args map[string]any, key string) (string, bool, error) {
	raw, ok := args[key]
	if !ok || raw == nil {
		return "", false, nil
	}
	text, ok := raw.(string)
	if !ok {
		return "", true, fmt.Errorf("%s must be a string", key)
	}
	return text, true, nil
}

func mcpValidPreflightRealm(realm string) bool {
	switch realm {
	case "cn", "intl", "codearts", "raccoon", "all":
		return true
	default:
		return false
	}
}

// mcpPreflightRealm resolves the exit for the read-only preflight tools. An
// explicit argument may not escape a key's realm binding; without an argument
// the bound realm wins, then the panel's active exit, then the media exit.
func (s *Server) mcpPreflightRealm(ctx context.Context, r *http.Request, args map[string]any) (string, error) {
	requested, _, err := mcpOptionalString(args, "realm")
	if err != nil {
		return "", err
	}
	requested = strings.ToLower(strings.TrimSpace(requested))
	if requested != "" && !mcpValidPreflightRealm(requested) {
		return "", errors.New("realm must be one of cn, intl, codearts, raccoon or all")
	}
	bound := strings.ToLower(strings.TrimSpace(s.requestBoundRealm(r)))
	// A key bound to "gateway" may use every provider, so it behaves like an
	// unbound key whose default scope is "all".
	gateway := bound == "gateway"
	if gateway {
		bound = ""
	}
	if requested != "" {
		if bound != "" && requested != bound {
			return "", fmt.Errorf("this API key is bound to the %s exit and cannot query the %s exit", bound, requested)
		}
		return requested, nil
	}
	if bound != "" {
		return bound, nil
	}
	if gateway {
		return "all", nil
	}
	if s.realm != nil {
		if active := strings.ToLower(strings.TrimSpace(s.realm.Active(ctx))); active != "" {
			return active, nil
		}
	}
	if s.usage != nil {
		if active := strings.ToLower(strings.TrimSpace(s.usage.DefaultRealmValue())); active != "" {
			return active, nil
		}
	}
	if s.opts.Media != nil {
		if active := strings.ToLower(strings.TrimSpace(s.opts.Media.Config().Realm)); active != "" {
			return active, nil
		}
	}
	return "all", nil
}

func mcpAccountSet(allowed []string) map[string]bool {
	if len(allowed) == 0 {
		return nil
	}
	out := make(map[string]bool, len(allowed))
	for _, uid := range allowed {
		out[strings.TrimSpace(uid)] = true
	}
	return out
}

type mcpCreditGroup struct {
	provider string
	realm    string
	total    float64
	enabled  int
	known    int
}

// mcpCreditBalance aggregates the providers' cached credit snapshots. It never
// calls an upstream refresh, and a provider with no known snapshot contributes
// nothing so the result stays null instead of pretending the balance is zero.
//
// Providers report credits in their own unit (WorkBuddy remain/size, CodeArts
// remain/amount), so a single-realm result may sum one provider's unit while
// realm "all" deliberately returns a null aggregate plus a per-provider/realm
// breakdown instead of adding incompatible units together.
func (s *Server) mcpCreditBalance(ctx context.Context, realm string, allowed []string) map[string]any {
	allowedSet := mcpAccountSet(allowed)
	groups := make([]*mcpCreditGroup, 0)
	index := map[string]*mcpCreditGroup{}
	enabled, known := 0, 0
	for _, provider := range s.providers {
		source, ok := provider.(providers.NotificationAccountProvider)
		if !ok {
			continue
		}
		rows, err := source.NotificationAccounts(ctx)
		if err != nil {
			continue
		}
		providerID := strings.TrimSpace(provider.ID())
		for _, row := range rows {
			if row.Disabled {
				continue
			}
			rowRealm := strings.ToLower(strings.TrimSpace(row.Realm))
			if realm != "" && realm != "all" && rowRealm != realm {
				continue
			}
			if allowedSet != nil && !allowedSet[strings.TrimSpace(row.UID)] {
				continue
			}
			key := providerID + "\x1f" + rowRealm
			group := index[key]
			if group == nil {
				group = &mcpCreditGroup{provider: providerID, realm: rowRealm}
				index[key] = group
				groups = append(groups, group)
			}
			group.enabled++
			enabled++
			// NotificationAccount uses zero remain/total to mean "no known
			// snapshot", so a zero pair stays unknown rather than a zero balance.
			if row.CreditsRemain == 0 && row.CreditsTotal == 0 {
				continue
			}
			if math.IsNaN(row.CreditsRemain) || math.IsInf(row.CreditsRemain, 0) || row.CreditsRemain < 0 {
				continue
			}
			group.total += row.CreditsRemain
			group.known++
			known++
		}
	}

	if realm != "all" {
		total := 0.0
		for _, group := range groups {
			total += group.total
		}
		var balance any
		if known > 0 {
			balance = math.Round(total*100) / 100
		}
		return map[string]any{
			"balance":                   balance,
			"unit":                      "credit",
			"realm":                     realm,
			"accounts_enabled":          enabled,
			"accounts_with_credit_data": known,
		}
	}

	breakdown := make([]map[string]any, 0, len(groups))
	for _, group := range groups {
		var balance any
		if group.known > 0 {
			balance = math.Round(group.total*100) / 100
		}
		breakdown = append(breakdown, map[string]any{
			"provider":                  group.provider,
			"realm":                     group.realm,
			"balance":                   balance,
			"unit":                      "credit",
			"accounts_enabled":          group.enabled,
			"accounts_with_credit_data": group.known,
		})
	}
	sort.SliceStable(breakdown, func(i, j int) bool {
		leftRealm := breakdown[i]["realm"].(string)
		rightRealm := breakdown[j]["realm"].(string)
		if leftRealm != rightRealm {
			return leftRealm < rightRealm
		}
		return breakdown[i]["provider"].(string) < breakdown[j]["provider"].(string)
	})
	return map[string]any{
		"balance":                   nil,
		"unit":                      "credit",
		"realm":                     "all",
		"accounts_enabled":          enabled,
		"accounts_with_credit_data": known,
		"breakdown":                 breakdown,
	}
}

type mcpRemainingTotal struct {
	realm     string
	model     string
	budget    any
	total     int64
	hasTotal  bool
	pairs     int64
	available int64
	cooling   int64
	unknown   int64
	estimated int64
}

var mcpRemainingRowKeys = []string{
	"uid", "nickname", "realm", "model", "used", "budget",
	"budget_min", "budget_max", "samples", "remaining", "used_pct",
	"window_start", "window_iso", "reset_at", "reset_iso",
	"cooling", "estimated",
}

func mcpIntValue(value any) (int64, bool) {
	switch typed := value.(type) {
	case int:
		return int64(typed), true
	case int64:
		return typed, true
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) {
			return 0, false
		}
		return int64(typed), true
	case json.Number:
		number, err := typed.Int64()
		return number, err == nil
	default:
		return 0, false
	}
}

func mcpBoolValue(value any) bool {
	flag, _ := value.(bool)
	return flag
}

func mcpRemainingRows(value any) []map[string]any {
	switch typed := value.(type) {
	case []map[string]any:
		return typed
	case []any:
		out := make([]map[string]any, 0, len(typed))
		for _, item := range typed {
			if row, ok := item.(map[string]any); ok {
				out = append(out, row)
			}
		}
		return out
	default:
		return nil
	}
}

// mcpModelRemaining filters the existing 24h local estimate by realm, account
// allow-list and a lowercase model substring, then re-aggregates the totals.
// The cached payload is copied before redaction so no reader sees masked names.
func (s *Server) mcpModelRemaining(ctx context.Context, realm, needle string, allowed []string) (map[string]any, error) {
	if s.usage == nil {
		return nil, errors.New("usage service is unavailable")
	}
	snapshot, err := s.usage.Remaining(ctx)
	if err != nil {
		return nil, err
	}
	allowedSet := mcpAccountSet(allowed)
	rows := make([]map[string]any, 0)
	totals := map[string]*mcpRemainingTotal{}
	estimated := false
	for _, row := range mcpRemainingRows(snapshot["rows"]) {
		uid := strings.TrimSpace(stringPayload(row, "uid"))
		if allowedSet != nil && !allowedSet[uid] {
			continue
		}
		rowRealm := strings.TrimSpace(stringPayload(row, "realm"))
		if realm != "" && realm != "all" && !strings.EqualFold(rowRealm, realm) {
			continue
		}
		model := strings.TrimSpace(stringPayload(row, "model"))
		if needle != "" && !strings.Contains(strings.ToLower(model), needle) {
			continue
		}
		copied := make(map[string]any, len(mcpRemainingRowKeys))
		for _, key := range mcpRemainingRowKeys {
			if value, ok := row[key]; ok {
				copied[key] = value
			}
		}
		rows = append(rows, copied)
		if mcpBoolValue(row["estimated"]) {
			estimated = true
		}
		key := rowRealm + "\x1f" + model
		total := totals[key]
		if total == nil {
			total = &mcpRemainingTotal{
				realm: rowRealm, model: model, budget: row["budget"],
			}
			totals[key] = total
		}
		total.pairs++
		if mcpBoolValue(row["cooling"]) {
			total.cooling++
		}
		if mcpBoolValue(row["estimated"]) {
			total.estimated++
		}
		if remaining, ok := mcpIntValue(row["remaining"]); ok {
			total.total += remaining
			total.hasTotal = true
			if !mcpBoolValue(row["cooling"]) {
				total.available++
			}
		} else {
			total.unknown++
		}
	}

	models := make([]map[string]any, 0, len(totals))
	for _, total := range totals {
		var totalRemaining any
		if total.hasTotal {
			totalRemaining = total.total
		}
		models = append(models, map[string]any{
			"realm": total.realm, "model": total.model,
			"total_remaining": totalRemaining, "budget": total.budget,
			"pairs": total.pairs, "available": total.available,
			"cooling": total.cooling, "unknown": total.unknown,
			"estimated": total.estimated,
		})
	}
	sort.SliceStable(models, func(i, j int) bool {
		left, _ := mcpIntValue(models[i]["total_remaining"])
		right, _ := mcpIntValue(models[j]["total_remaining"])
		leftKnown := models[i]["total_remaining"] != nil
		rightKnown := models[j]["total_remaining"] != nil
		if leftKnown != rightKnown {
			return leftKnown
		}
		if leftKnown && left != right {
			return left > right
		}
		if models[i]["realm"].(string) != models[j]["realm"].(string) {
			return models[i]["realm"].(string) < models[j]["realm"].(string)
		}
		return models[i]["model"].(string) < models[j]["model"].(string)
	})

	var filter any
	if needle != "" {
		filter = needle
	}
	payload := map[string]any{
		"realm":          realm,
		"model_filter":   filter,
		"window_seconds": snapshot["window_seconds"],
		"generated_at":   snapshot["generated_at"],
		"generated_iso":  snapshot["generated_iso"],
		"estimated":      estimated,
		"models":         models,
		"rows":           rows,
	}
	redacted, ok := logs.RedactPanelJSON(payload).(map[string]any)
	if !ok {
		return payload, nil
	}
	return redacted, nil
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
				"realm": map[string]any{"type": "string", "enum": []string{"cn", "intl", "raccoon"}},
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
			"name": "get_credit_balance",
			"description": "Read the cached account credit balance summary without an upstream request or credit spend. " +
				"A null balance means no valid snapshot yet, not zero. realm \"all\" returns balance null plus a per-provider/realm breakdown because providers use different credit units.",
			"inputSchema": object(map[string]any{
				"realm": map[string]any{"type": "string", "enum": []string{"cn", "intl", "codearts", "raccoon", "all"}},
			}),
		},
		{
			"name": "get_model_remaining",
			"description": "Read the local 24h rolling model remaining estimate and account availability without an upstream request or credit spend. " +
				"The model filter is a lowercase substring match.",
			"inputSchema": object(map[string]any{
				"model": map[string]any{"type": "string"},
				"realm": map[string]any{"type": "string", "enum": []string{"cn", "intl", "codearts", "raccoon", "all"}},
			}),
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
