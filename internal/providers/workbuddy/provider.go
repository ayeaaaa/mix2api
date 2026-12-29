package workbuddy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/checkinpacing"
	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
	"github.com/ayeaaaa/mix2api-v2/internal/core/transport"
	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

const (
	// ProviderID prefixes the stable provider instance identifiers.
	ProviderID = "workbuddy"

	// ProviderIDIntl and ProviderIDCN are the per-realm IDs returned by ID.
	ProviderIDIntl = "workbuddy-intl"
	ProviderIDCN   = "workbuddy-cn"

	// ProviderRealmIntl and ProviderRealmCN are the unique realm keys.
	ProviderRealmIntl = realmIntl
	ProviderRealmCN   = realmCN
)

// Provider is one WorkBuddy realm instance. The two instances share the same
// implementation but own separate configuration and account pools filtered to
// the instance realm.
type Provider struct {
	realm       string
	store       *config.Store
	accountsDir string

	mu  sync.RWMutex
	cfg Config

	// configMu caches the parsed shared settings until the file's mtime/size
	// changes. Chat requests call refreshChatConfig on every turn; reparsing
	// the whole settings document there is unnecessary when nothing changed.
	configMu       sync.Mutex
	configPath     string
	configModTime  time.Time
	configSize     int64
	configExists   bool
	configCached   bool
	configCacheCfg Config
	configLoadHook func()

	// peer is the sibling WorkBuddy realm provider used only for the opt-in
	// intl→cn fallback. SetPeer wires it from app composition (Task 11).
	peer *Provider

	// raccoonFallback is the opt-in cross-provider target for a chain entry
	// named "raccoon". It is wired by app composition and nil by default.
	raccoonFallback providers.Provider

	// admission is the process-wide chat limiter shared by the intl/cn
	// instances when app composition calls SetAdmission. Nil falls back to a
	// provider-local limiter for isolated tests/embedders. Guarded by mu.
	admission *Admission

	// chatBaseURL and chatDoer are same-package test seams for the chat path.
	// Their zero values use the account product endpoint and the provider
	// transport respectively.
	chatBaseURL string
	chatDoer    ContextHTTPDoer
	// searchBaseURL is a same-package test seam for the agentic search
	// endpoint. Its zero value uses the account domain or product endpoint.
	searchBaseURL string
	// searchDoer is a same-package test seam for the agentic search request.
	// Its zero value uses the provider transport.
	searchDoer ContextHTTPDoer

	// transport is the shared core HTTP client wired in by the auth/chat
	// slices. New creates it but performs no network I/O.
	transport *transport.Client

	// oauthMu guards this provider's browser-login session table. Sessions
	// store the upstream state, realm, platform, and selected proxy slot; they
	// never store tokens beyond what the completed Auth is about to save.
	oauthMu       sync.Mutex
	oauthSessions map[string]*oauthSession
	oauthReserved map[string]bool
	oauthNow      func() time.Time
	oauthClient   oauthDoer
	oauthBaseURL  string

	// loginTakenSlots is an optional composition callback returning proxy slot
	// ids that belong to another provider (for example CodeArts-bound slots).
	// Auto login selection excludes them so one credential is not bound to two
	// providers. It is called without the OAuth lock held.
	loginTakenSlots func() []string

	// OAuth request budgets. Zero uses the v1-compatible defaults (30s start
	// and token polls, 15s profile lookup); tests can shorten them.
	oauthStartTimeout   time.Duration
	oauthTokenTimeout   time.Duration
	oauthProfileTimeout time.Duration

	// poolOnce/pool own this realm's account pool. New initializes it eagerly
	// so an unreadable accounts directory is reported at construction;
	// NewPool is idempotent for later callers.
	poolOnce sync.Once
	pool     *Pool
	poolErr  error

	// trialActivationMu/At throttle on-demand intl 429/14017 trial activation.
	trialActivationMu sync.Mutex
	trialActivationAt map[string]time.Time
	// trialBaseURL is a test seam; empty uses the intl web origin.
	trialBaseURL string

	// tokenMu guards tokenFlights, this provider's per-account single-flight
	// refresh table. tokenBaseURL, tokenTimeout, tokenNow, and tokenJoinHook
	// are test seams; their zero values use the realm's desktop endpoint, 30
	// seconds, time.Now, and no hook respectively.
	tokenMu       sync.Mutex
	tokenFlights  map[*Account]*tokenRefreshFlight
	tokenBaseURL  string
	tokenTimeout  time.Duration
	tokenNow      func() time.Time
	tokenJoinHook func()

	// token500Mu guards token500Pending, the 5-minute dedup table for the
	// delayed OAuth refresh scheduled after a business-code-less HTTP 500.
	// token500After is a test seam for the 60-second timer; nil uses
	// time.AfterFunc.
	token500Mu      sync.Mutex
	token500Pending map[string]time.Time
	token500After   func(time.Duration, func())

	// catalogMu serializes catalog refreshes for this provider. The state and
	// manual-refresh cooldown are guarded separately so read paths never wait
	// behind an upstream request. catalogStateMu guards both catalogState and
	// liveModelIDs, the raw model-id set from the last successful remote
	// fetch used by the auto intl model alias. catalogDoer, catalogBaseURL,
	// catalogDesktopPath, catalogArchivePath, catalogNow, catalogTimeout, and
	// catalogCooldown are same-package test seams; their zero values use the
	// provider transport, the realm desktop endpoint, the desktop cache path,
	// the accounts-dir catalog archive, time.Now, 10s, and the v1 30s
	// manual-refresh cooldown respectively.
	catalogMu          sync.Mutex
	catalogStateMu     sync.RWMutex
	catalogState       catalogSnapshot
	liveModelIDs       map[string]bool
	catalogLastRefresh time.Time
	catalogDoer        ContextHTTPDoer
	catalogBaseURL     string
	catalogDesktopPath func(realm string) string
	catalogArchivePath func(realm string) string
	catalogNow         func() time.Time
	catalogTimeout     time.Duration
	catalogCooldown    time.Duration

	// creditsDoer, creditsBillingBaseURL, creditsCheckinBaseURL,
	// creditsTimeout, and creditsNow are same-package test seams for the
	// billing sweep. Their zero values use the provider transport, the realm's
	// billing/chat endpoints, 15s, and time.Now respectively.
	creditsDoer           ContextHTTPDoer
	creditsBillingBaseURL string
	creditsCheckinBaseURL string
	creditsTimeout        time.Duration
	creditsNow            func() time.Time

	// creditsMu guards creditFlights, this provider's per-account single-flight
	// table for the credits sweep. Concurrent callers share one upstream fetch
	// and one credential write for the same account. creditJoinHook is a test
	// seam invoked when a caller joins an in-flight refresh.
	creditsMu      sync.Mutex
	creditFlights  map[*Account]*creditRefreshFlight
	creditJoinHook func()

	// creditsRefresh* implement v1's background CreditsRefresher. The refresh
	// timer is independent of the scheduler; creditsRefreshNow and
	// creditsRefreshHook are test seams.
	creditsRefreshInterval time.Duration
	creditsRefreshNow      func() time.Time
	creditsRefreshHook     func(context.Context, *Account) CreditRefreshRow
	creditsRefreshMu       sync.Mutex
	creditsRefreshParked   map[string]time.Time

	// creditsSweepMu prevents a second multi-account panel sweep from piling
	// onto the same accounts. A single-account refresh never takes this lock.
	creditsSweepMu sync.Mutex

	// dailyWebRun is a same-package test seam for the daily web leg. Its zero
	// value calls runDailyChatWeb.
	dailyWebRun func(context.Context, *Account, string) (DailyResult, error)

	// acpLinkValidator overrides the sandbox-link SSRF check in tests. Nil uses
	// validateACPLink.
	acpLinkValidator func(string) error

	// Network diagnostics seams for /accounts/test. Zero values use the chat
	// upstream URL, the system resolver, and a direct TCP dialer respectively.
	networkURL    string
	networkLookup func(context.Context, string) ([]string, error)
	networkDial   func(context.Context, string, string) (net.Conn, error)

	// Task 8 seams. tasksDoer/tasks*BaseURL/tasksTimeout/tasksNow/tasksSleep
	// isolate the checkin, daily, growth, and fun paths from the shared chat and
	// billing clients; tests point them at one httptest server. tasksGap,
	// tasksBackoff, tasksBackoffMax, tasksBudget, tasksTurnWait, and
	// tasksPollInterval default to v1's anti-risk pacing and web retry budgets.
	tasksDoer            ContextHTTPDoer
	tasksChatBaseURL     string
	tasksBillingBaseURL  string
	tasksWebBaseURL      string
	tasksCampaignBaseURL string
	tasksOpenBaseURL     string
	tasksTimeout         time.Duration
	tasksNow             func() time.Time
	tasksSleep           func(time.Duration)
	tasksSleepContext    func(context.Context, time.Duration) error
	tasksRandFloat       func() float64
	tasksRandInt         func(int) int
	tasksGap             time.Duration
	tasksBackoff         time.Duration
	tasksBackoffMax      time.Duration
	tasksBudget          time.Duration
	tasksTurnWait        time.Duration
	tasksPollInterval    time.Duration

	// Admin surface state. healthCache is a five-second /health cache; every
	// mutating route invalidates it. desktopDirs is a test seam for desktop
	// credential discovery; nil uses the platform defaults.
	healthMu     sync.Mutex
	healthCache  wbHealthCacheEntry
	desktopDirs  []string
	activityPath string

	// Scheduler state. jobs are built lazily on the intl provider; CN exposes
	// none so the core cannot schedule the same realm twice. schedulerEnabled
	// is a pointer so an unset provider defaults to enabled.
	jobsOnce         sync.Once
	jobs             []*scheduledJob
	jobsNow          func() time.Time
	hourJitter       checkinpacing.JitterCache
	schedulerMu      sync.Mutex
	schedulerEnabled *bool
	schedulerLastRun time.Time

	// schedulerRunMu serializes manual full-sweep triggers. Per-job state is
	// still idempotent, but v1 refuses overlapping panel triggers outright.
	schedulerRunMu sync.Mutex

	// Media and probe seams. Their zero values use the provider transport and
	// task chat base URL; tests point them at one fake server.
	mediaDoer    ContextHTTPDoer
	mediaBaseURL string
	mediaTimeout time.Duration
	mediaNow     func() time.Time
	mediaLookup  func(context.Context, string) ([]string, error)
	probeDoer    ContextHTTPDoer
	probeBaseURL string
	probeTimeout time.Duration
	probeNow     func() time.Time
}

// New returns the WorkBuddy provider for realm. The shared settings file is
// supplied by the caller, matching the Raccoon/CodeArts composition pattern;
// the accounts directory is the directory containing that settings file.
func New(realm string, store *config.Store) (*Provider, error) {
	normalized, ok := normalizeRealm(realm)
	if !ok {
		return nil, fmt.Errorf("workbuddy: invalid realm %q", realm)
	}
	if store == nil || strings.TrimSpace(store.Path) == "" {
		return nil, errors.New("workbuddy: config store is required")
	}
	accountsDir := filepath.Dir(store.Path)
	if strings.TrimSpace(accountsDir) == "" {
		return nil, errors.New("workbuddy: accounts directory is empty")
	}

	provider := &Provider{
		realm:             normalized,
		store:             store,
		accountsDir:       accountsDir,
		cfg:               LoadConfig(store, normalized),
		transport:         transport.NewClient(transport.ClientOptions{RefuseRedirects: true, UTLS: true}),
		tasksGap:          tasksGapDefault,
		tasksBackoff:      tasksBackoffDefault,
		tasksBackoffMax:   tasksBackoffMax,
		tasksBudget:       tasksBudgetDefault,
		tasksTurnWait:     tasksTurnWait,
		tasksPollInterval: tasksPollDefault,
	}
	provider.admission = NewAdmission(provider.cfg.MaxConcurrent)
	provider.NewPool()
	if provider.poolErr != nil {
		return nil, provider.poolErr
	}
	return provider, nil
}

// ID returns the stable provider instance identifier.
func (p *Provider) ID() string {
	if p == nil {
		return ProviderID
	}
	if p.realm == realmCN {
		return ProviderIDCN
	}
	return ProviderIDIntl
}

// Realm returns the unique realm this instance serves.
func (p *Provider) Realm() string {
	if p == nil {
		return ""
	}
	return p.realm
}

// Config returns the current WorkBuddy configuration snapshot.
func (p *Provider) Config() Config {
	if p == nil {
		return Config{}
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	cfg := p.cfg
	cfg.AutoSwitchProducts = append([]string(nil), cfg.AutoSwitchProducts...)
	return cfg
}

// AccountsDir returns the provider-owned accounts directory (the directory of
// the shared settings file).
func (p *Provider) AccountsDir() string {
	if p == nil {
		return ""
	}
	return p.accountsDir
}

// EndpointFor returns this realm's chat base URL for product.
func (p *Provider) EndpointFor(product string) string {
	if p == nil {
		return ""
	}
	return endpointFor(p.realm, product)
}

// DomainFor returns this realm's X-Domain fallback for product.
func (p *Provider) DomainFor(product string) string {
	if p == nil {
		return ""
	}
	return domainFor(p.realm, product)
}

// DesktopUA returns the desktop User-Agent for this realm, including any
// settings-provided version overrides.
func (p *Provider) DesktopUA() string {
	if p == nil {
		return ""
	}
	return desktopUAWithVersions(p.realm, p.Config().IdentityVersions)
}

// DesktopVersion returns the desktop X-IDE-Version for this realm, including
// any settings-provided version override.
func (p *Provider) DesktopVersion() string {
	if p == nil {
		return ""
	}
	return desktopVersionWithVersions(p.realm, p.Config().IdentityVersions)
}

// IdentityHeaders builds this realm's identity headers, applying the
// provider's stored version overrides and private-data preference.
func (p *Provider) IdentityHeaders(options IdentityOptions) http.Header {
	if p == nil {
		return http.Header{}
	}
	cfg := p.Config()
	options.Realm = p.realm
	options.Versions = cfg.IdentityVersions
	options.DesktopCompat = options.DesktopCompat || cfg.DesktopChatCompat
	if strings.TrimSpace(options.PrivateData) == "" {
		options.PrivateData = cfg.PrivateData
	}
	return buildIdentityHeaders(options)
}
