package workbuddy

import "time"

// nextCSTReset returns the next 04:00 China Standard Time reset, matching
// upstream's daily balance protection. A hit at 03:59 still parks for at least
// one minute so the account cannot immediately hammer the exhausted balance.
func nextCSTReset(now time.Time) time.Time {
	cst := time.FixedZone("CST", 8*3600)
	local := now.In(cst)
	reset := time.Date(local.Year(), local.Month(), local.Day(), 4, 0, 0, 0, cst)
	if !reset.After(local) {
		reset = reset.Add(24 * time.Hour)
	}
	if minimum := local.Add(61 * time.Second); reset.Before(minimum) {
		reset = minimum
	}
	return reset
}

// NoteBalanceExhausted handles upstream 429/14018 (and 402) balance
// protection. Paid models on the account stay parked until the next 04:00 CST
// reset; 0.00x free models remain serviceable. If a free model itself reports
// 14018, only that model is cooled until the reset.
func (p *Pool) NoteBalanceExhausted(a *Account, model, message string) error {
	if a == nil {
		return nil
	}
	if p == nil {
		return nil
	}
	now := p.nowTime()
	until := nextCSTReset(now)
	a.mu.Lock()
	redacted := truncateText(redactAccountText(message, accountSecretValuesLocked(a)), tokenErrorLimit)
	a.State.LastError = redacted
	a.State.LastErrorAt = now
	if model != "" && a.modelIsFreeLocked(model) {
		a.setModelCooldownLocked(model, until, now)
	} else if until.After(a.balanceUntil) {
		a.balanceUntil = until
	}
	a.mu.Unlock()
	return nil
}
