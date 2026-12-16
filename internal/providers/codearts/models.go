package codearts

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"
)

const (
	canonicalOneZeroOneSeven = "deepseek-v4.1-flash-1017"

	// modelsCatalogFetchTimeout is v1 model_entries' 8-second discovery
	// timeout for the provider-wide /v1/models refresh.
	modelsCatalogFetchTimeout = 8 * time.Second

	// maxCatalogTTLSeconds matches v1's CATALOG_TTL ceiling even when the
	// user configures a longer models_ttl_seconds.
	maxCatalogTTLSeconds = 3600.0
)

// Models returns the provider-wide `/v1/models` catalogue: the union of every
// enabled account's last-good catalogue plus the published official and
// benefit-seed models. Disabled and manual-disabled accounts are skipped
// exactly like v1. Refreshes honor cfg.ModelsTTLSeconds (300 seconds by
// default, capped at one hour); force bypasses the TTL and failure backoff. A
// failed refresh keeps the account's last good catalogue. Discovery failures
// never fail the whole catalogue.
func (p *Provider) Models(ctx context.Context, force bool) ([]Model, error) {
	if p == nil {
		return nil, errors.New("codearts: provider is nil")
	}
	if ctx == nil {
		return nil, errors.New("codearts: model catalog requires a context")
	}
	// /v1/models is read through the provider directly, so it must observe the
	// same live settings as provider admin/health routes. Without this reload,
	// an external settings edit would leave the disabled-realm gate stale.
	cfg, err := p.applySettings()
	if err != nil {
		return nil, err
	}
	if !cfg.Enabled {
		// v1 gates the realm's /v1/models route before reading a catalogue.
		// Returning the seed set while disabled would advertise a realm that
		// cannot serve chat.
		return nil, &APIError{
			Kind:    KindRealmDisabled,
			Status:  http.StatusServiceUnavailable,
			Message: disabledAdminMessage,
		}
	}

	sets := make([][]Model, 0)
	if p.pool != nil {
		for _, account := range p.pool.Accounts() {
			account.mu.Lock()
			disabled := account.removed || account.State.Disabled || account.State.ManualDisabled
			prior := cloneModels(account.Models)
			fetchedAt := account.modelsFetchedAt
			attemptedAt := account.modelsAttemptedAt
			account.mu.Unlock()
			if disabled {
				continue
			}
			// Match v1's model_entries: ensure the token before every refresh
			// decision. A refresh failure does not fail the catalogue.
			if p.tokenManager != nil {
				_ = p.tokenManager.Ensure(ctx, account)
			}

			models := prior
			if force || len(prior) == 0 || !p.catalogFresh(catalogLastAttempt(fetchedAt, attemptedAt)) {
				// Use v1 model_entries' 8-second discovery budget. The account
				// flight coalesces concurrent callers and rechecks freshness
				// under the account lock.
				refreshed, _ := p.ensureModelsForCatalog(ctx, account, force)
				if len(refreshed) > 0 {
					models = refreshed
				}
			}
			if len(models) > 0 {
				sets = append(sets, models)
			}
		}
	}

	merged := mergeModelCatalogs(sets...)
	if p.Station().ID == Mainland.ID {
		merged = mergeModelCatalogs(merged, officialCoreModels(), benefitSeedCoreModels())
	}
	return p.wireModels(merged), nil
}

func (p *Provider) ensureModelsForCatalog(ctx context.Context, account *Account, force bool) ([]Model, error) {
	refreshCtx, cancel := context.WithTimeout(ctx, modelsCatalogFetchTimeout)
	defer cancel()
	return p.ensureModels(refreshCtx, account, force)
}

// wireModels formats the merged core catalogue into the v1 `/v1/models` wire
// entries. Display IDs are preserved exactly; only CanonicalModel and the
// agent-picker helper lowercase them.
func (p *Provider) wireModels(models []Model) []Model {
	now := p.catalogNow()
	created := now.Unix()
	out := make([]Model, 0, len(models))
	for _, item := range models {
		id := strings.TrimSpace(modelText(item["id"]))
		if id == "" {
			continue
		}
		name := strings.TrimSpace(modelTruthyText(item["name"]))
		if name == "" {
			name = id
		}
		wireID := id
		if strings.EqualFold(id, canonicalOneZeroOneSeven) {
			// The upstream-observed live spelling is lowercase, but the v1
			// /v1/models contract advertises the display id. Chat and the agent
			// picker use the lowercase alias instead.
			wireID = "DeepSeek-V4.1-Flash-1017"
			if strings.EqualFold(name, canonicalOneZeroOneSeven) {
				name = wireID
			}
		}
		entry := Model{
			"id":       wireID,
			"object":   "model",
			"created":  created,
			"owned_by": p.Station().ProviderID,
			"provider": p.Station().ProviderID,
			"name":     name,
		}

		contextWindow := modelInt(item["context_window"])
		maxTokens := modelInt(item["max_tokens"])
		if contextWindow == 0 || maxTokens == 0 {
			fallback := workbuddyFallbackLimits[strings.ToLower(id)]
			if contextWindow == 0 {
				contextWindow = fallback[0]
			}
			if maxTokens == 0 {
				maxTokens = fallback[1]
			}
		}
		if contextWindow > 0 {
			entry["context_window"] = contextWindow
			entry["context_length"] = contextWindow
			entry["max_input_tokens"] = contextWindow
		}
		if maxTokens > 0 {
			entry["max_tokens"] = maxTokens
			entry["max_output_tokens"] = maxTokens
			entry["max_completion_tokens"] = maxTokens
			entry["max_output"] = maxTokens
		}
		if modelBool(item["benefit"]) {
			entry["benefit"] = true
		}

		rate, rateNote, peakRate, offpeakRate := codeartsCreditInfo(id, now)
		switch {
		case rate != "":
			entry["credits"] = "x" + rate
			entry["credits_peak"] = "x" + peakRate
			entry["credits_offpeak"] = "x" + offpeakRate
			if rateNote != "" {
				entry["credits_note"] = rateNote
			}
		case strings.TrimSpace(modelText(item["credits"])) != "":
			entry["credits"] = strings.TrimSpace(modelText(item["credits"]))
		}

		supports, hasSupports := item["supports_images"].(bool)
		if !hasSupports {
			supports = knownVision(id)
		}
		vision := supports
		efforts := reasoningEfforts[strings.ToLower(id)]
		reasoning := len(efforts) > 0
		inputs := []string{"text"}
		if vision {
			inputs = append(inputs, "image")
		}

		capabilities := map[string]any{
			"vision":     vision,
			"tool_calls": true,
		}
		if reasoning {
			// v1 only advertises reasoning keys for models with an effort list.
			capabilities["reasoning"] = true
			entry["supports_reasoning"] = true
		}
		entry["capabilities"] = capabilities
		entry["supports_vision"] = vision
		entry["supports_images"] = vision
		entry["supports_tool_calls"] = true
		entry["vision"] = vision
		entry["multimodal"] = vision
		entry["abilities"] = map[string]any{
			"vision":        vision,
			"functionCall":  true,
			"function_call": true,
		}
		entry["input_modalities"] = inputs
		entry["output_modalities"] = []string{"text"}
		entry["modalities"] = map[string]any{
			"input":  inputs,
			"output": []string{"text"},
		}
		entry["architecture"] = map[string]any{
			"input_modalities":  inputs,
			"output_modalities": []string{"text"},
			"modality":          strings.Join(inputs, "+") + "->text",
		}
		if description := strings.TrimSpace(modelText(item["desc"])); description != "" {
			entry["description"] = description
		}
		if category := strings.TrimSpace(modelText(item["model_category"])); category != "" {
			entry["category"] = category
		}
		if reasoning {
			entry["reasoning_efforts"] = append([]string(nil), efforts...)
			entry["reasoning_can_disable"] = chatContainsString(efforts, "none")
		}
		if strings.EqualFold(id, "glm-5.3-flash") {
			entry["reasoning_can_disable"] = false
			entry["always_reasoning"] = true
		}
		out = append(out, entry)
	}
	return out
}

// CanonicalModel resolves a client-supplied model id to the exact spelling
// v1 would send upstream: a discovered catalogue id first, then the known
// seed/static aliases. The 1017 model is the one explicit exception: the
// upstream-observed lowercase spelling is the canonical chat/agent id even
// when the `/v1/models` catalogue advertises the display spelling.
func CanonicalModel(account *Account, model string) string {
	mid := strings.TrimSpace(model)
	if mid == "" {
		return ""
	}
	lower := strings.ToLower(mid)
	if lower == canonicalOneZeroOneSeven {
		return canonicalOneZeroOneSeven
	}
	if account != nil {
		account.mu.Lock()
		for _, item := range account.Models {
			id := strings.TrimSpace(modelText(item["id"]))
			if strings.ToLower(id) == lower {
				account.mu.Unlock()
				return id
			}
		}
		account.mu.Unlock()
	}
	for _, seed := range seedKnownModels {
		if strings.ToLower(seed) == lower {
			return seed
		}
	}
	for _, seed := range seedBenefitModels {
		if strings.ToLower(seed) == lower {
			return seed
		}
	}
	if canonical, ok := canonicalStaticModels[lower]; ok {
		return canonical
	}
	return mid
}

// AgentPickerModels returns the catalogue as the agent/one-click picker needs
// it. v1 lowercases only the CodeArts official console ids; live/builtin ids
// keep their original spelling. The lowercase 1017 alias is always present,
// while the `/v1/models` catalogue keeps upstream display ids.
func (p *Provider) AgentPickerModels(ctx context.Context, force bool) ([]Model, error) {
	models, err := p.Models(ctx, force)
	if err != nil {
		return nil, err
	}
	official := officialModelKeySet()
	out := make([]Model, 0, len(models)+1)
	seen := make(map[string]bool, len(models)+1)
	for _, item := range models {
		id := strings.TrimSpace(modelText(item["id"]))
		if id == "" {
			continue
		}
		key := strings.ToLower(id)
		pickerID := id
		if official[key] {
			pickerID = key
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		entry := cloneModel(item)
		entry["id"] = pickerID
		out = append(out, entry)
	}
	if !seen[canonicalOneZeroOneSeven] {
		out = append(out, Model{
			"id":   canonicalOneZeroOneSeven,
			"name": "DeepSeek-V4.1-Flash-1017",
		})
	}
	return out, nil
}

func officialModelKeySet() map[string]bool {
	out := make(map[string]bool, len(codeartsOfficialModels))
	for _, id := range codeartsOfficialModels {
		out[strings.ToLower(id)] = true
	}
	return out
}

// AgentOfficialModels returns the v1 picker-only CodeArts ids in official
// order. v1 appends these after the WorkBuddy catalogue when the exit is
// configured; it does not read the live CodeArts catalogue on this path.
func (p *Provider) AgentOfficialModels() []Model {
	if p == nil {
		return nil
	}
	cfg, err := p.applySettings()
	if err != nil || !cfg.Enabled {
		return nil
	}
	out := make([]Model, 0, len(codeartsOfficialModels))
	for _, id := range codeartsOfficialModels {
		out = append(out, Model{"id": strings.ToLower(id), "name": id})
	}
	return out
}

func (p *Provider) modelsTTL() time.Duration {
	seconds := defaultModelsTTLSeconds
	if p != nil && p.pool != nil {
		p.pool.mu.RLock()
		configured := p.pool.cfg.ModelsTTLSeconds
		p.pool.mu.RUnlock()
		if configured > 0 && !math.IsNaN(configured) && !math.IsInf(configured, 0) {
			seconds = configured
		}
	}
	if seconds > maxCatalogTTLSeconds {
		seconds = maxCatalogTTLSeconds
	}
	return time.Duration(seconds * float64(time.Second))
}

// codeartsCreditInfo returns (current rate, note, peak rate, off-peak rate).
func codeartsCreditInfo(mid string, now time.Time) (string, string, string, string) {
	key := strings.ToLower(strings.TrimSpace(mid))
	if peak, ok := codeartsPeakCredits[key]; ok {
		hour := now.In(time.Local).Hour()
		rate := peak[1]
		if hour >= 8 && hour <= 20 {
			rate = peak[0]
		}
		note := fmt.Sprintf("peak %sx / off-peak %sx", peak[0], peak[1])
		return rate, note, peak[0], peak[1]
	}
	rate := codeartsCredits[key]
	return rate, "", rate, rate
}

// Context/image budget constants from v2.4.5.
const (
	// contextPromptBytesPerToken is the measured text density for this
	// deployment. The estimate only decides whether to shrink an output
	// reservation, so it is deliberately slightly optimistic.
	contextPromptBytesPerToken = 3.6

	// contextMinOutputReserve is the smallest answer worth sending. Below it
	// the request is refused with an actionable message instead of a truncated
	// reply.
	contextMinOutputReserve int64 = 1024

	// maxRequestImageBytes is the measured encoded-image ceiling. The upstream
	// accepts 9.03 MB and rejects 10.10 MB; 9.5 MiB is the tightest safe value.
	maxRequestImageBytes int64 = 9961472
)

// contextWindowFallbacks covers CodeArts model ids the bundled tables do not
// list. A freshly started gateway has an empty account catalogue and can
// receive chat before the first discovery finishes, so the guard must not
// silently do nothing during that window.
var contextWindowFallbacks = map[string]int64{
	"deepseek-v4.1-flash-1017": 1048576,
}

// chatContextLimit returns the model's prompt+completion window. Lookup order:
// the account catalogue, exact-id fallbacks, then the bundled WorkBuddy tables
// (also tried with a trailing -<digits> build suffix stripped). Zero means
// unknown and callers must not guess.
func chatContextLimit(account *Account, model string) int64 {
	key := strings.ToLower(strings.TrimSpace(model))
	if account != nil && key != "" {
		account.mu.Lock()
		models := cloneModels(account.Models)
		account.mu.Unlock()
		for _, item := range models {
			id := strings.ToLower(strings.TrimSpace(modelText(item["id"])))
			if id != key {
				continue
			}
			for _, field := range []string{"context_window", "context_length", "max_input_tokens"} {
				if value := modelInt(item[field]); value > 0 {
					return value
				}
			}
		}
	}
	candidates := []string{key}
	if base := chatBaseModelID(key); base != "" && base != key {
		candidates = append(candidates, base)
	}
	// Exact ids win over the base-name lookup: a dated build can have a
	// different window from its base name.
	for _, candidate := range candidates {
		if value := contextWindowFallbacks[candidate]; value > 0 {
			return value
		}
	}
	for _, candidate := range candidates {
		if limits, ok := workbuddyFallbackLimits[candidate]; ok && limits[0] > 0 {
			return limits[0]
		}
	}
	return 0
}

// chatBaseModelID strips a trailing -<at least 3 digits> build suffix.
func chatBaseModelID(model string) string {
	index := strings.LastIndex(model, "-")
	if index < 0 || index == len(model)-1 {
		return ""
	}
	suffix := model[index+1:]
	if len(suffix) < 3 {
		return ""
	}
	for _, r := range suffix {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return model[:index]
}

// estimateChatPromptTokens roughly sizes the prompt so the output reservation
// can be fitted. Image payloads are excluded from the text byte count and
// charged a fixed per-image allowance instead; a naive bytes/token count would
// over-estimate screenshots by two orders of magnitude.
func estimateChatPromptTokens(body map[string]any) int64 {
	textBytes, images := chatPromptTextBytes(body)
	return int64(float64(textBytes)/contextPromptBytesPerToken) + images*1500
}

func chatPromptTextBytes(value any) (int64, int64) {
	switch typed := value.(type) {
	case string:
		return int64(len(typed)), 0
	case []any:
		var text, images int64
		for _, item := range typed {
			itemText, itemImages := chatPromptTextBytes(item)
			text += itemText
			images += itemImages
		}
		return text, images
	case []map[string]any:
		var text, images int64
		for _, item := range typed {
			itemText, itemImages := chatPromptTextBytes(item)
			text += itemText
			images += itemImages
		}
		return text, images
	case map[string]any:
		if chatImagePart(typed) {
			images := int64(1)
			var text int64
			for key, item := range typed {
				if key == "image_url" || key == "url" || key == "source" || key == "data" {
					continue
				}
				keyText, keyImages := chatPromptTextBytes(key)
				itemText, itemImages := chatPromptTextBytes(item)
				text += keyText + itemText
				images += keyImages + itemImages
			}
			return text, images
		}
		var text, images int64
		for _, item := range typed {
			itemText, itemImages := chatPromptTextBytes(item)
			text += itemText
			images += itemImages
		}
		return text, images
	case nil:
		return 0, 0
	default:
		return int64(len(modelText(value))), 0
	}
}

func chatImagePart(part map[string]any) bool {
	switch strings.ToLower(strings.TrimSpace(modelText(part["type"]))) {
	case "image_url", "input_image", "image":
		return true
	}
	_, hasImage := part["image_url"]
	return hasImage
}

// fitChatContextWindow shrinks the output reservation when prompt + completion
// exceeds the model window. An explicit client max_tokens is only ever shrunk.
// When even the minimum reserve cannot fit, it returns an actionable 400.
func fitChatContextWindow(account *Account, model string, body map[string]any) *APIError {
	context := chatContextLimit(account, model)
	if context <= 0 {
		return nil
	}

	prompt := estimateChatPromptTokens(body)
	key := ""
	if value, ok := body["max_tokens"]; ok && value != nil {
		key = "max_tokens"
	} else if value, ok := body["max_completion_tokens"]; ok && value != nil {
		key = "max_completion_tokens"
	}
	reserve := chatOutputTokenLimit(account, model)
	if key != "" {
		if explicit := modelInt(body[key]); explicit > 0 {
			reserve = explicit
		}
	}
	if reserve <= 0 {
		return nil
	}

	available := context - prompt
	if available >= reserve {
		return nil
	}
	if available < contextMinOutputReserve {
		return &APIError{
			Kind:   KindBadRequest,
			Status: http.StatusBadRequest,
			Code:   "context_window_exceeded",
			Message: fmt.Sprintf(
				"对话上下文超出模型上限：估算 prompt 约 %d tokens，模型上下文窗口 %d tokens，放不下最小输出预留 %d tokens。请压缩对话历史后重试（客户端一般有 /compact 或新建会话）。",
				prompt, context, contextMinOutputReserve),
		}
	}
	if key == "" {
		key = "max_tokens"
	}
	body[key] = available
	return nil
}

// chatImagePayloadBytes sums the encoded base64 image payload across the
// request body. Only image parts are charged; text is never included.
func chatImagePayloadBytes(body map[string]any) int64 {
	var total int64
	var walk func(value any)
	walk = func(value any) {
		switch typed := value.(type) {
		case []any:
			for _, item := range typed {
				walk(item)
			}
		case []map[string]any:
			for _, item := range typed {
				walk(item)
			}
		case map[string]any:
			if chatImagePart(typed) {
				total += chatImagePartPayloadBytes(typed)
				return
			}
			for _, item := range typed {
				walk(item)
			}
		}
	}
	walk(body)
	return total
}

func chatImagePartPayloadBytes(part map[string]any) int64 {
	raw := part["image_url"]
	if raw == nil {
		raw = part["url"]
	}
	if raw == nil {
		raw = part["source"]
	}
	blob := ""
	switch typed := raw.(type) {
	case map[string]any:
		blob = modelText(typed["url"])
		if blob == "" {
			blob = modelText(typed["data"])
		}
		if blob == "" {
			if nested, ok := typed["source"].(map[string]any); ok {
				blob = modelText(nested["data"])
			}
		}
	case nil:
	default:
		blob = modelText(typed)
	}
	if blob == "" {
		blob = modelText(part["data"])
	}
	return int64(len(blob))
}

// checkChatImageBudget refuses a request whose encoded images exceed the
// upstream's tolerance. Without this the request spends 15-140 seconds
// upstream and only then receives the opaque "request param is invalid" 400.
func checkChatImageBudget(body map[string]any) *APIError {
	total := chatImagePayloadBytes(body)
	if total <= maxRequestImageBytes {
		return nil
	}
	return &APIError{
		Kind:   KindBadRequest,
		Status: http.StatusBadRequest,
		Code:   "image_payload_too_large",
		Message: fmt.Sprintf(
			"本次请求的图片总量 %.1f MB，超过本网关的限制 %.1f MB（上游约在 9.5~10 MB 之间开始拒绝）。请减少截图数量或先压缩图片再重试（例如先裁剪到需要的区域）。",
			float64(total)/1048576.0, float64(maxRequestImageBytes)/1048576.0),
	}
}
