package raccoon

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/accountstate"
	"github.com/ayeaaaa/mix2api-v2/internal/core/secrets"
	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

const (
	// accountRealm is the v1 wire value for every Raccoon account view.
	accountRealm = "raccoon"

	// maxNoteRunes mirrors v1's note[:200] truncation.
	maxNoteRunes = 200
)

var (
	// ErrCredentialsChanged aborts a refresh whose captured credential
	// generation no longer matches (re-import, delete, or another credential
	// write). Proxy-only bindings never invalidate a refresh.
	ErrCredentialsChanged = errors.New("raccoon: account credentials changed during token refresh")

	// ErrAccountDeleted aborts credential work after Remove has tombstoned the
	// account, so a stale handler cannot recreate the auth file.
	ErrAccountDeleted = errors.New("raccoon: account was deleted")
)

// CreditsSnapshot is the provider-private public credit snapshot. The wire
// shape matches v1's _public_credits: only normalized counters and recent
// events are exposed; upstream IDs and credentials never enter this type.
type CreditsSnapshot struct {
	Available       any              `json:"available"`
	Remain          any              `json:"remain"`
	Amount          any              `json:"amount"`
	Used            any              `json:"used"`
	Daily           any              `json:"daily"`
	Monthly         any              `json:"monthly"`
	Reward          any              `json:"reward"`
	Topup           any              `json:"topup"`
	EnterpriseTopup any              `json:"enterprise_topup"`
	Total           any              `json:"total"`
	TodayUsed       any              `json:"today_used"`
	WeekUsed        any              `json:"week_used"`
	Unit            any              `json:"unit"`
	FetchedAt       any              `json:"fetched_at"`
	Recent          []map[string]any `json:"recent"`
}

// PointsTaskState is one point task's public key/status pair.
type PointsTaskState struct {
	Key    string `json:"key"`
	Status string `json:"status"`
}

// PointsInvite is the non-sensitive invite summary. The invite code itself is
// never part of this type.
type PointsInvite struct {
	GrantedPoints           any `json:"granted_points"`
	RegisterRewardPoints    any `json:"register_reward_points"`
	RegisteredInviteeCount  any `json:"registered_invitee_count"`
	RemainingRewardInvitees any `json:"remaining_reward_invitees"`
}

// PointsTasks is the provider-private public task snapshot. The wire shape
// matches v1's _public_point_tasks: task keys/statuses and invite counters only,
// and never the invite code itself.
type PointsTasks struct {
	NewUser   []PointsTaskState `json:"new_user"`
	Invitee   []PointsTaskState `json:"invitee"`
	Invite    PointsInvite      `json:"invite"`
	FetchedAt float64           `json:"fetched_at"`
}

// Account is one Raccoon account's credentials, generic state, provider-owned
// snapshots, and runtime scheduler fields.
//
// Auth and State are the v1-shaped persistent documents. The guard fields are
// shared settings projected per account by the pool; they are not persisted.
//
// Lock order: authOpsMu -> credentialMu -> mu. Pool.mu is never held while
// credentialMu is acquired, and stateMu is never held with credentialMu.
// credentialMu serializes auth-file writes and guards Path, Deleted, and
// authGeneration; it is not held across refresh network I/O. Auth and State
// are guarded by mu.
//
// The provider-private points locks are leaves with respect to mu: they are
// never acquired while mu is held, and they may acquire credentialMu/mu through
// TokenManager.Ensure or a snapshot publish. The auto-claim lock may hold the
// tasks and credits locks while it refreshes; nothing acquires autoClaimMu from
// those paths. A caller may hold at most one of creditsMu/tasksMu at a time.
type Account struct {
	Auth        Auth
	State       accountstate.State
	Path        string
	Credits     *CreditsSnapshot
	PointsTasks *PointsTasks
	// DailyActive is today's daily-activity result, persisted in
	// accountstate.State.Extra["daily_active"].
	DailyActive map[string]any
	Models      []providers.Model

	ReserveCredits       int64
	DailyCreditLimit     int64
	DailyTokenLimit      int64
	ModelDailyTokenLimit int64
	DailyCreditsToday    *float64
	DailyTokensToday     *int64
	ModelDailyTokens     map[string]int64

	// proxy_slot is persisted in the auth document; proxy is the currently
	// resolved URL and is never exported raw through View.
	proxySlot string
	proxy     string

	// pool is the owner, used to remap UID-keyed runtime data after a refresh
	// rotates the JWT subject. It is nil for standalone test accounts.
	pool *Pool

	credentialMu sync.Mutex
	// Deleted is the Remove tombstone. It is read and written under
	// credentialMu; Acquire and credential writers reject the account.
	Deleted bool
	// authGeneration increases on refresh success, re-import, and removal. A
	// proxy-only change deliberately does not bump it. Guarded by credentialMu.
	authGeneration uint64
	// flightEpoch changes on re-import and removal so a fresh request cannot
	// join a tombstoned refresh flight owned by the same *Account.
	flightEpoch uint64

	// creditsMu serializes balance/bills fetches for one account so a cache
	// miss cannot stampede upstream. tasksMu does the same for task snapshots.
	// autoClaimMu serializes the whole auto-claim check and guards autoClaimAt.
	// creditsFetchedAt and tasksFetchedAt are exact TTL stamps guarded by mu.
	creditsMu        sync.Mutex
	tasksMu          sync.Mutex
	autoClaimMu      sync.Mutex
	dailyActiveMu    sync.Mutex
	creditsFetchedAt time.Time
	tasksFetchedAt   time.Time
	autoClaimAt      time.Time
	// creditSeenBills is v1's per-account seen-bill guard for the post-DONE
	// per-request credit look-back. Bounded to the current page beyond the cap.
	creditBillMu    sync.Mutex
	creditSeenBills map[string]bool

	mu               sync.Mutex
	activeConcurrent int
	maxConcurrent    int
	lastUsed         time.Time

	// Runtime scheduling/rate-limit state. These fields are in-memory only,
	// matching upstream v2.5.2 (not persisted in state.json), and guarded by mu.
	rateErrCount   int
	recentRequests []time.Time
	recentHourly   []time.Time
	recent429s     []time.Time
	modelCoolUntil map[string]time.Time
	hourlyLimit    int
}

// AccountView is the v1-compatible public account row. It intentionally
// contains no credentials and no raw proxy URL.
type AccountView struct {
	Name               string           `json:"name"`
	UID                string           `json:"uid"`
	Nickname           string           `json:"nickname"`
	Realm              string           `json:"realm"`
	Disabled           bool             `json:"disabled"`
	NeedsRelogin       bool             `json:"needs_relogin"`
	SessionCapped      bool             `json:"session_capped"`
	Cooling            bool             `json:"cooling"`
	Until              string           `json:"until"`
	ErrCount           int              `json:"err_count"`
	Reason             string           `json:"reason"`
	LastError          string           `json:"last_error"`
	ActiveConcurrent   int              `json:"active_concurrent"`
	MaxConcurrent      int              `json:"max_concurrent"`
	HourlyLimit        int              `json:"hourly_limit"`
	HourlyUsed         int              `json:"hourly_used"`
	TokenRemaining     string           `json:"token_remaining"`
	ExpiresAt          string           `json:"expires_at"`
	Models             int              `json:"models"`
	Credits            *CreditsSnapshot `json:"credits"`
	PointsTasks        *PointsTasks     `json:"points_tasks"`
	DailyActive        any              `json:"daily_active"`
	Guard              string           `json:"guard"`
	ReserveCredits     int64            `json:"reserve_credits"`
	ReserveBlocked     bool             `json:"reserve_blocked"`
	DailyTokenLimit    int64            `json:"daily_token_limit"`
	DailyTokensToday   *int64           `json:"daily_tokens_today"`
	DailyLimitBlocked  bool             `json:"daily_limit_blocked"`
	DailyCreditLimit   int64            `json:"daily_credit_limit"`
	DailyCreditsToday  *float64         `json:"daily_credits_today"`
	CreditLimitReached bool             `json:"credit_limit_reached"`
	ProxySlot          string           `json:"proxy_slot"`
	Proxy              string           `json:"proxy"`
	Note               string           `json:"note"`
	TasksEnabled       bool             `json:"tasks_enabled"`
	DeviceBound        string           `json:"device_bound"`
	ClientDeviceID     string           `json:"client_device_id"`
}

func cloneAnyMap(value map[string]any) map[string]any {
	if len(value) == 0 {
		return map[string]any{}
	}
	out := make(map[string]any, len(value))
	for key, item := range value {
		out[key] = item
	}
	return out
}

func dailyActiveFromState(state accountstate.State) map[string]any {
	raw := state.Extra["daily_active"]
	if len(raw) == 0 {
		return map[string]any{}
	}
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil || value == nil {
		return map[string]any{}
	}
	return value
}

// View returns the public v1-compatible snapshot. It redacts known credential
// values from reason/last_error and masks proxy userinfo.
func (a *Account) View() AccountView {
	return a.viewAt(time.Now())
}

// viewAt is View with an injectable clock for tests and deterministic callers.
func (a *Account) viewAt(now time.Time) AccountView {
	if a == nil {
		return AccountView{}
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	uid := strings.TrimSpace(a.Auth.UID)
	if uid == "" {
		uid = strings.TrimSpace(a.State.UID)
	}
	nickname := strings.TrimSpace(a.Auth.OfficeOrgName)
	if nickname == "" {
		nickname = uid
	}
	reason := a.State.Reason
	if reason == "" {
		reason = a.State.LastError
	}
	reason = secrets.Redact(reason, authSecretValues(a.Auth)...)
	lastError := secrets.Redact(a.State.LastError, authSecretValues(a.Auth)...)

	disabled := a.State.Disabled || a.State.ManualDisabled
	cooling := !disabled && now.Before(a.State.CoolUntil)
	until := ""
	if cooling && !a.State.CoolUntil.IsZero() {
		until = formatWireTime(a.State.CoolUntil)
	}

	expiry := effectiveExpiry(a.Auth)
	expiresAt := ""
	remaining := int64(0)
	if !expiry.IsZero() {
		expiresAt = formatWireTime(expiry)
		remaining = int64(expiry.Sub(now).Seconds())
		if remaining < 0 {
			remaining = 0
		}
	}

	credits := publicCredits(a.Credits)
	pointsTasks := publicPointsTasks(a.PointsTasks)

	view := AccountView{
		Name:               uid,
		UID:                uid,
		Nickname:           nickname,
		Realm:              accountRealm,
		Disabled:           disabled,
		NeedsRelogin:       a.State.DisabledBy == "auth" || a.Auth.SessionCapped,
		SessionCapped:      a.Auth.SessionCapped,
		Cooling:            cooling,
		Until:              until,
		ErrCount:           a.State.ErrCount,
		Reason:             reason,
		LastError:          lastError,
		ActiveConcurrent:   a.activeConcurrent,
		MaxConcurrent:      normalizedMaxConcurrent(a.maxConcurrent),
		HourlyLimit:        a.hourlyLimit,
		HourlyUsed:         a.hourlyRequestCountLocked(now),
		TokenRemaining:     formatTokenRemaining(remaining),
		ExpiresAt:          expiresAt,
		Models:             len(a.Models),
		Credits:            credits,
		PointsTasks:        pointsTasks,
		DailyActive:        cloneAnyMap(a.DailyActive),
		Guard:              a.guardBlockedLocked(""),
		ReserveCredits:     a.ReserveCredits,
		ReserveBlocked:     a.reserveBlockedLocked(),
		DailyTokenLimit:    a.DailyTokenLimit,
		DailyTokensToday:   copyInt64Pointer(a.DailyTokensToday),
		DailyLimitBlocked:  a.dailyLimitBlockedLocked(),
		DailyCreditLimit:   a.DailyCreditLimit,
		DailyCreditsToday:  copyFloat64Pointer(a.DailyCreditsToday),
		CreditLimitReached: a.creditLimitReachedLocked(),
		ProxySlot:          a.proxySlot,
		Proxy:              maskProxyURL(a.proxy),
		Note:               a.State.Note,
		TasksEnabled:       a.State.TasksEnabled,
		DeviceBound:        a.Auth.DeviceBound,
		ClientDeviceID:     a.Auth.ClientDeviceID,
	}
	return view
}

// Healthy reports whether the account may serve a request at now. Manual
// disable is checked directly as well as through Disabled so an inconsistent
// persisted pair cannot re-enable an account. Expired tokens stay selectable
// so TokenManager.Ensure can refresh them.
func (a *Account) Healthy(now time.Time) bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.healthyLocked(now)
}

func (a *Account) healthyLocked(now time.Time) bool {
	return !a.State.Disabled && !a.State.ManualDisabled &&
		!a.Auth.SessionCapped && !a.State.CoolUntil.After(now)
}

// Ready reports whether the account is healthy, the model is not cooling, and
// every active guard allows model.
func (a *Account) Ready(now time.Time, model string) bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.healthyLocked(now) && !a.modelCoolingLocked(model, now) &&
		a.guardBlockedLocked(model) == ""
}

// ReserveBlocked reports the v1 low-credit guard. An unknown balance never
// blocks.
func (a *Account) ReserveBlocked() bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.reserveBlockedLocked()
}

func (a *Account) reserveBlockedLocked() bool {
	if a.ReserveCredits <= 0 || a.Credits == nil {
		return false
	}
	remain, ok := numericValue(a.Credits.Remain)
	if !ok {
		return false
	}
	return int64(remain) <= a.ReserveCredits
}

// DailyLimitBlocked reports whether today's token usage reached the daily
// token limit.
func (a *Account) DailyLimitBlocked() bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.dailyLimitBlockedLocked()
}

func (a *Account) dailyLimitBlockedLocked() bool {
	return a.DailyTokenLimit > 0 &&
		a.DailyTokensToday != nil &&
		*a.DailyTokensToday >= a.DailyTokenLimit
}

// ModelDailyLimitBlocked reports whether model's daily token usage reached
// the per-model limit.
func (a *Account) ModelDailyLimitBlocked(model string) bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.modelDailyLimitBlockedLocked(model)
}

func (a *Account) modelDailyLimitBlockedLocked(model string) bool {
	model = strings.TrimSpace(model)
	if a.ModelDailyTokenLimit <= 0 || model == "" {
		return false
	}
	used, ok := a.ModelDailyTokens[model]
	if !ok {
		return false
	}
	return used >= a.ModelDailyTokenLimit
}

// CreditLimitReached reports whether today's credit usage reached the daily
// credit limit.
func (a *Account) CreditLimitReached() bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.creditLimitReachedLocked()
}

func (a *Account) creditLimitReachedLocked() bool {
	return a.DailyCreditLimit > 0 &&
		a.DailyCreditsToday != nil &&
		*a.DailyCreditsToday >= float64(a.DailyCreditLimit)
}

// CreditLimitBlocked mirrors v1: Raccoon has no free-model exemption, so a
// reached daily credit cap blocks every model.
func (a *Account) CreditLimitBlocked(model string) bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.creditLimitReachedLocked()
}

// GuardBlocked returns the first active guard name ("reserve", "daily_token",
// "model_daily_token", "daily_credit") or "".
func (a *Account) GuardBlocked(model string) string {
	if a == nil {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.guardBlockedLocked(model)
}

func (a *Account) guardBlockedLocked(model string) string {
	if a.reserveBlockedLocked() {
		return "reserve"
	}
	if a.dailyLimitBlockedLocked() {
		return "daily_token"
	}
	if a.modelDailyLimitBlockedLocked(model) {
		return "model_daily_token"
	}
	if a.creditLimitReachedLocked() {
		return "daily_credit"
	}
	return ""
}

// HasModel mirrors v1: an unknown/empty catalog or empty requested model is
// accepted, otherwise the model id must be present.
func (a *Account) HasModel(model string) bool {
	if a == nil {
		return false
	}
	mid := strings.ToLower(strings.TrimSpace(model))
	if mid == "" {
		return true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.hasModelLocked(model)
}

func (a *Account) hasModelLocked(model string) bool {
	mid := strings.ToLower(strings.TrimSpace(model))
	if mid == "" {
		return true
	}
	if len(a.Models) == 0 {
		return true
	}
	for _, item := range a.Models {
		id, _ := item["id"].(string)
		if strings.ToLower(strings.TrimSpace(id)) == mid {
			return true
		}
	}
	return false
}

// ExpiresAt returns the effective access-token expiry (JWT exp first).
func (a *Account) ExpiresAt() time.Time {
	if a == nil {
		return time.Time{}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return effectiveExpiry(a.Auth)
}

// TokenRemaining returns the non-negative time until ExpiresAt, or zero when
// the expiry is unknown.
func (a *Account) TokenRemaining(now time.Time) time.Duration {
	expiry := a.ExpiresAt()
	if expiry.IsZero() || !expiry.After(now) {
		return 0
	}
	return expiry.Sub(now)
}

// ProxyURL returns the resolved raw outbound proxy URL. It is never exported
// through View.
func (a *Account) ProxyURL() string {
	if a == nil {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return strings.TrimSpace(a.proxy)
}

// ProxySlot returns the persisted proxy slot id.
func (a *Account) ProxySlot() string {
	if a == nil {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.proxySlot
}

type refreshCredentialSnapshot struct {
	Auth       Auth
	Path       string
	Generation uint64
	Epoch      uint64
	Deleted    bool
}

// refreshCredentials atomically snapshots the credentials, auth path,
// generation, and flight epoch used by one refresh. Callers keep credentialMu
// only for this snapshot and the final verify/save, never across the network
// request.
func (a *Account) refreshCredentials() refreshCredentialSnapshot {
	if a == nil {
		return refreshCredentialSnapshot{Deleted: true}
	}
	a.credentialMu.Lock()
	defer a.credentialMu.Unlock()
	a.mu.Lock()
	snapshot := refreshCredentialSnapshot{
		Auth:       a.Auth,
		Generation: a.authGeneration,
		Epoch:      a.flightEpoch,
		Deleted:    a.Deleted,
	}
	a.mu.Unlock()
	snapshot.Path = strings.TrimSpace(a.Path)
	return snapshot
}

// flightEpochValue returns the current refresh-flight epoch.
func (a *Account) flightEpochValue() uint64 {
	if a == nil {
		return 0
	}
	a.credentialMu.Lock()
	defer a.credentialMu.Unlock()
	return a.flightEpoch
}

// latestProxySlot returns the current persisted proxy binding for merging into
// a refresh result. credentialMu must be held by the caller.
func (a *Account) latestProxySlot() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	slot := strings.TrimSpace(a.proxySlot)
	if slot == "" {
		slot = strings.TrimSpace(a.Auth.ProxySlot)
	}
	return slot
}

// latestDeviceBinding returns the trusted-device metadata for merging into a
// refresh result, so a bind that raced the refresh network call survives.
// credentialMu must be held by the caller.
func (a *Account) latestDeviceBinding() (bound, deviceID, boundAt, checkedAt string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.Auth.DeviceBound, a.Auth.ClientDeviceID,
		a.Auth.DeviceBoundAt, a.Auth.DeviceCheckedAt
}

// credentialGeneration returns the current auth generation.
func (a *Account) credentialGeneration() uint64 {
	if a == nil {
		return 0
	}
	a.credentialMu.Lock()
	defer a.credentialMu.Unlock()
	return a.authGeneration
}

// currentUID returns the account UID and whether the tombstone is clear.
func (a *Account) currentUID() (string, bool) {
	if a == nil {
		return "", false
	}
	a.credentialMu.Lock()
	defer a.credentialMu.Unlock()
	deleted := a.Deleted
	a.mu.Lock()
	uid := strings.TrimSpace(a.Auth.UID)
	if uid == "" {
		uid = strings.TrimSpace(a.State.UID)
	}
	a.mu.Unlock()
	return uid, !deleted
}

// isDeleted reports the Remove tombstone under the credential lock.
func (a *Account) isDeleted() bool {
	if a == nil {
		return true
	}
	a.credentialMu.Lock()
	defer a.credentialMu.Unlock()
	return a.Deleted
}

// refreshDue reports whether the access token is inside the v1 refresh window.
// A session-capped account is terminal: retrying refresh cannot extend the IAM
// session and would only cause a refresh storm.
func (a *Account) refreshDue(now time.Time) bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.Auth.SessionCapped {
		return false
	}
	return tokenExpiringSoon(a.Auth, now)
}

// sessionCapped reports the persisted 30-day IAM session ceiling.
func (a *Account) sessionCapped() bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.Auth.SessionCapped
}

// markDeviceBound persists trusted-device binding metadata without rotating
// credentials or advancing the credential generation.
func (a *Account) markDeviceBound(deviceID, checkedAt string) error {
	if a == nil {
		return ErrAccountNotFound
	}
	a.credentialMu.Lock()
	defer a.credentialMu.Unlock()

	a.mu.Lock()
	if a.Deleted {
		a.mu.Unlock()
		return ErrAccountDeleted
	}
	if strings.TrimSpace(deviceID) != "" {
		a.Auth.ClientDeviceID = strings.TrimSpace(deviceID)
	}
	a.Auth.DeviceBound = "bound"
	if a.Auth.DeviceBoundAt == "" {
		a.Auth.DeviceBoundAt = checkedAt
	}
	a.Auth.DeviceCheckedAt = checkedAt
	auth := a.Auth
	path := strings.TrimSpace(a.Path)
	a.mu.Unlock()

	if path == "" {
		return nil
	}
	return SaveAuth(path, auth)
}

// tokenIsExpired reports whether the access token has expired.
func (a *Account) tokenIsExpired(now time.Time) bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return tokenExpired(a.Auth, now)
}

// publishRefreshedAuthLocked publishes a successful refresh. The caller must
// hold credentialMu and must already have verified the captured generation and
// tombstone. It clears the v1 non-manual disable/error fields and returns the
// old/new UID plus whether persistent state changed.
func (a *Account) publishRefreshedAuthLocked(updated Auth) (oldUID, newUID string, stateChanged bool) {
	a.mu.Lock()
	defer a.mu.Unlock()

	oldUID = strings.TrimSpace(a.State.UID)
	if oldUID == "" {
		oldUID = strings.TrimSpace(a.Auth.UID)
	}
	a.Auth = updated
	newUID = strings.TrimSpace(updated.UID)
	if newUID == "" {
		newUID = oldUID
	}
	a.State.UID = newUID
	a.proxySlot = strings.TrimSpace(updated.ProxySlot)
	uidChanged := oldUID != "" && newUID != "" && oldUID != newUID

	stateChanged = uidChanged
	if !a.State.ManualDisabled {
		if a.State.Disabled || a.State.ManualDisabled || a.State.DisabledBy != "" ||
			a.State.Reason != "" || a.State.LastError != "" ||
			a.State.ErrCount != 0 || !a.State.CoolUntil.IsZero() {
			stateChanged = true
		}
		a.State.Disabled = false
		a.State.ManualDisabled = false
		a.State.DisabledBy = ""
		a.State.Reason = ""
		a.State.LastError = ""
		a.State.ErrCount = 0
		a.State.CoolUntil = time.Time{}
	}
	return oldUID, newUID, stateChanged
}

// markAuthFailureLocked applies a terminal auth failure. The caller must hold
// credentialMu and must have verified the captured generation and tombstone.
// Manual disable keeps its reason, disabled_by, and cooldown; LastError is
// still updated so the panel can show the latest auth problem.
func (a *Account) markAuthFailureLocked(message string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	stateChanged := a.State.LastError != message
	a.State.LastError = message
	if a.State.ManualDisabled {
		return stateChanged
	}
	if !a.State.Disabled || a.State.DisabledBy != "auth" ||
		a.State.Reason != message || !a.State.CoolUntil.IsZero() {
		stateChanged = true
	}
	a.State.Disabled = true
	a.State.DisabledBy = "auth"
	a.State.Reason = message
	a.State.CoolUntil = time.Time{}
	return stateChanged
}

const (
	rateWindowSeconds        = 60 * time.Second
	ratePenaltyWindowSeconds = 10 * time.Minute
	rateErrCap               = 6
)

// selectionState snapshots the scheduler fields used by Pick. live is false
// once Remove has tombstoned the account.
type accountSelectionState struct {
	uid              string
	active           int
	max              int
	lastUsed         time.Time
	live             bool
	credit           float64
	creditKnown      bool
	rpm              int
	recent429        int
	modelCooling     bool
	hourlyBlocked    bool
	hourlyRetryAfter time.Duration
}

func (a *Account) selectionState(now time.Time, model string) accountSelectionState {
	if a == nil {
		return accountSelectionState{max: 1}
	}
	a.credentialMu.Lock()
	defer a.credentialMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	uid := strings.TrimSpace(a.Auth.UID)
	if uid == "" {
		uid = strings.TrimSpace(a.State.UID)
	}
	credit, creditKnown := a.availableCreditsLocked()
	hourlyUsed := a.hourlyRequestCountLocked(now)
	hourlyBlocked := a.hourlyLimit > 0 && hourlyUsed >= a.hourlyLimit
	return accountSelectionState{
		uid:              uid,
		active:           a.activeConcurrent,
		max:              normalizedMaxConcurrent(a.maxConcurrent),
		lastUsed:         a.lastUsed,
		live:             !a.Deleted,
		credit:           credit,
		creditKnown:      creditKnown,
		rpm:              a.recentRequestCountLocked(now),
		recent429:        a.recent429CountLocked(now),
		modelCooling:     a.modelCoolingLocked(model, now),
		hourlyBlocked:    hourlyBlocked,
		hourlyRetryAfter: a.hourlyRetryAfterLocked(now),
	}
}

func (a *Account) availableCreditsLocked() (float64, bool) {
	if a.Credits != nil {
		for _, value := range []any{a.Credits.Remain, a.Credits.Available} {
			if number, ok := numericValue(value); ok {
				return number, true
			}
		}
	}
	if raw, ok := a.Auth.extraFields["credit"]; ok {
		var value any
		if json.Unmarshal(raw, &value) == nil {
			if number, ok := numericValue(value); ok {
				return number, true
			}
		}
	}
	return 0, false
}

// ConsumeCredit subtracts a finished request's actual cost from the cached
// points balance. The next credit refresh overwrites the estimate. Values never
// go negative or non-finite.
func (a *Account) ConsumeCredit(amount float64) {
	_ = a.consumeCredit(amount)
}

func (a *Account) consumeCredit(amount float64) bool {
	if a == nil || math.IsNaN(amount) || math.IsInf(amount, 0) || amount <= 0 {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.Credits == nil {
		return false
	}
	credits := a.Credits
	changed := false
	if value, ok := numericValue(credits.Remain); ok {
		credits.Remain = clampCreditBalance(value - amount)
		changed = true
	}
	if value, ok := numericValue(credits.Available); ok {
		credits.Available = clampCreditBalance(value - amount)
		changed = true
	}
	if value, ok := numericValue(credits.Used); ok {
		credits.Used = clampCreditBalance(value + amount)
		changed = true
	} else if changed {
		credits.Used = clampCreditBalance(amount)
		changed = true
	}
	if value, ok := numericValue(credits.TodayUsed); ok {
		credits.TodayUsed = clampCreditBalance(value + amount)
	}
	if value, ok := numericValue(credits.WeekUsed); ok {
		credits.WeekUsed = clampCreditBalance(value + amount)
	}
	return changed
}

func clampCreditBalance(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0
	}
	return value
}

// ConsumeAccountCredit implements providers.CreditConsumer for Raccoon's cached
// points balance. It returns false when the account or balance is unknown.
func (p *Provider) ConsumeAccountCredit(uid string, amount float64) bool {
	if p == nil || p.pool == nil {
		return false
	}
	account := p.pool.Get(uid)
	if account == nil {
		return false
	}
	return account.consumeCredit(amount)
}

func normalizeModelID(model string) string {
	return strings.ToLower(strings.TrimSpace(model))
}

func (a *Account) recordRequestLocked(now time.Time) {
	cutoff := now.Add(-rateWindowSeconds)
	kept := a.recentRequests[:0]
	for _, ts := range a.recentRequests {
		if !ts.Before(cutoff) {
			kept = append(kept, ts)
		}
	}
	a.recentRequests = append(kept, now)

	hourlyCutoff := now.Add(-time.Hour)
	keptHourly := a.recentHourly[:0]
	for _, ts := range a.recentHourly {
		if !ts.Before(hourlyCutoff) {
			keptHourly = append(keptHourly, ts)
		}
	}
	a.recentHourly = append(keptHourly, now)
}

func (a *Account) hourlyRequestCountLocked(now time.Time) int {
	cutoff := now.Add(-time.Hour)
	kept := a.recentHourly[:0]
	for _, ts := range a.recentHourly {
		if !ts.Before(cutoff) {
			kept = append(kept, ts)
		}
	}
	a.recentHourly = kept
	return len(a.recentHourly)
}

// hourlyRetryAfterLocked returns the earliest time the rolling one-hour window
// frees a slot for this account. It returns zero when no hourly limit is set or
// the window is not full.
func (a *Account) hourlyRetryAfterLocked(now time.Time) time.Duration {
	if a == nil || a.hourlyLimit <= 0 {
		return 0
	}
	count := a.hourlyRequestCountLocked(now)
	if count < a.hourlyLimit {
		return 0
	}
	oldest := now
	for _, ts := range a.recentHourly {
		if oldest.Equal(now) || ts.Before(oldest) {
			oldest = ts
		}
	}
	wait := oldest.Add(time.Hour).Sub(now)
	if wait <= 0 {
		return time.Second
	}
	return wait
}

func (a *Account) setHourlyLimit(limit int) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.hourlyLimit = boundedInt(limit, defaultHourlyLimit, 0, maxHourlyLimit)
	a.mu.Unlock()
}

func (a *Account) recentRequestCountLocked(now time.Time) int {
	cutoff := now.Add(-rateWindowSeconds)
	kept := a.recentRequests[:0]
	for _, ts := range a.recentRequests {
		if !ts.Before(cutoff) {
			kept = append(kept, ts)
		}
	}
	a.recentRequests = kept
	return len(a.recentRequests)
}

func (a *Account) record429Locked(now time.Time) {
	cutoff := now.Add(-ratePenaltyWindowSeconds)
	kept := a.recent429s[:0]
	for _, ts := range a.recent429s {
		if !ts.Before(cutoff) {
			kept = append(kept, ts)
		}
	}
	a.recent429s = append(kept, now)
}

func (a *Account) recent429CountLocked(now time.Time) int {
	cutoff := now.Add(-ratePenaltyWindowSeconds)
	kept := a.recent429s[:0]
	for _, ts := range a.recent429s {
		if !ts.Before(cutoff) {
			kept = append(kept, ts)
		}
	}
	a.recent429s = kept
	return len(a.recent429s)
}

func (a *Account) modelCoolingLocked(model string, now time.Time) bool {
	mid := normalizeModelID(model)
	if mid == "" || len(a.modelCoolUntil) == 0 {
		return false
	}
	until, ok := a.modelCoolUntil[mid]
	if !ok {
		return false
	}
	if now.Before(until) {
		return true
	}
	delete(a.modelCoolUntil, mid)
	return false
}

func (a *Account) setModelCooldownLocked(model string, delay time.Duration, now time.Time) {
	mid := normalizeModelID(model)
	if mid == "" || delay <= 0 {
		return
	}
	if a.modelCoolUntil == nil {
		a.modelCoolUntil = make(map[string]time.Time)
	}
	until := now.Add(delay)
	if existing, ok := a.modelCoolUntil[mid]; !ok || until.After(existing) {
		a.modelCoolUntil[mid] = until
	}
}

func (a *Account) clearModelCooldownLocked(model string) {
	if len(a.modelCoolUntil) == 0 {
		return
	}
	if strings.TrimSpace(model) == "" {
		a.modelCoolUntil = nil
		return
	}
	delete(a.modelCoolUntil, normalizeModelID(model))
}

func (a *Account) clearRateStateLocked() {
	a.rateErrCount = 0
	a.recent429s = nil
	a.modelCoolUntil = nil
}

func (a *Account) setMaxConcurrent(max int) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.maxConcurrent = normalizedMaxConcurrent(max)
	a.State.MaxConcurrent = a.maxConcurrent
	a.mu.Unlock()
}

func normalizedMaxConcurrent(max int) int {
	if max < 1 {
		return 1
	}
	return max
}

func copyInt64Pointer(value *int64) *int64 {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

func copyFloat64Pointer(value *float64) *float64 {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

// publicCredits copies only the v1 public keys and guarantees recent is a list,
// never null. Each recent map is copied as v1's [dict(item) for item] does, so
// a caller cannot mutate the account snapshot.
func publicCredits(raw *CreditsSnapshot) *CreditsSnapshot {
	if raw == nil {
		return nil
	}
	copy := *raw
	copy.Recent = make([]map[string]any, len(raw.Recent))
	for index, item := range raw.Recent {
		entry := make(map[string]any, len(item))
		for key, value := range item {
			entry[key] = value
		}
		copy.Recent[index] = entry
	}
	return &copy
}

// publicPointsTasks copies the public task snapshot and guarantees list
// fields, never null.
func publicPointsTasks(raw *PointsTasks) *PointsTasks {
	if raw == nil {
		return nil
	}
	copy := *raw
	copy.NewUser = append([]PointsTaskState{}, raw.NewUser...)
	copy.Invitee = append([]PointsTaskState{}, raw.Invitee...)
	// v1's _as_points maps missing invite counters to 0, never null.
	if copy.Invite.GrantedPoints == nil {
		copy.Invite.GrantedPoints = 0
	}
	if copy.Invite.RegisterRewardPoints == nil {
		copy.Invite.RegisterRewardPoints = 0
	}
	if copy.Invite.RegisteredInviteeCount == nil {
		copy.Invite.RegisteredInviteeCount = 0
	}
	if copy.Invite.RemainingRewardInvitees == nil {
		copy.Invite.RemainingRewardInvitees = 0
	}
	return &copy
}

// authSecretValues lists the credential values v1 knows how to redact,
// including credential-shaped extras preserved in the auth document.
func authSecretValues(auth Auth) []string {
	values := make([]string, 0, 4)
	if auth.AccessToken != "" {
		values = append(values, auth.AccessToken)
	}
	if auth.RefreshToken != "" {
		values = append(values, auth.RefreshToken)
	}
	for _, key := range []string{"authorization_code", "code"} {
		raw, ok := auth.extraFields[key]
		if !ok {
			continue
		}
		var value string
		if err := json.Unmarshal(raw, &value); err == nil && value != "" {
			values = append(values, value)
		}
	}
	return values
}

var proxyUserinfo = regexp.MustCompile(`(?i)(\b[a-z][a-z0-9+.-]*://)[^/@\s]+@`)

// maskProxyURL hides scheme://user:password@ credentials exactly like v1.
func maskProxyURL(value string) string {
	text := strings.TrimSpace(value)
	if text == "" {
		return ""
	}
	return proxyUserinfo.ReplaceAllString(text, "${1}<redacted>@")
}

// formatTokenRemaining mirrors v1 _fmt_duration: hours/minutes, no days, and
// no seconds.
func formatTokenRemaining(seconds int64) string {
	if seconds < 0 {
		seconds = 0
	}
	hours := seconds / 3600
	minutes := (seconds % 3600) / 60
	if hours > 0 {
		return fmt.Sprintf("%dh%dm", hours, minutes)
	}
	return fmt.Sprintf("%dm", minutes)
}

// formatWireTime mirrors v1's localtime string with no timezone suffix.
func formatWireTime(value time.Time) string {
	return value.In(time.Local).Format("2006-01-02T15:04:05")
}

// truncateRunes truncates by characters, matching Python's note slicing.
func truncateRunes(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}
