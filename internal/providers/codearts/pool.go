package codearts

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/transport"
	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

const (
	// maxAffinityEntries bounds session affinity so a long-running process with
	// many conversations cannot grow the map without limit. The oldest batch is
	// evicted, matching v1's simple cap.
	maxAffinityEntries = 4096
	affinityEvictCount = 1024

	// noteSoftCooldown, noteErrThreshold, and noteErrCooldown mirror v1
	// note_error: soft failures cool for 60s, while three ordinary failures in
	// a row trigger a 600s cooldown and reset the counter.
	noteSoftCooldown = 60 * time.Second
	noteErrThreshold = 3
	noteErrCooldown  = 600 * time.Second

	// modelUnusableTTL bounds a recorded (account, model) "cannot call"
	// conclusion: after it expires (or the account restarts) the pair is
	// retried, so package and benefit rotation heal themselves.
	modelUnusableTTL = 30 * time.Minute
)

var (
	// ErrNoAccount means every account was excluded, unhealthy, cooling,
	// credit-exhausted, or at its concurrency limit.
	ErrNoAccount = errors.New("codearts: no account available")

	// ErrAccountNotFound means the requested UID is not in the pool.
	ErrAccountNotFound = errors.New("codearts: account not found")

	// ErrAuthPathCollision means a write would replace a token document whose
	// embedded user_id belongs to a different account (for example "a/b" and
	// "a_b" both sanitize to codearts-a_b.json).
	ErrAuthPathCollision = errors.New("codearts: auth path belongs to a different uid")
)

// PoolStats is the v1 CodeArts overview counter shape.
type PoolStats struct {
	Total    int `json:"total"`
	Healthy  int `json:"healthy"`
	Disabled int `json:"disabled"`
	Cooling  int `json:"cooling"`
	Limited  int `json:"limited"`
}

// Pool is the provider-owned CodeArts account pool. It owns auth loading,
// v1 list-state persistence, scheduler guards, session affinity, and proxy slot
// resolution.
//
// Pool locks are instance-local. Task 9 must ensure exactly one Pool exists per
// accounts directory (per process); two Provider instances pointed at the same
// directory would still race on state.json even though each Pool is internally
// consistent.
//
// Lock order:
//   - authOpsMu may be held across runtimeMu, pool.mu, account.mu, stateMu, and
//     auth-file I/O.
//   - runtimeMu may be held across a brief pool.mu access (released before
//     account locks) and account.mu.
//   - stateMu may be held across a brief pool.mu access and account.mu.
//   - pool.mu is never held while account.mu is taken; account.mu is never held
//     while pool.mu or stateMu is taken.
type Pool struct {
	station   Station
	dir       string
	folder    string
	statePath string

	mu               sync.RWMutex
	cfg              Config
	accounts         []*Account
	egressBackoff    bool
	slots            transport.Slots
	affinity         map[string]string
	order            []string
	affinityRotation providers.AffinityRotation

	// authOpsMu serializes Add/Remove/SetProxySlot auth-file operations.
	authOpsMu sync.Mutex

	// runtimeMu serializes runtime projections of config/proxy settings onto
	// accounts, so an Add/re-import final reapply cannot lose a concurrent
	// SetConfig/ApplyProxySlots update (or vice versa).
	runtimeMu sync.Mutex

	// stateMu serializes every full-file state snapshot and write so an older
	// snapshot cannot overwrite a later manual disable, note, or check-in.
	stateMu sync.Mutex

	// stateWriteHook is a test seam invoked after the snapshot is built and
	// before the state file write, while stateMu is held.
	stateWriteHook func()

	// addAccountHook is a test seam invoked after a new account is constructed
	// (or an existing account re-imported) but before the final runtime
	// projection. Tests use it to simulate a settings change in that window.
	addAccountHook func(*Account)

	// preserved keeps state entries whose auth file is absent or malformed. A
	// later save must not silently wipe their notes, manual disables, check-in
	// results, or unknown fields.
	preserved map[string]AccountState

	// limitValues/usageValues are the latest shared account-limit projection.
	// usageValues survives a nil-usage settings reload so daily counters are
	// not reset to zero between usage folds.
	limitValues   map[string]any
	usageValues   map[string]any
	limitsApplied bool

	// now is the scheduler clock. Production keeps time.Now; tests may set it.
	now func() time.Time
}

// NewPool loads every valid auth document under dir/codearts, merges
// dir/codearts/state.json, and applies cfg.MaxConcurrent. Auth files are
// independent: a malformed document is skipped. An unreadable, malformed, or
// unsupported state document is an error, because overwriting it would destroy
// manual disables and notes.
func NewPool(dir string, cfg Config) (*Pool, error) {
	return NewPoolForStation(dir, Mainland, cfg)
}

func NewPoolForStation(dir string, station Station, cfg Config) (*Pool, error) {
	station = stationOrDefault(station)
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, errors.New("codearts: accounts directory is empty")
	}
	dir = filepath.Clean(dir)

	p := &Pool{
		station:   station,
		dir:       dir,
		folder:    filepath.Join(dir, station.AccountsFolder),
		statePath: filepath.Join(dir, station.AccountsFolder, "state.json"),
		cfg:       cfg,
		affinity:  make(map[string]string),
		preserved: make(map[string]AccountState),
		now:       time.Now,
	}

	states, err := LoadState(p.statePath)
	if err != nil {
		return nil, fmt.Errorf("codearts: load state: %w", err)
	}

	auths, err := p.loadAuthFiles()
	if err != nil {
		return nil, err
	}

	maxConcurrent := maxConcurrentFor(cfg)
	accounts := make([]*Account, 0, len(auths))
	loaded := make(map[string]bool, len(auths))
	for _, loadedAuth := range auths {
		uid := strings.TrimSpace(loadedAuth.auth.UserID)
		state, ok := states[uid]
		if !ok {
			state = AccountState{Name: uid, TasksEnabled: true}
		}
		state.Name = uid
		account := p.newAccount(loadedAuth.auth, loadedAuth.path, state, maxConcurrent)
		accounts = append(accounts, account)
		loaded[uid] = true
	}
	sort.SliceStable(accounts, func(i, j int) bool {
		return strings.TrimSpace(accounts[i].Auth.UserID) < strings.TrimSpace(accounts[j].Auth.UserID)
	})

	// Keep state for accounts whose auth file is currently absent or malformed.
	for uid, state := range states {
		uid = strings.TrimSpace(uid)
		if uid == "" || loaded[uid] {
			continue
		}
		state.Name = uid
		p.preserved[uid] = state
	}

	p.accounts = accounts
	return p, nil
}

func maxConcurrentFor(cfg Config) int {
	return boundedInt(cfg.MaxConcurrent, defaultMaxConcurrent, minMaxConcurrent, maxMaxConcurrent)
}

func (p *Pool) newAccount(auth Auth, path string, state AccountState, maxConcurrent int) *Account {
	uid := strings.TrimSpace(auth.UserID)
	state.Name = uid
	account := &Account{
		Auth:           auth,
		State:          state,
		Path:           path,
		proxySlot:      strings.TrimSpace(auth.ProxySlot),
		pool:           p,
		maxConcurrent:  maxConcurrent,
		authGeneration: 1,
	}
	if state.Checkin != nil {
		account.Checkin = cloneCheckin(CheckinState(state.Checkin))
	}
	account.proxy = p.proxyURLForSlot(account.proxySlot)
	return account
}

type loadedAuth struct {
	auth      Auth
	path      string
	canonical bool
}

// loadAuthFiles reads codearts-*.json documents deterministically. The embedded
// user_id is authoritative; a canonical AuthPath file wins over a duplicate
// alias for the same UID.
func (p *Pool) loadAuthFiles() ([]loadedAuth, error) {
	entries, err := os.ReadDir(p.folder)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("codearts: read accounts directory %s: %w", p.folder, err)
	}

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "codearts-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)

	loaded := make([]loadedAuth, 0, len(names))
	for _, name := range names {
		path := filepath.Join(p.folder, name)
		auth, err := LoadAuthForStation(path, p.station)
		if err != nil {
			continue
		}
		uid := strings.TrimSpace(auth.UserID)
		if uid == "" {
			continue
		}
		canonicalPath, err := AuthPathForStation(p.dir, p.station, uid)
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
		leftUID := strings.TrimSpace(loaded[i].auth.UserID)
		rightUID := strings.TrimSpace(loaded[j].auth.UserID)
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
		uid := strings.TrimSpace(item.auth.UserID)
		if seen[uid] {
			continue
		}
		seen[uid] = true
		unique = append(unique, item)
	}
	return unique, nil
}

func (p *Pool) nowTime() time.Time {
	if p == nil {
		return time.Now()
	}
	p.mu.RLock()
	now := p.now
	p.mu.RUnlock()
	if now == nil {
		return time.Now()
	}
	return now()
}

// SaveState writes accounts/codearts/state.json as the v1 bare list, preserving
// state for accounts whose auth files are not currently loaded and every
// unknown field carried by AccountState. Snapshot and write are serialized so
// an older full-file snapshot cannot overwrite a later mutation.
func (p *Pool) SaveState() error {
	if p == nil {
		return errors.New("codearts: pool is nil")
	}
	p.stateMu.Lock()
	defer p.stateMu.Unlock()
	return p.saveStateLocked()
}

// mutateState serializes a state mutation with its snapshot and write under
// stateMu. Callers must not call SaveState from fn.
func (p *Pool) mutateState(fn func()) error {
	if p == nil {
		return errors.New("codearts: pool is nil")
	}
	p.stateMu.Lock()
	defer p.stateMu.Unlock()
	fn()
	return p.saveStateLocked()
}

// saveStateLocked builds and writes one full v1 state snapshot. The caller holds
// stateMu.
func (p *Pool) saveStateLocked() error {
	p.mu.RLock()
	accounts := append([]*Account(nil), p.accounts...)
	preserved := make(map[string]AccountState, len(p.preserved))
	for uid, state := range p.preserved {
		preserved[uid] = state
	}
	statePath := p.statePath
	p.mu.RUnlock()

	states := make(map[string]AccountState, len(accounts)+len(preserved))
	for uid, state := range preserved {
		states[uid] = state
	}
	for _, account := range accounts {
		account.mu.Lock()
		uid := account.uidLocked()
		state := account.State
		state.Name = uid
		if account.Checkin != nil {
			state.Checkin = map[string]any(cloneCheckin(account.Checkin))
		} else if account.State.Checkin != nil {
			state.Checkin = map[string]any(cloneCheckin(CheckinState(account.State.Checkin)))
		} else {
			state.Checkin = nil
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
	if err := SaveState(statePath, states); err != nil {
		return fmt.Errorf("codearts: save state: %w", err)
	}
	return nil
}

// Accounts returns a snapshot of account pointers sorted by their current UID.
func (p *Pool) Accounts() []*Account {
	if p == nil {
		return nil
	}
	p.mu.RLock()
	accounts := append([]*Account(nil), p.accounts...)
	p.mu.RUnlock()
	sort.SliceStable(accounts, func(i, j int) bool {
		left, _ := accounts[i].currentUID()
		right, _ := accounts[j].currentUID()
		return left < right
	})
	return accounts
}

// Get returns the live account whose embedded auth UID or state UID matches
// uid.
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

// Stats returns the v1 overview counters. A known credit-exhausted account is
// still counted healthy, matching v1's stats (the scheduler separately parks
// it).
func (p *Pool) Stats() PoolStats {
	stats := PoolStats{}
	if p == nil {
		return stats
	}
	now := p.nowTime()
	for _, account := range p.Accounts() {
		account.mu.Lock()
		disabled := account.State.Disabled || account.State.ManualDisabled
		cooling := !disabled && account.State.CoolUntil > unixSeconds(now)
		guard := ""
		if !disabled && !cooling {
			guard = account.guardBlockedLocked("")
		}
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

// Pick chooses a healthy account under its concurrency limit: session affinity
// first, then model capability, then v1's rank
// (active_concurrent, urgent, last_used, uid).
//
// Model capability follows v1's `capable or candidates` fallback: if at least
// one eligible account claims the requested model, only those capable accounts
// are considered; if none claim it, every candidate (including accounts with an
// unknown/stale catalog) remains eligible.
//
// Expiring-credit priority is the "urgent" rank field only. It breaks ties
// within the same active-concurrency tier; a busy expiring account never
// outranks a less busy non-expiring account, matching v1 exactly.
func (p *Pool) Pick(model, sessionKey string, exclude map[string]bool, routing ...providers.AffinityPolicy) (*Account, error) {
	if p == nil {
		return nil, ErrNoAccount
	}
	now := p.nowTime()

	expiringFirst := p.expiringPriorityEnabled()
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
			selection := account.selectionSnapshot(now, model)
			if selection.removed || selection.uid != affinityUID ||
				!selection.healthy || selection.guard != "" || selection.active >= selection.max {
				continue
			}
			if selection.modelUnusableReason != "" {
				continue
			}
			if egressEnabled && !transport.EgressAllowed(account.ProxyURL()) {
				continue
			}
			if account.HasModel(model) {
				return account, nil
			}
		}
	}

	type candidate struct {
		account  *Account
		uid      string
		active   int
		lastUsed time.Time
		urgent   int
	}
	candidates := make([]candidate, 0, len(accounts))
	for _, account := range accounts {
		selection := account.selectionSnapshot(now, model)
		if selection.removed || exclude[selection.uid] ||
			!selection.healthy || selection.guard != "" || selection.active >= selection.max {
			continue
		}
		// A model-permission conclusion is evidence about this exact
		// (account, model) pair even when the catalogue no longer lists the
		// model. Apply it before capability narrowing so a marked account is
		// never chosen through the "unknown model" fallback.
		if selection.modelUnusableReason != "" {
			continue
		}
		urgent := 1
		if expiringFirst && selection.expiring > 0 {
			urgent = 0
		}
		candidates = append(candidates, candidate{
			account:  account,
			uid:      selection.uid,
			active:   selection.active,
			lastUsed: selection.lastUsed,
			urgent:   urgent,
		})
	}
	if len(candidates) == 0 {
		return nil, ErrNoAccount
	}
	// v1 uses `capable or candidates`: capability narrows the set only when at
	// least one eligible candidate claims the model. Otherwise every candidate is
	// eligible, keeping an unknown or stale catalog from taking the pool offline.
	// A recorded model-unusable conclusion excludes that (account, model) pair;
	// when the upstream has rejected every catalog-capable account for the
	// model there is nothing to fall back to — return instead of retrying.
	selected := candidates
	capable := make([]candidate, 0, len(candidates))
	for _, item := range candidates {
		if item.account.HasModel(model) {
			capable = append(capable, item)
		}
	}
	if len(capable) > 0 {
		usable := make([]candidate, 0, len(capable))
		for _, item := range capable {
			if _, blocked := item.account.ModelUnusable(model, now); !blocked {
				usable = append(usable, item)
			}
		}
		if len(usable) > 0 {
			selected = usable
		} else {
			return nil, ErrNoAccount
		}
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
			// before the least-busy/expiring ordering below.
			selected = nil
			for _, uid := range p.affinityRotation.Candidates(uids, policy) {
				selected = append(selected, byUID[uid])
			}
		}
	}
	sort.SliceStable(selected, func(i, j int) bool {
		if selected[i].active != selected[j].active {
			return selected[i].active < selected[j].active
		}
		if selected[i].urgent != selected[j].urgent {
			return selected[i].urgent < selected[j].urgent
		}
		if !selected[i].lastUsed.Equal(selected[j].lastUsed) {
			return selected[i].lastUsed.Before(selected[j].lastUsed)
		}
		return selected[i].uid < selected[j].uid
	})
	if pageReady {
		// Preserve CodeArts's least-busy/expiring priorities; only ties rotate
		// on the page cursor rather than the global last-used ordering.
		uids := []string{}
		byUID := map[string]*Account{}
		best := selected[0]
		for _, item := range selected {
			if item.active == best.active && item.urgent == best.urgent {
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

func (p *Pool) expiringPriorityEnabled() bool {
	if p == nil {
		return false
	}
	p.mu.RLock()
	enabled := p.cfg.CreditsExpiringPriority
	p.mu.RUnlock()
	return enabled
}

// authCooldownConfigured reports whether the operator enabled the recoverable
// auth backoff path (auth_cooldown_seconds > 0).
func (p *Pool) authCooldownConfigured() bool {
	return p.cooldownConfig().auth > 0
}

// BindSession records session affinity for the next Pick. The map is bounded;
// the oldest entries are evicted when it grows.
func (p *Pool) BindSession(sessionKey, uid string) {
	if p == nil {
		return
	}
	sessionKey = strings.TrimSpace(sessionKey)
	uid = strings.TrimSpace(uid)
	if sessionKey == "" || uid == "" {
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

// Acquire reserves one concurrency slot. It does not re-check health; Pick
// already did. The tombstone check still applies so Remove wins a race.
func (p *Pool) AcquireWait(ctx context.Context, a *Account, wait time.Duration) bool {
	if wait <= 0 {
		return p.Acquire(a)
	}
	if p.Acquire(a) {
		return true
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return false
		case <-ticker.C:
			if p.Acquire(a) {
				return true
			}
		}
	}
}

func (p *Pool) Acquire(a *Account) bool {
	if p == nil || a == nil {
		return false
	}
	now := p.nowTime()

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.removed {
		return false
	}
	max := normalizedMaxConcurrent(a.maxConcurrent)
	if a.activeConcurrent >= max {
		return false
	}
	a.activeConcurrent++
	a.lastUsed = now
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

// NoteSuccess clears transient failure state after a successful request:
// err_count, cool_until, and last_error. Matching v1, a manual disable and its
// reason are untouched. State is written only when something changed.
func (p *Pool) NoteSuccess(a *Account) error {
	if a == nil {
		return nil
	}
	if p == nil {
		return errors.New("codearts: pool is nil")
	}

	p.stateMu.Lock()
	defer p.stateMu.Unlock()

	a.mu.Lock()
	changed := a.State.ErrCount != 0 || a.State.CoolUntil != 0 || a.State.LastError != "" ||
		a.authErrCount != 0 || a.State.CreditExhaustedStreak != 0
	if changed {
		a.State.ErrCount = 0
		a.State.CoolUntil = 0
		a.State.LastError = ""
		a.authErrCount = 0
		a.State.CreditExhaustedStreak = 0
	}
	a.mu.Unlock()
	if !changed {
		return nil
	}
	return p.saveStateLocked()
}

// NoteEgress records a connection-layer failure for one account: the
// transport or an egress-marked 502/503/504 answered, which says nothing
// about the account itself. Only the redacted LastError is written — no
// err_count, no cooldown, no disable — so a network blip cannot park the
// pool. State is written only when the message actually changed.
func (p *Pool) NoteEgress(a *Account, message string) error {
	if a == nil {
		return nil
	}
	if p == nil {
		return errors.New("codearts: pool is nil")
	}

	p.stateMu.Lock()
	defer p.stateMu.Unlock()

	a.mu.Lock()
	redacted := truncateRunes(redactText(message, codeartsSecretValues(a.Auth)), maxStateNoteRunes)
	changed := a.State.LastError != redacted
	if changed {
		a.State.LastError = redacted
	}
	a.mu.Unlock()
	if !changed {
		return nil
	}
	return p.saveStateLocked()
}

// NoteError records a request failure with v1 semantics. A terminal failure
// disables the account unless it is manually disabled, in which case manual
// state and reason are never overwritten. A soft failure sets a 60s cooldown.
// Ordinary failures increment err_count and, on the third consecutive failure,
// set a 600s cooldown and reset the counter. The message is redacted and capped
// at 200 runes, and state is persisted on every call.
func (p *Pool) NoteError(a *Account, message string, soft, terminal bool) error {
	if a == nil {
		return nil
	}
	if p == nil {
		return errors.New("codearts: pool is nil")
	}
	now := p.nowTime()
	cooldowns := p.cooldownConfig()

	return p.mutateState(func() {
		a.mu.Lock()
		redacted := truncateRunes(redactText(message, codeartsSecretValues(a.Auth)), maxStateNoteRunes)
		a.State.LastError = redacted
		a.State.CreditExhaustedStreak = 0
		switch {
		case terminal:
			if !a.State.ManualDisabled {
				a.State.Disabled = true
				a.State.ManualDisabled = false
				a.State.Reason = redacted
			}
		case soft:
			if cooldowns.soft > 0 {
				a.State.CoolUntil = unixSeconds(now.Add(time.Duration(cooldowns.soft * float64(time.Second))))
			}
		default:
			a.State.ErrCount++
			if a.State.ErrCount >= cooldowns.errThreshold {
				if cooldowns.err > 0 {
					a.State.CoolUntil = unixSeconds(now.Add(time.Duration(cooldowns.err * float64(time.Second))))
				}
				a.State.ErrCount = 0
			}
		}
		a.mu.Unlock()
	})
}

// softCooldown returns the effective bounded soft-failure window. A zero
// operator setting means the failure is recorded without a cooldown.
func (p *Pool) softCooldown() time.Duration {
	cooldowns := p.cooldownConfig()
	if cooldowns.soft <= 0 {
		return 0
	}
	return time.Duration(cooldowns.soft * float64(time.Second))
}

// cooldownConfig snapshots the operator-configured cooldown parameters under
// the pool lock. soft/err of 0 mean "record the failure, cool nothing".
type cooldownParameters struct {
	soft         float64
	err          float64
	errThreshold int
	credit       float64
	auth         float64
	authMax      float64
}

func (p *Pool) cooldownConfig() cooldownParameters {
	if p == nil {
		return cooldownParameters{soft: noteSoftCooldown.Seconds(), err: noteErrCooldown.Seconds(), errThreshold: noteErrThreshold, authMax: 1800}
	}
	p.mu.RLock()
	cfg := p.cfg
	p.mu.RUnlock()
	if cfg.SoftCooldownSeconds == 0 && cfg.ErrCooldownSeconds == 0 &&
		cfg.ErrThreshold == 0 && cfg.CreditCooldownSeconds == 0 &&
		cfg.AuthCooldownSeconds == 0 && cfg.AuthCooldownMaxSeconds == 0 {
		// A hand-constructed zero Config (tests, embedders) means "not
		// configured": keep the v1 constants. A normalizeConfig-produced
		// Config always carries soft/err/threshold defaults, so this
		// sentinel can never mask an explicit "no cooldown" setting.
		return cooldownParameters{
			soft:         noteSoftCooldown.Seconds(),
			err:          noteErrCooldown.Seconds(),
			errThreshold: noteErrThreshold,
			authMax:      1800,
		}
	}
	return cooldownParameters{
		soft:         cfg.SoftCooldownSeconds,
		err:          cfg.ErrCooldownSeconds,
		errThreshold: cfg.ErrThreshold,
		credit:       cfg.CreditCooldownSeconds,
		auth:         cfg.AuthCooldownSeconds,
		authMax:      cfg.AuthCooldownMaxSeconds,
	}
}

// NoteTimedCooldown records a failure with an explicit recoverable cooldown,
// resetting the strike counter without disabling the account. The credit
// exhaustion path uses it when credit_cooldown_seconds is configured.
func (p *Pool) NoteTimedCooldown(a *Account, message string, cooldown time.Duration) error {
	if a == nil {
		return nil
	}
	if p == nil {
		return errors.New("codearts: pool is nil")
	}
	now := p.nowTime()
	return p.mutateState(func() {
		a.mu.Lock()
		a.State.LastError = truncateRunes(redactText(message, codeartsSecretValues(a.Auth)), maxStateNoteRunes)
		a.State.CoolUntil = unixSeconds(now.Add(cooldown))
		a.State.ErrCount = 0
		a.mu.Unlock()
	})
}

// NoteCreditExhausted applies upstream v2.9.4's per-account exponential credit
// cooldown: base * 2^(streak-1), capped at max(base, 3600s), with the streak
// capped at 6 and persisted so a restart cannot reset the backoff. It returns
// the applied cooldown duration.
func (p *Pool) NoteCreditExhausted(a *Account, message string) (time.Duration, error) {
	if a == nil {
		return 0, nil
	}
	if p == nil {
		return 0, errors.New("codearts: pool is nil")
	}
	now := p.nowTime()
	cooldowns := p.cooldownConfig()
	base := time.Duration(cooldowns.credit * float64(time.Second))
	var delay time.Duration
	err := p.mutateState(func() {
		a.mu.Lock()
		redacted := truncateRunes(redactText(message, codeartsSecretValues(a.Auth)), maxStateNoteRunes)
		a.State.LastError = redacted
		if a.State.CreditExhaustedStreak < 6 {
			a.State.CreditExhaustedStreak++
		}
		if base > 0 {
			streak := a.State.CreditExhaustedStreak
			if streak < 1 {
				streak = 1
			}
			capDuration := base
			if minimumCap := 3600 * time.Second; capDuration < minimumCap {
				capDuration = minimumCap
			}
			delay = base * time.Duration(1<<uint(streak-1))
			if delay > capDuration {
				delay = capDuration
			}
			a.State.CoolUntil = unixSeconds(now.Add(delay))
		} else {
			a.State.CoolUntil = 0
		}
		a.State.ErrCount = 0
		a.mu.Unlock()
	})
	return delay, err
}

// authBackoffCap bounds the exponential multiplier so the backoff stops
// growing after a handful of consecutive auth failures.
const authBackoffCap = 6

// NoteAuthFailure records an authentication failure with exponential backoff
// (auth_cooldown_seconds × 2^(n-1), capped at auth_cooldown_max_seconds) in
// place of the terminal disable. The counter is runtime-only and resets on
// NoteSuccess.
func (p *Pool) NoteAuthFailure(a *Account, message string) error {
	if a == nil {
		return nil
	}
	if p == nil {
		return errors.New("codearts: pool is nil")
	}
	now := p.nowTime()
	cooldowns := p.cooldownConfig()
	base := time.Duration(cooldowns.auth * float64(time.Second))
	if base <= 0 {
		base = noteSoftCooldown
	}
	maximum := time.Duration(cooldowns.authMax * float64(time.Second))
	if maximum <= 0 {
		maximum = base
	}

	return p.mutateState(func() {
		a.mu.Lock()
		a.State.LastError = truncateRunes(redactText(message, codeartsSecretValues(a.Auth)), maxStateNoteRunes)
		a.authErrCount++
		multiplier := a.authErrCount
		if multiplier > authBackoffCap {
			multiplier = authBackoffCap
		}
		backoff := base * time.Duration(1<<uint(multiplier-1))
		if backoff > maximum {
			backoff = maximum
		}
		a.State.CoolUntil = unixSeconds(now.Add(backoff))
		a.mu.Unlock()
	})
}

// Disable applies a manual disable. The manual marker keeps a later credits or
// token refresh from clearing it. Mutation and state write share stateMu.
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
		account.State.Reason = ""
		account.State.LastError = ""
		account.State.ErrCount = 0
		account.State.CoolUntil = 0
		account.State.CreditExhaustedStreak = 0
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
		account.State.CoolUntil = 0
		account.State.ErrCount = 0
		account.State.CreditExhaustedStreak = 0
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
		account.State.Note = truncateRunes(strings.TrimSpace(note), maxStateNoteRunes)
		account.mu.Unlock()
	})
}

// SetTasksEnabled toggles automatic task/reward behavior for one account.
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
// it against the current slot list. An empty slot id clears the binding. The
// target file is verified to belong to this account before any write.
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

	account.mu.Lock()
	if account.removed {
		account.mu.Unlock()
		return ErrAccountNotFound
	}
	accountUID := account.uidLocked()
	path := strings.TrimSpace(account.Path)
	auth := account.Auth
	account.mu.Unlock()

	if path == "" {
		path, err = AuthPathForStation(p.dir, p.station, accountUID)
		if err != nil {
			return err
		}
	}
	if err := p.verifyWritableAuth(path, accountUID); err != nil {
		return err
	}

	auth.ProxySlot = slotID
	if err := SaveAuthForStation(path, auth, p.station); err != nil {
		return fmt.Errorf("codearts: save proxy slot: %w", err)
	}
	saved, err := LoadAuthForStation(path, p.station)
	if err != nil {
		return fmt.Errorf("codearts: reload proxy slot: %w", err)
	}
	proxy := p.proxyURLForSlot(slotID)

	account.mu.Lock()
	account.Auth = saved
	account.Path = path
	account.proxySlot = slotID
	account.proxy = proxy
	account.mu.Unlock()
	return nil
}

// ApplyProxySlots replaces the slot list and resolves every account binding.
// Missing or disabled slots resolve to direct while the persisted binding
// stays on disk for re-enabling. runtimeMu serializes the projection with
// concurrent Add/re-import so a new account cannot keep a stale URL.
func (p *Pool) ApplyProxySlots(slots transport.Slots) {
	if p == nil {
		return
	}
	copied := append(transport.Slots(nil), slots...)

	p.runtimeMu.Lock()
	defer p.runtimeMu.Unlock()

	p.mu.Lock()
	p.slots = copied
	accounts := append([]*Account(nil), p.accounts...)
	p.mu.Unlock()

	for _, account := range accounts {
		account.mu.Lock()
		slot := account.proxySlotLocked()
		account.proxy = copied.URL(slot)
		account.mu.Unlock()
	}
}

// SetConfig replaces the pool configuration and applies max_concurrent to
// every account. runtimeMu serializes the projection with Add/re-import.
func (p *Pool) SetConfig(cfg Config) {
	if p == nil {
		return
	}
	max := maxConcurrentFor(cfg)

	p.runtimeMu.Lock()
	defer p.runtimeMu.Unlock()

	p.mu.Lock()
	p.cfg = cfg
	accounts := append([]*Account(nil), p.accounts...)
	p.mu.Unlock()
	for _, account := range accounts {
		account.setMaxConcurrent(max)
	}
}

// reapplyRuntimeSettings projects the latest cfg and proxy slots onto one
// account. Add and re-import call it after membership/auth changes so a
// settings update racing the import cannot leave the account with stale
// max_concurrent or proxy values.
func (p *Pool) reapplyRuntimeSettings(account *Account) {
	if p == nil || account == nil {
		return
	}

	p.runtimeMu.Lock()
	defer p.runtimeMu.Unlock()

	p.mu.RLock()
	cfg := p.cfg
	slots := append(transport.Slots(nil), p.slots...)
	p.mu.RUnlock()

	account.mu.Lock()
	account.maxConcurrent = normalizedMaxConcurrent(maxConcurrentFor(cfg))
	account.proxy = slots.URL(account.proxySlotLocked())
	account.mu.Unlock()
	p.applyStoredLimits(account)
}

// ApplyLimits projects the shared account limits and today's folded usage onto
// every CodeArts account. values uses the panel's grouped shape
// ({"reserve_credits":{"global":1000}, ...}); usage is the CodeArts realm fold
// ({"tokens":{uid:n}, "credits":{uid:x}, "models":{uid:{model:n}}}). A nil
// usage keeps the last known counters, matching the LimitApplier contract.
func (p *Pool) ApplyLimits(values, usage map[string]any) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.limitValues = cloneAnyMap(values)
	if usage != nil {
		p.usageValues = cloneAnyMap(usage)
	}
	p.limitsApplied = true
	storedValues := p.limitValues
	storedUsage := p.usageValues
	p.mu.Unlock()

	for _, account := range p.Accounts() {
		applyLimitsToAccount(account, storedValues, storedUsage)
	}
}

// applyStoredLimits gives accounts added after the last ApplyLimits the same
// guard projection as the accounts already in the pool.
func (p *Pool) applyStoredLimits(account *Account) {
	if p == nil || account == nil {
		return
	}
	p.mu.RLock()
	applied := p.limitsApplied
	values := p.limitValues
	usage := p.usageValues
	p.mu.RUnlock()
	if !applied {
		return
	}
	applyLimitsToAccount(account, values, usage)
}

func applyLimitsToAccount(account *Account, values, usage map[string]any) {
	if account == nil {
		return
	}
	account.mu.Lock()
	account.reserveCredits = limitGlobal(values, "reserve_credits")
	account.dailyTokenLimit = limitGlobal(values, "daily_token_limit")
	account.dailyCreditLimit = limitGlobal(values, "daily_credit_limit")
	account.modelDailyTokenLimit = limitGlobal(values, "model_daily_token_limit")
	if usage != nil {
		uid := strings.TrimSpace(account.Auth.UserID)
		if uid == "" {
			uid = strings.TrimSpace(account.State.Name)
		}
		tokens := int64(0)
		if value, ok := lookupNumber(usageGroup(usage, "tokens"), uid); ok {
			tokens = int64(value)
		}
		credits := float64(0)
		if value, ok := lookupNumber(usageGroup(usage, "credits"), uid); ok {
			credits = value
		}
		account.dailyTokensToday = &tokens
		account.dailyCreditsToday = &credits
		account.modelDailyTokens = lookupModelCounts(usageGroup(usage, "models"), uid)
	}
	account.mu.Unlock()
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

func cloneAnyMap(value map[string]any) map[string]any {
	if value == nil {
		return nil
	}
	out := make(map[string]any, len(value))
	for key, item := range value {
		if nested, ok := item.(map[string]any); ok {
			out[key] = cloneAnyMap(nested)
			continue
		}
		out[key] = item
	}
	return out
}

// Add imports or replaces one account under the canonical AuthPath. It refuses
// to overwrite a file whose embedded user_id differs (sanitized filename
// collisions). Re-import preserves manual state, notes, check-in results, tasks,
// and the previously selected proxy slot.
func (p *Pool) Add(auth Auth) (*Account, error) {
	if p == nil {
		return nil, errors.New("codearts: pool is nil")
	}
	auth.UserID = strings.TrimSpace(auth.UserID)
	if auth.UserID == "" {
		return nil, errors.New("codearts: auth requires user_id")
	}
	if p.station.ID != Mainland.ID && strings.TrimSpace(auth.Station) == "" {
		return nil, errors.New("codearts: international auth requires an explicit station")
	}
	if !authBelongsToStation(auth, p.station) {
		return nil, errors.New("codearts: auth station does not match the account folder")
	}
	if !authHasSigningToken(auth) {
		return nil, errors.New("codearts: auth requires a signing token")
	}

	path, err := AuthPathForStation(p.dir, p.station, auth.UserID)
	if err != nil {
		return nil, err
	}

	p.authOpsMu.Lock()
	defer p.authOpsMu.Unlock()

	if account := p.Get(auth.UserID); account != nil {
		return p.reimportAccount(account, path, auth)
	}
	return p.addNewAccount(path, auth)
}

func (p *Pool) addNewAccount(path string, auth Auth) (*Account, error) {
	uid := strings.TrimSpace(auth.UserID)
	if err := p.verifyWritableAuth(path, uid); err != nil {
		return nil, err
	}
	if err := SaveAuthForStation(path, auth, p.station); err != nil {
		return nil, err
	}
	saved, err := LoadAuthForStation(path, p.station)
	if err != nil {
		return nil, err
	}

	p.mu.RLock()
	maxConcurrent := maxConcurrentFor(p.cfg)
	state, hadPreserved := p.preserved[uid]
	p.mu.RUnlock()
	if !hadPreserved {
		state = AccountState{Name: uid, TasksEnabled: true}
	}
	account := p.newAccount(saved, path, state, maxConcurrent)
	if p.addAccountHook != nil {
		p.addAccountHook(account)
	}

	p.mu.Lock()
	delete(p.preserved, uid)
	p.accounts = append(p.accounts, account)
	p.mu.Unlock()
	p.reapplyRuntimeSettings(account)

	if err := p.SaveState(); err != nil {
		account.mu.Lock()
		account.removed = true
		account.mu.Unlock()
		p.mu.Lock()
		kept := p.accounts[:0]
		for _, candidate := range p.accounts {
			if candidate != account {
				kept = append(kept, candidate)
			}
		}
		p.accounts = kept
		if hadPreserved {
			p.preserved[uid] = state
		}
		p.mu.Unlock()
		return nil, err
	}
	return account, nil
}

// reimportAccount replaces credentials on the canonical *Account while
// preserving manual state, notes, check-in results, tasks, and an existing
// proxy slot. Matching v1, a fresh login document does not erase the operator's
// panel-side choices.
func (p *Pool) reimportAccount(account *Account, path string, auth Auth) (*Account, error) {
	account.mu.Lock()
	if account.removed {
		account.mu.Unlock()
		return nil, ErrAccountNotFound
	}
	existingSlot := strings.TrimSpace(account.proxySlot)
	if existingSlot == "" {
		existingSlot = strings.TrimSpace(account.Auth.ProxySlot)
	}
	account.mu.Unlock()
	if strings.TrimSpace(auth.ProxySlot) == "" {
		auth.ProxySlot = existingSlot
	}
	uid := strings.TrimSpace(auth.UserID)

	if err := p.verifyWritableAuth(path, uid); err != nil {
		return nil, err
	}
	if err := SaveAuthForStation(path, auth, p.station); err != nil {
		return nil, err
	}
	saved, err := LoadAuthForStation(path, p.station)
	if err != nil {
		return nil, err
	}
	proxy := p.proxyURLForSlot(strings.TrimSpace(saved.ProxySlot))

	account.modelsMu.Lock()
	account.mu.Lock()
	account.Auth = saved
	account.Path = path
	account.proxySlot = strings.TrimSpace(saved.ProxySlot)
	account.proxy = proxy
	account.authGeneration++
	account.modelsEpoch++
	account.Models = nil
	account.modelBenefit = nil
	account.modelsFetchedAt = time.Time{}
	account.modelsAttemptedAt = time.Time{}
	account.modelsFlight = nil
	account.State.Name = uid
	if !account.State.ManualDisabled {
		account.State.Disabled = false
		account.State.Reason = ""
		account.State.LastError = ""
		account.State.ErrCount = 0
		account.State.CoolUntil = 0
		account.State.CreditExhaustedStreak = 0
	}
	account.mu.Unlock()
	account.modelsMu.Unlock()

	if p.addAccountHook != nil {
		p.addAccountHook(account)
	}
	p.reapplyRuntimeSettings(account)

	p.mu.Lock()
	delete(p.preserved, uid)
	p.mu.Unlock()
	if err := p.SaveState(); err != nil {
		return nil, err
	}
	return account, nil
}

// Remove deletes the account's auth document(s), state entry, and affinity
// bindings. A sanitized canonical filename is only deleted when its embedded
// UID verifiably belongs to this account.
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

	account.mu.Lock()
	if account.removed {
		account.mu.Unlock()
		return ErrAccountNotFound
	}
	account.removed = true
	accountUID := account.uidLocked()
	account.mu.Unlock()

	paths, err := p.authPathsForUID(accountUID)
	if err != nil {
		account.mu.Lock()
		account.removed = false
		account.mu.Unlock()
		return err
	}
	for _, path := range paths {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			account.mu.Lock()
			account.removed = false
			account.mu.Unlock()
			return fmt.Errorf("codearts: remove auth file %s: %w", path, err)
		}
	}

	p.mu.Lock()
	remaining := p.accounts[:0]
	for _, candidate := range p.accounts {
		if candidate != account {
			remaining = append(remaining, candidate)
		}
	}
	p.accounts = remaining
	delete(p.preserved, accountUID)
	p.dropAffinityLocked(accountUID)
	p.mu.Unlock()

	return p.SaveState()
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

	uid = strings.TrimSpace(uid)
	if uid == "" {
		return paths, nil
	}
	if canonical, err := AuthPathForStation(p.dir, p.station, uid); err == nil {
		// The canonical filename can collide with a different sanitized UID.
		// Delete it only when its embedded UID is verifiably this account.
		if auth, loadErr := LoadAuthForStation(canonical, p.station); loadErr == nil && strings.TrimSpace(auth.UserID) == uid {
			add(canonical)
		}
	}

	entries, err := os.ReadDir(p.folder)
	if errors.Is(err, os.ErrNotExist) {
		return paths, nil
	}
	if err != nil {
		return nil, fmt.Errorf("codearts: read accounts directory %s: %w", p.folder, err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "codearts-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		path := filepath.Join(p.folder, name)
		auth, err := LoadAuthForStation(path, p.station)
		if err != nil {
			continue
		}
		if strings.TrimSpace(auth.UserID) == uid {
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

func (p *Pool) proxyURLForSlot(slotID string) string {
	if p == nil {
		return ""
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.slots.URL(slotID)
}

// verifyWritableAuth refuses to overwrite a file whose embedded UID differs or
// whose contents cannot be verified. A missing file is fine.
func (p *Pool) verifyWritableAuth(path, uid string) error {
	return verifyAuthOwnershipForStation(path, uid, p.station)
}
