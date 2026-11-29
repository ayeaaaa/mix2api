package codearts

import (
	"context"
	"strings"

	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

var _ providers.NotificationAccountProvider = (*Provider)(nil)

// NotificationAccounts returns a side-effect-free snapshot of this station's
// live pool. It maps the already-sanitized public AccountView rows, so it never
// touches upstream statistics, token refresh, check-in, or account state.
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

	views := pool.List()
	realm := p.Realm()
	out := make([]providers.NotificationAccount, 0, len(views))
	for _, view := range views {
		uid := strings.TrimSpace(view.UID)
		if uid == "" {
			continue
		}
		row := providers.NotificationAccount{
			UID:               uid,
			Nickname:          strings.TrimSpace(view.Nickname),
			Realm:             realm,
			Disabled:          view.Disabled,
			ManualDisabled:    view.ManualDisabled,
			Cooling:           view.Cooling,
			ConsecutiveErrors: view.ErrCount,
			LastError:         view.LastError,
			Reason:            view.Reason,
		}
		if view.Credits != nil {
			row.CreditsRemain = view.Credits.Remain
			row.CreditsTotal = view.Credits.Amount
		}
		out = append(out, row)
	}
	return out, nil
}
