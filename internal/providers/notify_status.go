package providers

import "context"

// NotificationAccount is the provider-neutral account snapshot used by the
// notification monitor. It deliberately carries no access token, refresh
// token, cookie, API key, proxy URL, or credential file path; LastError and
// Reason are already redacted by the provider.
type NotificationAccount struct {
	UID      string
	Nickname string
	Realm    string
	Domain   string

	// Disabled is the effective dispatch disable state. ManualDisabled marks
	// the subset an operator disabled, so the monitor can ignore manual
	// actions while still reporting automatic failures and restrictions.
	Disabled       bool
	ManualDisabled bool
	Cooling        bool

	TokenExpired    bool
	HasRefreshToken bool

	ConsecutiveErrors int
	LastError         string
	Reason            string

	// CreditsRemain/CreditsTotal use the provider's own credit unit ratio
	// (WorkBuddy remain/size, CodeArts remain/amount). Zero values mean the
	// provider has no known credit snapshot.
	CreditsRemain float64
	CreditsTotal  float64
}

// NotificationAccountProvider is implemented by providers that expose their
// live account pool to the notification monitor. Implementations must be
// side-effect-free: no upstream calls, no credit refresh, no auto-claim, and
// no mutation of account or pool state. Providers without it contribute no
// account events.
type NotificationAccountProvider interface {
	NotificationAccounts(ctx context.Context) ([]NotificationAccount, error)
}
