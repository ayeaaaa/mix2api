package workbuddy

import (
	"context"
	"strings"

	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

var _ providers.NotificationAccountProvider = (*Provider)(nil)

// NotificationAccounts returns a side-effect-free snapshot of this realm's
// live pool. It reads the in-memory account state and the last stored credits
// document only; it never calls Overview, refreshes credits, claims rewards, or
// writes account state. Token and proxy values are never projected, and error
// text is redacted before it leaves the provider.
func (p *Provider) NotificationAccounts(ctx context.Context) ([]providers.NotificationAccount, error) {
	if p == nil {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	pool := p.Pool()
	if pool == nil {
		return nil, nil
	}

	now := pool.nowTime()
	accounts := pool.Accounts()
	out := make([]providers.NotificationAccount, 0, len(accounts))
	for _, account := range accounts {
		if account == nil {
			continue
		}

		account.expireTransientError(now)
		account.mu.RLock()
		if account.removed {
			account.mu.RUnlock()
			continue
		}
		auth := account.Auth
		state := account.State
		tokenExpired := account.tokenExpired
		var credits *CreditSnapshot
		if account.Credits != nil {
			copied := *account.Credits
			credits = &copied
		}
		secretValues := accountSecretValuesLocked(account)
		account.mu.RUnlock()

		uid := strings.TrimSpace(auth.UID)
		if uid == "" {
			uid = strings.TrimSpace(state.UID)
		}
		if uid == "" {
			continue
		}
		nickname := truncateText(strings.TrimSpace(auth.Nickname), 120)
		if nickname == "" {
			nickname = shortUID(uid)
		}
		realm := strings.TrimSpace(auth.Realm)
		if realm == "" {
			realm = p.realm
		}
		disabled := state.Disabled

		row := providers.NotificationAccount{
			UID:               uid,
			Nickname:          nickname,
			Realm:             realm,
			Domain:            strings.TrimSpace(auth.Domain),
			Disabled:          disabled,
			ManualDisabled:    state.ManualDisabled,
			Cooling:           !disabled && state.CoolUntil.After(now),
			TokenExpired:      tokenExpired,
			HasRefreshToken:   strings.TrimSpace(auth.RefreshToken) != "",
			ConsecutiveErrors: state.ErrCount,
			LastError:         truncateText(redactAccountText(state.LastError, secretValues), tokenErrorLimit),
			Reason:            truncateText(redactAccountText(state.Reason, secretValues), tokenErrorLimit),
		}
		if credits != nil {
			row.CreditsRemain = credits.Remain
			row.CreditsTotal = credits.Size
		}
		out = append(out, row)
	}
	return out, nil
}
