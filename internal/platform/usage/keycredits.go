package usage

import (
	"context"
	"time"
)

const keyCreditsCacheTTL = 15 * time.Second

// KeyCredits returns the cumulative credits recorded for one API key. It is
// the guard behind a key's optional credit_limit: the ledger's credit field is
// the amount the upstream charged for each request, including failed requests
// that still consumed quota. A short cache keeps the per-request guard cheap;
// a read failure is returned so the caller can fail open.
func (s *Service) KeyCredits(ctx context.Context, keyID string) (float64, error) {
	if s == nil || s.Store == nil || keyID == "" {
		return 0, nil
	}
	now := s.now()
	s.keyCreditsMu.Lock()
	if s.keyCredits != nil && now.Sub(s.keyCreditsAt) < keyCreditsCacheTTL {
		value := s.keyCredits[keyID]
		s.keyCreditsMu.Unlock()
		return value, nil
	}
	s.keyCreditsMu.Unlock()

	totals := make(map[string]float64)
	_, err := s.scanAll(ctx, func(row Row) error {
		key := RowKey(row)
		if key == "" {
			return nil
		}
		if credit, ok := numericValue(row["credit"]); ok && credit != 0 {
			totals[key] += credit
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	s.keyCreditsMu.Lock()
	s.keyCreditsAt = now
	s.keyCredits = totals
	value := totals[keyID]
	s.keyCreditsMu.Unlock()
	return value, nil
}
