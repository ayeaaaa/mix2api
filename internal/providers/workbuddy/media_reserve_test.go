package workbuddy

import (
	"strings"
	"sync"
	"testing"
)

func mediaBudgetTestAccount(remain *float64, reserve int, limit int, used *float64, free ...string) *Account {
	account := &Account{
		ReserveCredits:    reserve,
		DailyCreditLimit:  limit,
		DailyCreditsToday: used,
	}
	if remain != nil {
		account.Credits = &CreditSnapshot{Remain: *remain}
	}
	if len(free) > 0 {
		account.FreeModels = map[string]bool{}
		for _, model := range free {
			account.FreeModels[model] = true
		}
	}
	return account
}

func mediaBudgetTestFloat(value float64) *float64 {
	return &value
}

func TestMediaBudgetReserveFloorRejectsCostCrossingReserve(t *testing.T) {
	account := mediaBudgetTestAccount(mediaBudgetTestFloat(150), 100, 0, nil)
	ok, reason := (&Provider{}).mediaBudgetOK(account, "kling-video", 128)
	if ok {
		t.Fatalf("cost crossing reserve floor allowed: %q", reason)
	}
	if !strings.Contains(reason, "保留线") {
		t.Fatalf("reason = %q, want reserve floor reason", reason)
	}
}

func TestMediaBudgetReserveFloorAllowsLandingOnOrAboveReserve(t *testing.T) {
	account := mediaBudgetTestAccount(mediaBudgetTestFloat(150), 100, 0, nil)
	for _, cost := range []float64{50, 49} {
		ok, reason := (&Provider{}).mediaBudgetOK(account, "kling-video", cost)
		if !ok {
			t.Fatalf("cost %g rejected: %q", cost, reason)
		}
	}
}

func TestMediaBudgetReserveZeroKeepsBalanceBehavior(t *testing.T) {
	account := mediaBudgetTestAccount(mediaBudgetTestFloat(100), 0, 0, nil)
	if ok, reason := (&Provider{}).mediaBudgetOK(account, "kling-video", 100); !ok {
		t.Fatalf("cost equal to balance rejected: %q", reason)
	}
	if ok, _ := (&Provider{}).mediaBudgetOK(account, "kling-video", 100.01); ok {
		t.Fatal("cost above balance allowed")
	}
}

func TestMediaBudgetFreeModelExemptFromReserveFloor(t *testing.T) {
	account := mediaBudgetTestAccount(mediaBudgetTestFloat(150), 100, 0, nil, "kling-video-free")
	if ok, reason := (&Provider{}).mediaBudgetOK(account, "kling-video-free", 128); !ok {
		t.Fatalf("free model rejected by reserve floor: %q", reason)
	}
	if ok, _ := (&Provider{}).mediaBudgetOK(account, "kling-video", 128); ok {
		t.Fatal("paid model on same account allowed to cross reserve floor")
	}
}

func TestMediaBudgetUnknownBalanceNotBlockedByReserve(t *testing.T) {
	account := mediaBudgetTestAccount(nil, 100, 0, nil)
	if ok, reason := (&Provider{}).mediaBudgetOK(account, "kling-video", 128); !ok {
		t.Fatalf("unknown balance rejected: %q", reason)
	}
}

func TestMediaBudgetDailyLimitStillCheckedAfterReserve(t *testing.T) {
	account := mediaBudgetTestAccount(mediaBudgetTestFloat(150), 100, 40, mediaBudgetTestFloat(0))
	ok, reason := (&Provider{}).mediaBudgetOK(account, "kling-video", 50)
	if ok {
		t.Fatal("daily credit limit not enforced after reserve check passed")
	}
	if !strings.Contains(reason, "今日额度") {
		t.Fatalf("reason = %q, want daily limit reason", reason)
	}

	account = mediaBudgetTestAccount(mediaBudgetTestFloat(1000), 0, 100, mediaBudgetTestFloat(98))
	ok, reason = (&Provider{}).mediaBudgetOK(account, "kling-video", 6)
	if ok || !strings.Contains(reason, "今日额度") {
		t.Fatalf("daily limit result = %v reason=%q", ok, reason)
	}
}

func TestMediaBudgetConcurrentConsumeIsRaceFree(t *testing.T) {
	account := mediaBudgetTestAccount(mediaBudgetTestFloat(10000), 100, 5000, mediaBudgetTestFloat(1))
	provider := &Provider{}
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 1000; i++ {
			account.ConsumeCredit(0.5)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 1000; i++ {
			_, _ = provider.mediaBudgetOK(account, "kling-video", 10)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 1000; i++ {
			account.mu.Lock()
			value := float64(i % 100)
			account.DailyCreditsToday = &value
			account.DailyCreditLimit = 5000
			account.ReserveCredits = 100
			account.mu.Unlock()
		}
	}()
	wg.Wait()
}
