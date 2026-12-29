package raccoon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/accountstate"
	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
	"github.com/ayeaaaa/mix2api-v2/internal/core/secrets"
	"github.com/ayeaaaa/mix2api-v2/internal/core/transport"
	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

const (
	// softCooldown and errCooldown mirror v1's 429/5xx and repeated-error
	// backoff. errThreshold is the number of ordinary failures that triggers a
	// cooldown.
	softCooldown = 60 * time.Second
	errThreshold = 3
	errCooldown  = 600 * time.Second

	maxAffinityEntries = 4096
	affinityEvictCount = 1024
)

var (
	// ErrNoAccount means every account was excluded, unhealthy, guarded, or at
	// its concurrency limit.
	ErrNoAccount = errors.New("raccoon: no account available")

	// ErrAccountNotFound means the requested UID is not in the pool.
	ErrAccountNotFound = errors.New("raccoon: account not found")

	// ErrAuthPathCollision means a save would overwrite an auth file belonging
	// to a different embedded UID.
	ErrAuthPathCollision = errors.New("raccoon: auth path belongs to a different uid")
)

// Pool is the provider-owned Raccoon account pool. It owns auth loading,
// generic state persistence, scheduler guards, session affinity, and proxy
// slot resolution.
// Lock order: authOpsMu -> credentialMu -> mu; authOpsMu -> stateMu -> mu;
// stateMu -> pool.mu (snapshot copy) and mu (field copy). credentialMu and
// stateMu are never held together. pool.mu is never held across credential or
// auth-file I/O. TokenManager adds state.mu -> credentialMu -> mu for one
// account's refresh flight. Catalog adds catalogFetchMu -> catalogMu and
// catalogFetchMu -> Account.mu; catalogMu and Account.mu are never held
// together, and apiMu is a leaf around the injected client/manager pointers.
// Points fetch locks (Account.creditsMu/tasksMu/autoClaimMu) follow the same
// leaf rule: never acquire them while Pool.mu or Account.mu is held, and never
// hold two of creditsMu/tasksMu at once. AutoClaim may hold autoClaimMu while
// calling the credits/tasks/reward methods.
type Pool struct {
	dir       string
	folder    string
	statePath string
	store     *config.Store

	mu               sync.RWMutex
	cfg              Config
	accounts         []*Account
	egressBackoff    bool
	slots            transport.Slots
	affinity         map[string]string
	order            []string
	affinityRotation providers.AffinityRotation

	// apiMu guards the provider-owned upstream client and token manager. The
	// provider wiring injects them after NewPool; catalog (and later chat and
	// points) share the same transport and refresh manager.
	apiMu        sync.RWMutex
	httpClient   *HTTPClient
	tokenManager *TokenManager

	// catalogFetchMu serializes upstream catalog fetches. catalogMu guards the
	// shared last-good catalog and its TTL stamp. Lock order:
	// catalogFetchMu -> catalogMu and catalogFetchMu -> Account.mu; catalogMu
	// and Account.mu are never held together.
	catalogFetchMu sync.Mutex
	catalogMu      sync.Mutex
	catalog        catalogCache

	// now is the catalog TTL clock. It is a test seam and is set before use;
	// production always keeps the NewPool default.
	now func() time.Time

	// Check-in pacing seams for batch daily-active/keepalive sweeps.
	pacingSleep   func(context.Context, time.Duration) error
	pacingFloat64 func() float64
	pacingIntN    func(int) int

	// 429 retry/backoff seams. Production leaves these nil and uses the
	// randomized defaults; tests inject deterministic sleep/random values.
	rateRetrySleep    func(context.Context, time.Duration) error
	rateRetryFloat64  func() float64
	rateJitterFloat64 func() float64

	// Collection of fake/real clocks and test seams for chat token-manager races.
	// creditLookbackDisabled is set by tests that do not model bills; production
	// keeps v1's per-request credit look-back enabled.
	creditLookbackDisabled bool

	// chatEnsureHook and chatRefreshHook are test seams for deterministic
	// token-manager races in chat transport tests. They are set before use and
	// are nil in production, where the injected TokenManager is called.
	chatEnsureHook  func(context.Context, *Account) error
	chatRefreshHook func(context.Context, *Account, uint64) error

	// tokenManagers are managers created through NewTokenManager. Remove/Add
	// use them to forget stale flight bookkeeping for this pool.
	tokenManagers []*TokenManager

	// authOpsMu serializes Add/Remove/SetProxySlot membership and auth-file
	// operations. It is never nested around a refresh network request, and
	// pool.mu is not held across credential I/O.
	authOpsMu sync.Mutex

	// stateMu serializes every full-file state snapshot and write. A mutation
	// that persists (Disable, Enable, notes, errors, refresh callbacks) cannot
	// be overwritten by an older snapshot.
	stateMu sync.Mutex

	// stateWriteHook is a test seam invoked after the snapshot is built and
	// before the state file write, while stateMu is held.
	stateWriteHook func()

	// preserved keeps state entries whose auth file is temporarily missing or
	// malformed. A later save must not silently wipe notes, manual disables,
	// task toggles, or unknown fields for those accounts.
	preserved map[string]accountstate.State
}

// PoolStats is the v1 overview counter shape.
type PoolStats struct {
	Total    int `json:"total"`
	Healthy  int `json:"healthy"`
	Disabled int `json:"disabled"`
	Cooling  int `json:"cooling"`
	Limited  int `json:"limited"`
}

// NewPool loads every valid auth document under dir/raccoon, merges
// dir/raccoon/state.json, and applies cfg.MaxConcurrent.
//
// Auth files are independent: a malformed document is skipped. The state file
// is not independent, because silently replacing an unrecognized shape would
// destroy manual disables and notes; an unreadable, malformed, list-shaped, or
// non-object state document is therefore an error and is never written.
func NewPool(dir string, cfg Config) (*Pool, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, errors.New("raccoon: accounts directory is empty")
	}
	dir = filepath.Clean(dir)

	p := &Pool{
		dir:       dir,
		folder:    filepath.Join(dir, "raccoon"),
		store:     config.New(filepath.Join(dir, "settings.json")),
		statePath: filepath.Join(dir, "raccoon", "state.json"),
		cfg:       cfg,
		affinity:  make(map[string]string),
		preserved: make(map[string]accountstate.State),
		now:       time.Now,
	}

	rawState, hasState, err := readStateDocument(p.statePath)
	if err != nil {
		return nil, err
	}
	states := make(map[string]accountstate.State)
	if hasState {
		states, err = accountstate.LoadStore(p.statePath)
		if err != nil {
			return nil, fmt.Errorf("raccoon: load state: %w", err)
		}
		// LoadStore skips an entry it cannot decode. Refuse to continue rather
		// than saving over data that was not understood.
		for uid := range rawState {
			if strings.TrimSpace(uid) == "" {
				continue
			}
			if _, ok := states[uid]; !ok {
				return nil, fmt.Errorf("raccoon: state entry %q is not a supported object", uid)
			}
		}
	}

	auths, err := p.loadAuthFiles()
	if err != nil {
		return nil, err
	}

	maxConcurrent := maxConcurrentFor(cfg)
	accounts := make([]*Account, 0, len(auths))
	loaded := make(map[string]bool, len(auths))
	for _, loadedAuth := range auths {
		uid := strings.TrimSpace(loadedAuth.auth.UID)
		state, ok := states[uid]
		if !ok {
			state = accountstate.State{UID: uid, TasksEnabled: true}
		} else {
			migrateState(&state, stateEntryFields(rawState[uid]))
		}
		state.UID = uid
		state.ActiveConcurrent = 0
		state.MaxConcurrent = maxConcurrent

		account := &Account{
			Auth:          loadedAuth.auth,
			State:         state,
			Path:          loadedAuth.path,
			DailyActive:   dailyActiveFromState(state),
			proxySlot:     strings.TrimSpace(loadedAuth.auth.ProxySlot),
			pool:          p,
			maxConcurrent: maxConcurrent,
			hourlyLimit:   boundedInt(cfg.HourlyLimit, defaultHourlyLimit, 0, maxHourlyLimit),
		}
		accounts = append(accounts, account)
		loaded[uid] = true
	}
	sort.Slice(accounts, func(i, j int) bool {
		return strings.TrimSpace(accounts[i].Auth.UID) < strings.TrimSpace(accounts[j].Auth.UID)
	})

	// Keep state for accounts whose auth file is currently absent/malformed.
	if hasState {
		for uid, entry := range rawState {
			uid = strings.TrimSpace(uid)
			if uid == "" || loaded[uid] {
				continue
			}
			state := states[uid]
			migrateState(&state, stateEntryFields(entry))
			state.UID = uid
			state.ActiveConcurrent = 0
			p.preserved[uid] = state
		}
	}

	p.accounts = accounts
	return p, nil
}

func maxConcurrentFor(cfg Config) int {
	return boundedInt(cfg.MaxConcurrent, defaultMaxConcurrent, minMaxConcurrent, maxMaxConcurrent)
}

// readStateDocument validates the top-level state shape without interpreting
// account fields. It returns hasFile=false for a missing file.
func readStateDocument(path string) (map[string]json.RawMessage, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("raccoon: read state file %s: %w", path, err)
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, false, fmt.Errorf("raccoon: state file %s is not a JSON object: %w", path, err)
	}
	if raw == nil {
		return nil, false, fmt.Errorf("raccoon: state file %s is not a JSON object", path)
	}
	for uid, entry := range raw {
		trimmed := bytes.TrimSpace(entry)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return nil, false, fmt.Errorf("raccoon: state entry %q is not a JSON object", uid)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &fields); err != nil {
			return nil, false, fmt.Errorf("raccoon: decode state entry %q: %w", uid, err)
		}
	}
	return raw, true, nil
}

func stateEntryFields(raw json.RawMessage) map[string]json.RawMessage {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil
	}
	return fields
}

// migrateState applies v1 load semantics that the generic store cannot know:
// tasks_enabled defaults to true, and pre-manual_disabled state tagged manual
// disables through disabled_by/reason.
func migrateState(state *accountstate.State, fields map[string]json.RawMessage) {
	if state == nil {
		return
	}
	if _, ok := fields["tasks_enabled"]; !ok {
		state.TasksEnabled = true
	}
	if state.Disabled && !state.ManualDisabled {
		switch {
		case state.DisabledBy == "manual" || state.Reason == "manual disable":
			state.ManualDisabled = true
			state.DisabledBy = "manual"
		case state.DisabledBy == "":
			state.DisabledBy = "auth"
		}
	}
	// A manual marker without Disabled would make the panel say enabled while
	// the scheduler refuses the account. Repair the inconsistent pair so a
	// later token refresh cannot leave it half-cleared.
	if state.ManualDisabled && !state.Disabled {
		state.Disabled = true
		if state.DisabledBy == "" {
			state.DisabledBy = "manual"
		}
		if state.Reason == "" {
			state.Reason = "manual disable"
		}
	}
	state.Note = truncateRunes(state.Note, maxNoteRunes)
}

type loadedAuth struct {
	auth      Auth
	path      string
	canonical bool
}

// loadAuthFiles reads raccoon-*.json documents deterministically. The embedded
// UID (stored or derived from the token) is authoritative; a canonical
// AuthPath file wins over a duplicate alias for the same UID.
func (p *Pool) loadAuthFiles() ([]loadedAuth, error) {
	entries, err := os.ReadDir(p.folder)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("raccoon: read accounts directory %s: %w", p.folder, err)
	}

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "raccoon-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)

	loaded := make([]loadedAuth, 0, len(names))
	for _, name := range names {
		path := filepath.Join(p.folder, name)
		auth, err := LoadAuth(path)
		if err != nil {
			continue
		}
		uid := strings.TrimSpace(auth.UID)
		if uid == "" {
			continue
		}
		canonicalPath, err := AuthPath(p.dir, uid)
		if err != nil {
			continue
		}
		loaded = append(loaded, loadedAuth{
			auth:      auth,
			path:      path,
			canonical: filepath.Clean(canonicalPath) == filepath.Clean(path),
		})
	}

	sort.Slice(loaded, func(i, j int) bool {
		leftUID := strings.TrimSpace(loaded[i].auth.UID)
		rightUID := strings.TrimSpace(loaded[j].auth.UID)
		if leftUID != rightUID {
			return leftUID < rightUID
		}
		if loaded[i].canonical != loaded[j].canonical {
			return loaded[i].canonical
		}
		return loaded[i].path < loaded[j].path
	})

	unique := loaded[:0]
	seen := make(map[string]bool, len(loaded))
	for _, item := range loaded {
		uid := strings.TrimSpace(item.auth.UID)
		if seen[uid] {
			continue
		}
		seen[uid] = true
		unique = append(unique, item)
	}
	return unique, nil
}

// SaveState writes dir/raccoon/state.json atomically, preserving state for
// accounts whose auth files are not currently loaded and every unknown field
// carried by accountstate.State. Snapshot and write are serialized so an older
// full-file snapshot cannot overwrite a later mutation.
func (p *Pool) SaveState() error {
	if p == nil {
		return errors.New("raccoon: pool is nil")
	}
	p.stateMu.Lock()
	defer p.stateMu.Unlock()
	return p.saveStateLocked()
}

// mutateState serializes a state mutation with its snapshot and write under
// stateMu. Callers must not call SaveState from fn.
func (p *Pool) mutateState(fn func()) error {
	if p == nil {
		return errors.New("raccoon: pool is nil")
	}
	p.stateMu.Lock()
	defer p.stateMu.Unlock()
	fn()
	return p.saveStateLocked()
}

// saveStateLocked builds and writes one full state snapshot. The caller holds
// stateMu.
func (p *Pool) saveStateLocked() error {
	p.mu.RLock()
	accounts := append([]*Account(nil), p.accounts...)
	preserved := make(map[string]accountstate.State, len(p.preserved))
	for uid, state := range p.preserved {
		preserved[uid] = state
	}
	statePath := p.statePath
	p.mu.RUnlock()

	// Re-validate the on-disk shape before replacing it. A file changed to a
	// list or malformed document while the pool was running belongs to another
	// writer and must not be silently destroyed.
	if _, _, err := readStateDocument(statePath); err != nil {
		return err
	}

	states := make(map[string]accountstate.State, len(accounts)+len(preserved))
	for uid, state := range preserved {
		states[uid] = state
	}
	for _, account := range accounts {
		account.mu.Lock()
		uid := strings.TrimSpace(account.Auth.UID)
		if uid == "" {
			uid = strings.TrimSpace(account.State.UID)
		}
		state := account.State
		state.UID = uid
		state.ActiveConcurrent = 0
		state.MaxConcurrent = normalizedMaxConcurrent(account.maxConcurrent)
		if len(account.DailyActive) > 0 {
			if raw, err := json.Marshal(account.DailyActive); err == nil {
				if state.Extra == nil {
					state.Extra = make(map[string]json.RawMessage)
				}
				state.Extra["daily_active"] = raw
			}
		} else if state.Extra != nil {
			delete(state.Extra, "daily_active")
		}
		account.mu.Unlock()
		if uid == "" {
			continue
		}
		states[uid] = state
	}

	if p.stateWriteHook != nil {
		p.stateWriteHook()
	}
	if err := accountstate.SaveStore(statePath, states); err != nil {
		return fmt.Errorf("raccoon: save state: %w", err)
	}
	return nil
}

// Accounts returns a snapshot of account pointers sorted by their current UID.
// It is re-sorted on every call so a JWT-subject rotation is reflected.
func (p *Pool) Accounts() []*Account {
	if p == nil {
		return nil
	}
	p.mu.RLock()
	accounts := append([]*Account(nil), p.accounts...)
	p.mu.RUnlock()
	return sortedAccountsByUID(accounts)
}

func sortedAccountsByUID(accounts []*Account) []*Account {
	type keyedAccount struct {
		account *Account
		uid     string
	}
	keyed := make([]keyedAccount, 0, len(accounts))
	for _, account := range accounts {
		uid, _ := account.currentUID()
		keyed = append(keyed, keyedAccount{account: account, uid: uid})
	}
	sort.SliceStable(keyed, func(i, j int) bool { return keyed[i].uid < keyed[j].uid })
	sorted := make([]*Account, len(keyed))
	for i, item := range keyed {
		sorted[i] = item.account
	}
	return sorted
}

// Get returns the live account whose embedded auth UID or state UID matches
// uid. A tombstoned account is hidden while Remove finishes.
func (p *Pool) Get(uid string) *Account {
	if p == nil {
		return nil
	}
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return nil
	}
	for _, account := range p.Accounts() {
		accountUID, live := account.currentUID()
		if live && accountUID == uid {
			return account
		}
	}
	return nil
}

// List returns public account views sorted by UID.
func (p *Pool) List() []AccountView {
	if p == nil {
		return nil
	}
	accounts := p.Accounts()
	views := make([]AccountView, 0, len(accounts))
	for _, account := range accounts {
		views = append(views, account.View())
	}
	sort.Slice(views, func(i, j int) bool { return views[i].UID < views[j].UID })
	return views
}

// Stats returns v1 overview counters.
func (p *Pool) Stats() PoolStats {
	stats := PoolStats{}
	if p == nil {
		return stats
	}
	now := time.Now()
	for _, account := range p.Accounts() {
		account.mu.Lock()
		disabled := account.State.Disabled || account.State.ManualDisabled
		cooling := !disabled && now.Before(account.State.CoolUntil)
		guard := account.guardBlockedLocked("")
		account.mu.Unlock()

		stats.Total++
		switch {
		case disabled:
			stats.Disabled++
		case cooling:
			stats.Cooling++
		case guard != "":
			stats.Limited++
		default:
			stats.Healthy++
		}
	}
	return stats
}

func (p *Pool) SetEgressBackoff(enabled bool) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.egressBackoff = enabled
	p.mu.Unlock()
}

func (p *Pool) egressBackoffEnabled() bool {
	if p == nil {
		return false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.egressBackoff
}

// Pick chooses a ready account under its concurrency limit: session affinity
// first, then model-capable candidates, then the upstream v2.5.2 dynamic
// dispatch key (load ratio, zero-credit sink, recent 10-minute 429 count,
// remaining-credit-weighted 1-minute RPM, last-used, UID).
//
// Matching v1, when no ready account claims the model, non-capable accounts
// remain eligible. This keeps a missing/stale catalog from taking the provider
// offline; HasModel is still consulted whenever any candidate knows the model.
func (p *Pool) Pick(model, sessionKey string, exclude map[string]bool, routing ...providers.AffinityPolicy) (*Account, error) {
	if p == nil {
		return nil, ErrNoAccount
	}
	now := p.timeNow()

	affinityUID := ""
	policy := providers.AffinityPolicy{}
	if len(routing) > 0 {
		policy = routing[0]
	}
	sessionKey = strings.TrimSpace(sessionKey)
	if !policy.Rotate && sessionKey != "" {
		p.mu.RLock()
		affinityUID = p.affinity[sessionKey]
		p.mu.RUnlock()
	}

	accounts := p.Accounts()
	egressEnabled := p.egressBackoffEnabled()
	if affinityUID != "" && !exclude[affinityUID] {
		for _, account := range accounts {
			state := account.selectionState(now, model)
			if !state.live || state.uid != affinityUID || state.active >= state.max || state.modelCooling || state.hourlyBlocked {
				continue
			}
			if egressEnabled && !transport.EgressAllowed(account.ProxyURL()) {
				continue
			}
			if account.Ready(now, model) && account.HasModel(model) {
				return account, nil
			}
		}
	}

	type candidate struct {
		account     *Account
		uid         string
		active      int
		max         int
		lastUsed    time.Time
		capable     bool
		credit      float64
		creditKnown bool
		rpm         int
		recent429   int
	}
	candidates := make([]candidate, 0, len(accounts))
	hourlyBlocked := false
	var hourlyRetryAfter time.Duration
	for _, account := range accounts {
		state := account.selectionState(now, model)
		if !state.live || exclude[state.uid] || state.active >= state.max || state.modelCooling {
			continue
		}
		if !account.Ready(now, model) {
			continue
		}
		if state.hourlyBlocked {
			hourlyBlocked = true
			if state.hourlyRetryAfter > 0 &&
				(hourlyRetryAfter == 0 || state.hourlyRetryAfter < hourlyRetryAfter) {
				hourlyRetryAfter = state.hourlyRetryAfter
			}
			continue
		}
		candidates = append(candidates, candidate{
			account:     account,
			uid:         state.uid,
			active:      state.active,
			max:         state.max,
			lastUsed:    state.lastUsed,
			capable:     account.HasModel(model),
			credit:      state.credit,
			creditKnown: state.creditKnown,
			rpm:         state.rpm,
			recent429:   state.recent429,
		})
	}
	if len(candidates) == 0 {
		if hourlyBlocked {
			if hourlyRetryAfter <= 0 {
				hourlyRetryAfter = time.Second
			}
			return nil, &HourlyLimitError{RetryAfter: hourlyRetryAfter}
		}
		return nil, ErrNoAccount
	}
	selected := candidates
	capable := make([]candidate, 0, len(candidates))
	for _, item := range candidates {
		if item.capable {
			capable = append(capable, item)
		}
	}
	if len(capable) > 0 {
		selected = capable
	}
	if egressEnabled {
		filtered := make([]candidate, 0, len(selected))
		for _, item := range selected {
			if transport.EgressAllowed(item.account.ProxyURL()) {
				filtered = append(filtered, item)
			}
		}
		if len(filtered) > 0 {
			selected = filtered
		}
	}
	pageReady := false
	if len(policy.Cohort) > 0 {
		uids := []string{}
		byUID := map[string]candidate{}
		for _, item := range selected {
			uids = append(uids, item.uid)
			byUID[item.uid] = item
		}
		// V1 runs priorities before its cursor. Page=false with Rotate=true is
		// the page_size=0 boundary with a model cohort; keep the same ordering.
		if policy.UsesV1PriorityOrder() {
			if policy.HasEligibleMember(uids) {
				filter := policy
				filter.Rotate = false
				selected = nil
				for _, uid := range p.affinityRotation.Candidates(uids, filter) {
					selected = append(selected, byUID[uid])
				}
				pageReady = policy.Rotate
			}
		} else {
			// v2.8.16 cohort behavior, including the long-page cursor winning
			// before the dynamic ordering below.
			selected = nil
			for _, uid := range p.affinityRotation.Candidates(uids, policy) {
				selected = append(selected, byUID[uid])
			}
		}
	}
	creditSum := 0.0
	creditCount := 0
	for _, item := range selected {
		if item.creditKnown && item.credit > 0 {
			creditSum += item.credit
			creditCount++
		}
	}
	avgCredit := 0.0
	if creditCount > 0 {
		avgCredit = creditSum / float64(creditCount)
	}
	sort.SliceStable(selected, func(i, j int) bool {
		left, right := selected[i], selected[j]
		leftRatio := float64(left.active) / float64(left.max)
		rightRatio := float64(right.active) / float64(right.max)
		if leftRatio != rightRatio {
			return leftRatio < rightRatio
		}
		leftZero, rightZero := 0, 0
		if left.creditKnown && left.credit <= 0 {
			leftZero = 1
		}
		if right.creditKnown && right.credit <= 0 {
			rightZero = 1
		}
		if leftZero != rightZero {
			return leftZero < rightZero
		}
		if left.recent429 != right.recent429 {
			return left.recent429 < right.recent429
		}
		leftRPM := weightedRequestDensity(left.rpm, left.credit, left.creditKnown, avgCredit)
		rightRPM := weightedRequestDensity(right.rpm, right.credit, right.creditKnown, avgCredit)
		if leftRPM != rightRPM {
			return leftRPM < rightRPM
		}
		if !left.lastUsed.Equal(right.lastUsed) {
			return left.lastUsed.Before(right.lastUsed)
		}
		return left.uid < right.uid
	})
	if pageReady {
		uids := []string{}
		byUID := map[string]*Account{}
		for _, item := range selected {
			if item.active == selected[0].active {
				uids = append(uids, item.uid)
				byUID[item.uid] = item.account
			}
		}
		picked := p.affinityRotation.Candidates(uids, policy)
		if len(picked) > 0 {
			return byUID[picked[0]], nil
		}
	}
	return selected[0].account, nil
}

// BindSession records session affinity for the next Pick. The map is bounded;
// the oldest entries are evicted when it grows.
func (p *Pool) BindSession(sessionKey, uid string) {
	sessionKey = strings.TrimSpace(sessionKey)
	uid = strings.TrimSpace(uid)
	if p == nil || sessionKey == "" || uid == "" {
		return
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.affinity == nil {
		p.affinity = make(map[string]string)
	}
	if _, exists := p.affinity[sessionKey]; !exists {
		p.order = append(p.order, sessionKey)
	}
	p.affinity[sessionKey] = uid
	if len(p.affinity) > maxAffinityEntries {
		evict := affinityEvictCount
		if evict > len(p.order) {
			evict = len(p.order)
		}
		for _, key := range p.order[:evict] {
			delete(p.affinity, key)
		}
		p.order = append([]string(nil), p.order[evict:]...)
	}
}

// renameAffinity remaps session bindings after a token refresh rotates the
// account UID. The canonical *Account pointer is unchanged.
func (p *Pool) renameAffinity(oldUID, newUID string) {
	if p == nil || oldUID == "" || newUID == "" || oldUID == newUID {
		return
	}
	p.mu.Lock()
	for key, bound := range p.affinity {
		if bound == oldUID {
			p.affinity[key] = newUID
		}
	}
	delete(p.preserved, oldUID)
	p.mu.Unlock()
}

// Acquire reserves one concurrency slot. It does not re-check health; Pick
// already did.
func (p *Pool) Acquire(a *Account) bool {
	if a == nil {
		return false
	}
	a.credentialMu.Lock()
	defer a.credentialMu.Unlock()
	if a.Deleted {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	max := normalizedMaxConcurrent(a.maxConcurrent)
	if a.activeConcurrent >= max {
		return false
	}
	now := p.timeNow()
	a.activeConcurrent++
	a.lastUsed = now
	a.recordRequestLocked(now)
	return true
}

// Release returns a concurrency slot, clamped at zero.
func (p *Pool) Release(a *Account) {
	if a == nil {
		return
	}
	a.mu.Lock()
	if a.activeConcurrent > 0 {
		a.activeConcurrent--
	}
	a.mu.Unlock()
}

// Disable applies a manual disable. The manual marker keeps a token refresh
// from clearing it. Mutation and state write share the state-save lock.
func (p *Pool) Disable(uid, reason string) error {
	account, err := p.accountForMutation(uid)
	if err != nil {
		return err
	}
	if strings.TrimSpace(reason) == "" {
		reason = "manual disable"
	}
	return p.mutateState(func() {
		account.mu.Lock()
		account.State.Disabled = true
		account.State.ManualDisabled = true
		account.State.DisabledBy = "manual"
		account.State.Reason = reason
		account.State.LastError = reason
		account.mu.Unlock()
	})
}

// Enable clears a manual disable, cooldown, and error counters.
func (p *Pool) Enable(uid string) error {
	account, err := p.accountForMutation(uid)
	if err != nil {
		return err
	}
	return p.mutateState(func() {
		account.mu.Lock()
		account.State.Disabled = false
		account.State.ManualDisabled = false
		account.State.DisabledBy = ""
		account.State.Reason = ""
		account.State.LastError = ""
		account.State.ErrCount = 0
		account.State.CoolUntil = time.Time{}
		account.clearRateStateLocked()
		account.mu.Unlock()
	})
}

// ClearCooldown clears the cooldown and consecutive-error count.
func (p *Pool) ClearCooldown(uid string) error {
	account, err := p.accountForMutation(uid)
	if err != nil {
		return err
	}
	return p.mutateState(func() {
		account.mu.Lock()
		account.State.CoolUntil = time.Time{}
		account.State.ErrCount = 0
		account.clearRateStateLocked()
		account.mu.Unlock()
	})
}

// SetNote stores a trimmed, 200-character note.
func (p *Pool) SetNote(uid, note string) error {
	account, err := p.accountForMutation(uid)
	if err != nil {
		return err
	}
	return p.mutateState(func() {
		account.mu.Lock()
		account.State.Note = truncateRunes(strings.TrimSpace(note), maxNoteRunes)
		account.mu.Unlock()
	})
}

// SetTasksEnabled toggles auto task/reward behavior for one account.
func (p *Pool) SetTasksEnabled(uid string, enabled bool) error {
	account, err := p.accountForMutation(uid)
	if err != nil {
		return err
	}
	return p.mutateState(func() {
		account.mu.Lock()
		account.State.TasksEnabled = enabled
		account.mu.Unlock()
	})
}

func (p *Pool) accountForMutation(uid string) (*Account, error) {
	if p == nil {
		return nil, ErrAccountNotFound
	}
	account := p.Get(uid)
	if account == nil {
		return nil, ErrAccountNotFound
	}
	return account, nil
}

// SetProxySlot persists proxySlot in the account's auth document and resolves
// it against the current slot list. An empty slot id clears the binding.
func (p *Pool) SetProxySlot(uid, slotID string) error {
	if p == nil {
		return ErrAccountNotFound
	}
	p.authOpsMu.Lock()
	defer p.authOpsMu.Unlock()

	account, err := p.accountForMutation(uid)
	if err != nil {
		return err
	}
	slotID = strings.TrimSpace(slotID)
	proxy := p.proxyURLForSlot(slotID)

	account.credentialMu.Lock()
	if account.Deleted {
		account.credentialMu.Unlock()
		return ErrAccountDeleted
	}
	account.mu.Lock()
	path := strings.TrimSpace(account.Path)
	currentUID := strings.TrimSpace(account.Auth.UID)
	auth := account.Auth
	account.mu.Unlock()
	if path == "" {
		account.credentialMu.Unlock()
		return errors.New("raccoon: account has no auth path")
	}
	auth.ProxySlot = slotID
	if err := p.verifyWritableAuth(path, currentUID); err != nil {
		account.credentialMu.Unlock()
		return err
	}
	if err := SaveAuth(path, auth); err != nil {
		account.credentialMu.Unlock()
		return fmt.Errorf("raccoon: save proxy slot: %w", err)
	}
	saved, err := LoadAuth(path)
	if err != nil {
		account.credentialMu.Unlock()
		return fmt.Errorf("raccoon: reload proxy slot: %w", err)
	}
	account.mu.Lock()
	account.Auth = saved
	account.proxySlot = slotID
	account.proxy = proxy
	account.mu.Unlock()
	account.credentialMu.Unlock()
	return nil
}

// SetProxySlots replaces the slot list and resolves every account binding.
// Disabled or unknown slots resolve to direct, matching v1.
func (p *Pool) SetProxySlots(slots []transport.Slot) {
	if p == nil {
		return
	}
	copied := append(transport.Slots(nil), slots...)
	p.mu.Lock()
	p.slots = copied
	accounts := append([]*Account(nil), p.accounts...)
	p.mu.Unlock()

	for _, account := range accounts {
		account.mu.Lock()
		account.proxy = copied.URL(account.proxySlot)
		account.mu.Unlock()
	}
}

// ProxyURL returns the resolved raw proxy URL for the token HTTP client. It is
// never part of a view; callers must not log it.
func (p *Pool) ProxyURL(a *Account) string {
	if a == nil {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.proxy
}

// SetCreditLookbackEnabled toggles the post-DONE per-request credit lookup.
// Production keeps v1 behavior enabled; test fixtures without a bill endpoint
// disable it so a stream does not spend the six-attempt retry window.
func (p *Pool) SetCreditLookbackEnabled(enabled bool) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.creditLookbackDisabled = !enabled
	p.mu.Unlock()
}

func (p *Pool) creditLookbackEnabled() bool {
	if p == nil {
		return false
	}
	p.mu.RLock()
	enabled := !p.creditLookbackDisabled
	p.mu.RUnlock()
	return enabled
}

// SetHTTPClient configures the shared Raccoon JSON client used by provider
// API calls. The provider wiring injects it after NewPool; when unset, catalog
// reads fall back to the seed models rather than creating a second transport.
func (p *Pool) SetHTTPClient(client *HTTPClient) {
	if p == nil {
		return
	}
	p.apiMu.Lock()
	p.httpClient = client
	p.apiMu.Unlock()
}

// HTTPClient returns the injected shared client, or nil before wiring.
func (p *Pool) HTTPClient() *HTTPClient {
	if p == nil {
		return nil
	}
	p.apiMu.RLock()
	defer p.apiMu.RUnlock()
	return p.httpClient
}

// SetTokenManager configures the shared refresh manager used before catalog
// requests and after a 401/403. Use NewTokenManager so proxy and timeout
// behavior stays attached to the pool.
func (p *Pool) SetTokenManager(manager *TokenManager) {
	if p == nil {
		return
	}
	p.apiMu.Lock()
	p.tokenManager = manager
	p.apiMu.Unlock()
}

// TokenManager returns the injected refresh manager, or nil before wiring.
func (p *Pool) TokenManager() *TokenManager {
	if p == nil {
		return nil
	}
	p.apiMu.RLock()
	defer p.apiMu.RUnlock()
	return p.tokenManager
}

// NewTokenManager builds a refresh manager wired to this pool. When opts does
// not name a proxy resolver, refresh requests follow each account's resolved
// proxy slot. An unset timeout uses cfg.TimeoutSeconds, matching v1's
// acct.pool.config timeout; NewTokenManager's 30-second fallback still applies
// when the config has no positive timeout. Account state transitions (terminal
// auth failure, non-manual recovery, and a rotated JWT subject) are persisted
// to state.json automatically.
func (p *Pool) NewTokenManager(client *transport.Client, opts TokenManagerOptions) *TokenManager {
	if p != nil {
		if opts.ProxyURL == nil {
			opts.ProxyURL = p.ProxyURL
		}
		if opts.Timeout == 0 {
			p.mu.RLock()
			seconds := p.cfg.TimeoutSeconds
			p.mu.RUnlock()
			if seconds > 0 {
				opts.Timeout = time.Duration(seconds * float64(time.Second))
			}
		}
	}
	manager := NewTokenManager(client, opts)
	if p != nil {
		manager.OnStateChange = func(*Account) { _ = p.SaveState() }
		p.mu.Lock()
		p.tokenManagers = append(p.tokenManagers, manager)
		p.mu.Unlock()
	}
	return manager
}

// forgetTokenManagers runs fn for every manager created by this pool. Directly
// constructed TokenManager users must call ForgetAccount/ForgetAccountBefore
// themselves after Remove/re-import.
func (p *Pool) forgetTokenManagers(fn func(*TokenManager)) {
	if p == nil || fn == nil {
		return
	}
	p.mu.RLock()
	managers := append([]*TokenManager(nil), p.tokenManagers...)
	p.mu.RUnlock()
	for _, manager := range managers {
		fn(manager)
	}
}

// SetConfig replaces the pool configuration and applies max_concurrent to
// every account.
func (p *Pool) SetConfig(cfg Config) {
	if p == nil {
		return
	}
	max := maxConcurrentFor(cfg)
	hourlyLimit := boundedInt(cfg.HourlyLimit, defaultHourlyLimit, 0, maxHourlyLimit)
	p.mu.Lock()
	p.cfg = cfg
	accounts := append([]*Account(nil), p.accounts...)
	p.mu.Unlock()
	for _, account := range accounts {
		account.setMaxConcurrent(max)
		account.setHourlyLimit(hourlyLimit)
	}
}

// ApplyLimits projects the shared guard values onto every account.
//
// values mirrors v1's grouped limit values:
//
//	{"reserve_credits": {"global": 10}, ...}
//
// usage mirrors v1's daily fold:
//
//	{"tokens": {uid: 12}, "credits": {uid: 1.5}, "models": {uid: {model: 8}}}
//
// Missing usage is zero, exactly as v1's dict.get(uid, 0). No network calls are
// made here.
func (p *Pool) ApplyLimits(values, usage map[string]any) {
	if p == nil {
		return
	}
	reserveCredits := limitGlobal(values, "reserve_credits")
	dailyCreditLimit := limitGlobal(values, "daily_credit_limit")
	dailyTokenLimit := limitGlobal(values, "daily_token_limit")
	modelDailyTokenLimit := limitGlobal(values, "model_daily_token_limit")

	tokenUsage := usageGroup(usage, "tokens")
	creditUsage := usageGroup(usage, "credits")
	modelUsage := usageGroup(usage, "models")

	for _, account := range p.Accounts() {
		account.mu.Lock()
		uid := strings.TrimSpace(account.Auth.UID)
		if uid == "" {
			uid = strings.TrimSpace(account.State.UID)
		}
		tokens := int64(0)
		if value, ok := lookupNumber(tokenUsage, uid); ok {
			tokens = int64(value)
		}
		credits := float64(0)
		if value, ok := lookupNumber(creditUsage, uid); ok {
			credits = value
		}
		modelCounts := lookupModelCounts(modelUsage, uid)

		account.ReserveCredits = reserveCredits
		account.DailyCreditLimit = dailyCreditLimit
		account.DailyTokenLimit = dailyTokenLimit
		account.ModelDailyTokenLimit = modelDailyTokenLimit
		account.DailyTokensToday = &tokens
		account.DailyCreditsToday = &credits
		account.ModelDailyTokens = modelCounts
		account.mu.Unlock()
	}
}

func limitGlobal(values map[string]any, key string) int64 {
	if values == nil {
		return 0
	}
	entry := values[key]
	if grouped, ok := entry.(map[string]any); ok {
		entry = grouped["global"]
	}
	value, ok := numericValue(entry)
	if !ok {
		return 0
	}
	return int64(value)
}

func usageGroup(usage map[string]any, key string) any {
	if usage == nil {
		return nil
	}
	return usage[key]
}

func lookupNumber(container any, uid string) (float64, bool) {
	switch values := container.(type) {
	case map[string]any:
		return numericValue(values[uid])
	case map[string]float64:
		value, ok := values[uid]
		return value, ok
	case map[string]int64:
		value, ok := values[uid]
		return float64(value), ok
	case map[string]int:
		value, ok := values[uid]
		return float64(value), ok
	case map[string]json.Number:
		value, ok := values[uid]
		if !ok {
			return 0, false
		}
		parsed, err := value.Float64()
		return parsed, err == nil
	default:
		return 0, false
	}
}

func lookupModelCounts(container any, uid string) map[string]int64 {
	switch values := container.(type) {
	case map[string]any:
		return modelCounts(values[uid])
	case map[string]map[string]int64:
		return copyModelCounts(values[uid])
	case map[string]map[string]any:
		return modelCounts(values[uid])
	default:
		return map[string]int64{}
	}
}

func modelCounts(value any) map[string]int64 {
	counts := make(map[string]int64)
	switch values := value.(type) {
	case map[string]any:
		for model, count := range values {
			if number, ok := numericValue(count); ok {
				counts[model] = int64(number)
			}
		}
	case map[string]int64:
		return copyModelCounts(values)
	case map[string]int:
		for model, count := range values {
			counts[model] = int64(count)
		}
	case map[string]float64:
		for model, count := range values {
			counts[model] = int64(count)
		}
	}
	return counts
}

func copyModelCounts(values map[string]int64) map[string]int64 {
	copied := make(map[string]int64, len(values))
	for model, count := range values {
		copied[model] = count
	}
	return copied
}

// NoteSuccess clears transient error/cooldown state after a successful request.
// When model is supplied it also clears that model's scoped cooldown, matching
// upstream v2.5.2 note_success.
func (p *Pool) NoteSuccess(a *Account, model ...string) error {
	if a == nil {
		return nil
	}
	if p == nil {
		return errors.New("raccoon: pool is nil")
	}
	p.stateMu.Lock()
	defer p.stateMu.Unlock()

	a.mu.Lock()
	changed := a.State.ErrCount != 0 || a.State.LastError != "" || !a.State.CoolUntil.IsZero()
	if changed {
		a.State.ErrCount = 0
		a.State.LastError = ""
		a.State.CoolUntil = time.Time{}
	}
	a.rateErrCount = 0
	if len(model) > 0 {
		a.clearModelCooldownLocked(model[0])
	}
	a.mu.Unlock()
	if !changed {
		return nil
	}
	return p.saveStateLocked()
}

// NoteError records a request failure with v1 semantics: terminal disables the
// account unless it is manually disabled, soft sets a short cooldown, and
// ordinary errors cooldown after errThreshold consecutive failures.
func (p *Pool) NoteError(a *Account, message string, soft, terminal bool) error {
	if a == nil {
		return nil
	}
	if p == nil {
		return errors.New("raccoon: pool is nil")
	}
	return p.mutateState(func() {
		a.mu.Lock()
		redacted := secrets.Redact(message, authSecretValues(a.Auth)...)
		redacted = truncateRunes(redacted, maxNoteRunes)
		a.State.LastError = redacted
		switch {
		case terminal:
			if !a.State.ManualDisabled {
				a.State.Disabled = true
				a.State.DisabledBy = "auth"
				a.State.Reason = redacted
			}
		case soft:
			a.State.CoolUntil = time.Now().Add(softCooldown)
		default:
			a.State.ErrCount++
			if a.State.ErrCount >= errThreshold {
				a.State.CoolUntil = time.Now().Add(errCooldown)
				a.State.ErrCount = 0
			}
		}
		a.mu.Unlock()
	})
}

// NoteRateLimit applies upstream v2.5.2 429 handling: the first 429 for a
// model cools only that model; repeated 429s escalate to account-level
// exponential backoff with +/-15% jitter, bounded by soft_cooldown_max_seconds.
func (p *Pool) NoteRateLimit(a *Account, message, model string) error {
	if a == nil {
		return nil
	}
	if p == nil {
		return errors.New("raccoon: pool is nil")
	}
	p.mu.RLock()
	cfg := p.cfg
	p.mu.RUnlock()
	now := p.timeNow()
	return p.mutateState(func() {
		a.mu.Lock()
		redacted := secrets.Redact(message, authSecretValues(a.Auth)...)
		redacted = truncateRunes(redacted, maxNoteRunes)
		if risk := riskControlCode(message); risk != "" {
			if !strings.Contains(redacted, risk) {
				redacted = truncateRunes(strings.TrimSpace(redacted+" ["+risk+"]"), maxNoteRunes)
			}
			a.State.LastError = redacted
			if a.rateErrCount < rateErrCap {
				a.rateErrCount++
			}
			until := now.Add(riskControlCooldown(risk))
			if until.After(a.State.CoolUntil) {
				a.State.CoolUntil = until
			}
			a.mu.Unlock()
			return
		}
		a.State.LastError = redacted
		if a.rateErrCount < rateErrCap {
			a.rateErrCount++
		}
		a.record429Locked(now)
		delay := time.Duration(0)
		base := softCooldown
		cap := softCooldownCap(cfg)
		if base > 0 {
			exponent := a.rateErrCount - 1
			if exponent < 0 {
				exponent = 0
			}
			if exponent > 30 {
				exponent = 30
			}
			raw := base * time.Duration(1<<uint(exponent))
			if raw > cap {
				raw = cap
			}
			factor := 0.85 + 0.30*p.rateJitter()
			delay = time.Duration(float64(raw) * factor)
			if delay > cap {
				delay = cap
			}
		}
		mid := normalizeModelID(model)
		if delay > 0 {
			if mid != "" && a.rateErrCount == 1 {
				a.setModelCooldownLocked(mid, delay, now)
			} else {
				until := now.Add(delay)
				if until.After(a.State.CoolUntil) {
					a.State.CoolUntil = until
				}
				if mid != "" {
					a.setModelCooldownLocked(mid, delay, now)
				}
			}
		}
		a.mu.Unlock()
	})
}

// NoteCreditExhausted records account-level quota/credit exhaustion and parks
// the account for the upstream credit cooldown window. It never permanently
// disables the account.
func (p *Pool) NoteCreditExhausted(a *Account, message string) error {
	if a == nil {
		return nil
	}
	if p == nil {
		return errors.New("raccoon: pool is nil")
	}
	now := p.timeNow()
	return p.mutateState(func() {
		a.mu.Lock()
		redacted := secrets.Redact(message, authSecretValues(a.Auth)...)
		a.State.LastError = truncateRunes(redacted, maxNoteRunes)
		until := now.Add(creditCooldown)
		if until.After(a.State.CoolUntil) {
			a.State.CoolUntil = until
		}
		a.State.ErrCount = 0
		a.mu.Unlock()
	})
}

// Add imports or replaces one account. It uses the canonical AuthPath and
// refuses to overwrite a file whose embedded UID differs (sanitized filename
// collisions). Existing runtime/manual state and a persisted proxy slot are
// preserved on re-import. Add/Remove/SetProxySlot share authOpsMu, and auth
// writes share the account's credentialMu, so a refresh captured before the
// import cannot overwrite it.
func (p *Pool) Add(auth Auth) (*Account, error) {
	return p.addWithCommit(auth, nil)
}

// AddWithCommit runs the same import/replace operation as Add and invokes
// commit while authOpsMu is held, before releasing the import transaction. If
// either the add or commit fails, the auth file, pool membership, and any
// replaced in-memory account are restored. commit must not call Add, Remove, or
// SetProxySlot: those methods take authOpsMu themselves.
func (p *Pool) AddWithCommit(auth Auth, commit func(*Account) error) (*Account, error) {
	return p.addWithCommit(auth, commit)
}

func (p *Pool) addWithCommit(auth Auth, commit func(*Account) error) (*Account, error) {
	if p == nil {
		return nil, errors.New("raccoon: pool is nil")
	}
	cleanAuth(&auth)
	if auth.AccessToken == "" {
		return nil, errors.New("raccoon: auth requires access_token")
	}
	if auth.UID == "" {
		auth.UID = auth.uidFromCredentials()
	}
	if auth.UID == "" {
		return nil, errors.New("raccoon: auth requires uid")
	}

	path, err := AuthPath(p.dir, auth.UID)
	if err != nil {
		return nil, err
	}

	p.authOpsMu.Lock()
	defer p.authOpsMu.Unlock()

	if account := p.Get(auth.UID); account != nil {
		return p.reimportAccountWithCommit(account, path, auth, commit)
	}
	return p.addNewAccountWithCommit(path, auth, commit)
}

// addNewAccountWithCommit adds one new UID and rolls back the file, state entry,
// and pool membership if the state write or commit fails.
func (p *Pool) addNewAccountWithCommit(
	path string,
	auth Auth,
	commit func(*Account) error,
) (*Account, error) {
	// verifyWritableAuth must run before any write: it is the only check that
	// prevents a sanitized filename collision from overwriting another UID.
	if err := p.verifyWritableAuth(path, auth.UID); err != nil {
		return nil, err
	}
	backup, existed, err := readAuthFileBackup(path)
	if err != nil {
		return nil, err
	}

	if err := SaveAuth(path, auth); err != nil {
		return nil, errors.Join(err, restoreAuthFileBackup(path, backup, existed))
	}
	saved, err := LoadAuth(path)
	if err != nil {
		return nil, errors.Join(err, restoreAuthFileBackup(path, backup, existed))
	}

	p.mu.Lock()
	max := maxConcurrentFor(p.cfg)
	state, hadPreserved := p.preserved[saved.UID]
	preservedState := state
	delete(p.preserved, saved.UID)
	p.mu.Unlock()
	if !hadPreserved {
		state = accountstate.State{UID: saved.UID, TasksEnabled: true}
	}
	state.UID = saved.UID
	state.ActiveConcurrent = 0
	state.MaxConcurrent = max

	account := &Account{
		Auth:          saved,
		State:         state,
		Path:          path,
		proxySlot:     strings.TrimSpace(saved.ProxySlot),
		proxy:         p.proxyURLForSlot(strings.TrimSpace(saved.ProxySlot)),
		pool:          p,
		maxConcurrent: max,
	}
	p.mu.Lock()
	p.accounts = append(p.accounts, account)
	p.mu.Unlock()

	if err := p.SaveState(); err != nil {
		rollbackErr := p.rollbackNewAccount(
			account, saved.UID, path, backup, existed, preservedState, hadPreserved,
		)
		return nil, errors.Join(err, rollbackErr)
	}
	if commit != nil {
		if err := commit(account); err != nil {
			rollbackErr := p.rollbackNewAccount(
				account, saved.UID, path, backup, existed, preservedState, hadPreserved,
			)
			return nil, errors.Join(err, rollbackErr)
		}
	}
	return account, nil
}

// reimportAccountWithCommit replaces an existing account and restores the prior
// file and in-memory account if the replacement or commit fails.
func (p *Pool) reimportAccountWithCommit(
	account *Account,
	path string,
	auth Auth,
	commit func(*Account) error,
) (*Account, error) {
	snapshot, err := snapshotAccountForImport(account)
	if err != nil {
		return nil, err
	}
	backup, existed, err := readAuthFileBackup(path)
	if err != nil {
		return nil, err
	}
	p.mu.RLock()
	preserved, hadPreserved := p.preserved[snapshot.uid]
	p.mu.RUnlock()

	updated, err := p.reimportAccount(account, path, auth)
	if err != nil {
		rollbackErr := p.rollbackReimportedAccount(
			account, snapshot, path, backup, existed, preserved, hadPreserved,
		)
		return nil, errors.Join(err, rollbackErr)
	}
	if commit != nil {
		if err := commit(updated); err != nil {
			rollbackErr := p.rollbackReimportedAccount(
				account, snapshot, path, backup, existed, preserved, hadPreserved,
			)
			return nil, errors.Join(err, rollbackErr)
		}
	}
	return updated, nil
}

type accountImportSnapshot struct {
	uid           string
	auth          Auth
	path          string
	proxySlot     string
	proxy         string
	models        []providers.Model
	maxConcurrent int
	state         accountstate.State
}

func snapshotAccountForImport(account *Account) (accountImportSnapshot, error) {
	if account == nil {
		return accountImportSnapshot{}, ErrAccountNotFound
	}
	account.credentialMu.Lock()
	defer account.credentialMu.Unlock()
	account.mu.Lock()
	defer account.mu.Unlock()
	if account.Deleted {
		return accountImportSnapshot{}, ErrAccountDeleted
	}
	return accountImportSnapshot{
		uid:           strings.TrimSpace(account.Auth.UID),
		auth:          account.Auth,
		path:          account.Path,
		proxySlot:     account.proxySlot,
		proxy:         account.proxy,
		models:        cloneModels(account.Models),
		maxConcurrent: account.maxConcurrent,
		state:         account.State,
	}, nil
}

func (p *Pool) rollbackNewAccount(
	account *Account,
	uid, path string,
	backup []byte,
	existed bool,
	preserved accountstate.State,
	hadPreserved bool,
) error {
	// Tombstone exactly like Remove before dropping membership or manager
	// bookkeeping. An in-flight refresh that captured the pre-rollback
	// generation must fail as ErrAccountDeleted and must never write the auth
	// file back after this rollback deleted it.
	account.credentialMu.Lock()
	account.Deleted = true
	account.authGeneration++
	account.flightEpoch++
	account.credentialMu.Unlock()

	p.forgetTokenManagers(func(manager *TokenManager) { manager.ForgetAccount(account) })

	p.mu.Lock()
	kept := p.accounts[:0]
	for _, candidate := range p.accounts {
		if candidate != account {
			kept = append(kept, candidate)
		}
	}
	p.accounts = kept
	if hadPreserved {
		p.preserved[uid] = preserved
	} else {
		delete(p.preserved, uid)
	}
	p.dropAffinityLocked(uid)
	p.mu.Unlock()

	fileErr := restoreAuthFileBackup(path, backup, existed)
	stateErr := p.SaveState()
	return errors.Join(fileErr, stateErr)
}

func (p *Pool) rollbackReimportedAccount(
	account *Account,
	snapshot accountImportSnapshot,
	path string,
	backup []byte,
	existed bool,
	preserved accountstate.State,
	hadPreserved bool,
) error {
	currentUID, _ := account.currentUID()

	account.credentialMu.Lock()
	account.mu.Lock()
	account.Auth = snapshot.auth
	account.Path = snapshot.path
	account.proxySlot = snapshot.proxySlot
	account.proxy = snapshot.proxy
	account.Models = cloneModels(snapshot.models)
	account.maxConcurrent = snapshot.maxConcurrent
	account.State = snapshot.state
	account.Deleted = false
	account.authGeneration++
	account.flightEpoch++
	epoch := account.flightEpoch
	account.mu.Unlock()
	account.credentialMu.Unlock()

	p.forgetTokenManagers(func(manager *TokenManager) {
		manager.ForgetAccountBefore(account, epoch)
	})

	p.mu.Lock()
	delete(p.preserved, currentUID)
	if hadPreserved {
		p.preserved[snapshot.uid] = preserved
	} else {
		delete(p.preserved, snapshot.uid)
	}
	p.mu.Unlock()

	fileErr := restoreAuthFileBackup(path, backup, existed)
	stateErr := p.SaveState()
	return errors.Join(fileErr, stateErr)
}

func readAuthFileBackup(path string) ([]byte, bool, error) {
	data, err := os.ReadFile(path)
	if err == nil {
		return data, true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	return nil, false, fmt.Errorf("raccoon: read auth backup %s: %w", path, err)
}

func restoreAuthFileBackup(path string, backup []byte, existed bool) error {
	if existed {
		if err := secrets.WritePrivate(path, backup); err != nil {
			return fmt.Errorf("raccoon: restore auth file %s: %w", path, err)
		}
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("raccoon: remove rolled-back auth file %s: %w", path, err)
	}
	return nil
}

// reimportAccount replaces credentials on the canonical *Account while
// preserving manual state, notes, tasks, and the existing proxy slot.
func (p *Pool) reimportAccount(account *Account, path string, auth Auth) (*Account, error) {
	p.mu.RLock()
	max := maxConcurrentFor(p.cfg)
	p.mu.RUnlock()

	account.credentialMu.Lock()
	if account.Deleted {
		account.credentialMu.Unlock()
		return nil, ErrAccountDeleted
	}

	account.mu.Lock()
	existingSlot := strings.TrimSpace(account.proxySlot)
	if existingSlot == "" {
		existingSlot = strings.TrimSpace(account.Auth.ProxySlot)
	}
	account.mu.Unlock()
	// v1 keeps the existing persisted slot even when the incoming auth document
	// carries a different non-empty proxySlot.
	if existingSlot != "" {
		auth.ProxySlot = existingSlot
	}

	if err := p.verifyWritableAuth(path, auth.UID); err != nil {
		account.credentialMu.Unlock()
		return nil, err
	}
	if err := SaveAuth(path, auth); err != nil {
		account.credentialMu.Unlock()
		return nil, err
	}
	saved, err := LoadAuth(path)
	if err != nil {
		account.credentialMu.Unlock()
		return nil, err
	}
	account.authGeneration++
	account.flightEpoch++
	flightEpoch := account.flightEpoch

	account.mu.Lock()
	account.Auth = saved
	account.Path = path
	account.proxySlot = strings.TrimSpace(saved.ProxySlot)
	account.Models = nil
	account.maxConcurrent = max
	account.mu.Unlock()
	account.credentialMu.Unlock()

	p.forgetTokenManagers(func(manager *TokenManager) {
		manager.ForgetAccountBefore(account, flightEpoch)
	})

	p.mu.Lock()
	delete(p.preserved, saved.UID)
	p.mu.Unlock()

	proxy := p.proxyURLForSlot(strings.TrimSpace(saved.ProxySlot))
	if err := p.mutateState(func() {
		account.mu.Lock()
		account.proxy = proxy
		account.State.UID = saved.UID
		account.State.MaxConcurrent = max
		if !account.State.ManualDisabled {
			account.State.Disabled = false
			account.State.DisabledBy = ""
			account.State.Reason = ""
			account.State.LastError = ""
			account.State.ErrCount = 0
			account.State.CoolUntil = time.Time{}
		}
		account.mu.Unlock()
	}); err != nil {
		return nil, err
	}
	return account, nil
}

// Remove deletes the account's auth document(s), state entry, and affinity
// bindings. Matching v1, a UID may have a canonical file plus duplicate aliases.
// The tombstone is raised under the credential lock before any file is deleted;
// an in-flight refresh therefore aborts instead of recreating the auth file.
func (p *Pool) Remove(uid string) error {
	if p == nil {
		return ErrAccountNotFound
	}
	p.authOpsMu.Lock()
	defer p.authOpsMu.Unlock()

	account, err := p.accountForMutation(uid)
	if err != nil {
		return err
	}

	account.credentialMu.Lock()
	if account.Deleted {
		account.credentialMu.Unlock()
		return ErrAccountNotFound
	}
	account.Deleted = true
	account.authGeneration++
	account.flightEpoch++

	account.mu.Lock()
	accountUID := strings.TrimSpace(account.Auth.UID)
	if accountUID == "" {
		accountUID = strings.TrimSpace(account.State.UID)
	}
	account.mu.Unlock()

	paths, err := p.authPathsForUID(accountUID)
	if err != nil {
		account.Deleted = false
		account.credentialMu.Unlock()
		return err
	}
	for _, path := range paths {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			account.Deleted = false
			account.credentialMu.Unlock()
			return fmt.Errorf("raccoon: remove auth file %s: %w", path, err)
		}
	}
	account.credentialMu.Unlock()

	p.mu.Lock()
	remaining := p.accounts[:0]
	for _, candidate := range p.accounts {
		if candidate == account {
			continue
		}
		remaining = append(remaining, candidate)
	}
	p.accounts = remaining
	delete(p.preserved, accountUID)
	p.dropAffinityLocked(accountUID)
	p.mu.Unlock()

	p.forgetTokenManagers(func(manager *TokenManager) { manager.ForgetAccount(account) })

	return p.SaveState()
}

// proxyURLForSlot resolves a configured slot without holding the credential
// lock across the pool read.
func (p *Pool) proxyURLForSlot(slotID string) string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.slots.URL(slotID)
}

// authPathsForUID returns the canonical file and any alias whose embedded UID
// matches.
func (p *Pool) authPathsForUID(uid string) ([]string, error) {
	paths := make([]string, 0, 2)
	seen := make(map[string]bool, 2)
	add := func(path string) {
		clean := filepath.Clean(path)
		if path == "" || seen[clean] {
			return
		}
		seen[clean] = true
		paths = append(paths, path)
	}

	if canonical, err := AuthPath(p.dir, uid); err == nil {
		// The canonical filename can collide with a different sanitized UID.
		// Delete it only when its embedded UID is verifiably this account.
		if auth, loadErr := LoadAuth(canonical); loadErr == nil && strings.TrimSpace(auth.UID) == uid {
			add(canonical)
		}
	}

	entries, err := os.ReadDir(p.folder)
	if errors.Is(err, os.ErrNotExist) {
		return paths, nil
	}
	if err != nil {
		return nil, fmt.Errorf("raccoon: read accounts directory %s: %w", p.folder, err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "raccoon-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		path := filepath.Join(p.folder, name)
		auth, err := LoadAuth(path)
		if err != nil {
			continue
		}
		if strings.TrimSpace(auth.UID) == uid {
			add(path)
		}
	}
	sort.Strings(paths)
	return paths, nil
}

func (p *Pool) dropAffinityLocked(uid string) {
	for key, bound := range p.affinity {
		if bound == uid {
			delete(p.affinity, key)
		}
	}
	kept := p.order[:0]
	for _, key := range p.order {
		if _, ok := p.affinity[key]; ok {
			kept = append(kept, key)
		}
	}
	p.order = kept
}

// verifyWritableAuth refuses to overwrite a file whose embedded UID differs or
// whose contents cannot be verified. A missing file is fine.
func (p *Pool) verifyWritableAuth(path, uid string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return errors.New("raccoon: auth path is empty")
	}
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return errors.New("raccoon: auth uid is empty")
	}

	existing, err := LoadAuth(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("raccoon: refusing to overwrite unreadable auth file %s: %w", path, err)
	}
	if strings.TrimSpace(existing.UID) != uid {
		return fmt.Errorf("%w: %s", ErrAuthPathCollision, path)
	}
	return nil
}
