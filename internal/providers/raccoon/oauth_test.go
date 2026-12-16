package raccoon

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/api"
	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
)

// raccoonAuthFake serves the auth endpoints used by paste import, IAM confirm,
// session-cap refresh, and trusted-device binding. It never reaches the network.
type raccoonAuthFake struct {
	mu sync.Mutex

	now time.Time

	loginCalls      int
	refreshCalls    int
	userInfoCalls   int
	iamCalls        int
	deviceBindCalls int

	loginUID    string
	loginCode   string
	refreshUID  string
	refreshAt   time.Time
	refreshCode int
	sessionCap  bool

	userInfoUID  string
	userInfoName string

	iamRequired  bool
	iamConfirmed bool

	deviceAlreadyBound bool
	deviceStatus       int
	deviceID           string
}

func (f *raccoonAuthFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == LoginPath:
		f.serveLogin(w, r)
	case r.Method == http.MethodPost && r.URL.Path == RefreshPath:
		f.serveRefresh(w, r)
	case r.Method == http.MethodGet && r.URL.Path == UserInfoPath:
		f.serveUserInfo(w, r)
	case r.Method == http.MethodPost && r.URL.Path == IAMConfirmPath:
		f.serveIAMConfirm(w, r)
	case r.Method == http.MethodPost && r.URL.Path == DeviceBindPath:
		f.serveDeviceBind(w, r)
	default:
		writeCatalogJSON(w, http.StatusNotFound, map[string]any{"message": "not found"})
	}
}

func (f *raccoonAuthFake) serveLogin(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	f.loginCalls++
	code, _ := body["authorization_code"].(string)
	uid := f.loginUID
	expected := f.loginCode
	now := f.now
	f.mu.Unlock()
	if expected != "" && code != expected {
		writeCatalogJSON(w, http.StatusBadRequest, map[string]any{"message": "invalid authorization code"})
		return
	}
	if uid == "" {
		uid = "10086"
	}
	writeCatalogJSON(w, http.StatusOK, map[string]any{
		"code": 0,
		"data": map[string]any{
			"access_token":    makeUnsignedJWTNoT(uid, now.Add(2*time.Hour)),
			"refresh_token":   "refresh-" + uid,
			"token_type":      "Bearer",
			"office_org_name": "Login " + uid,
		},
	})
}

func (f *raccoonAuthFake) serveRefresh(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	refresh, _ := body["refresh_token"].(string)

	f.mu.Lock()
	f.refreshCalls++
	status := f.refreshCode
	uid := f.refreshUID
	expiry := f.refreshAt
	if f.sessionCap {
		expiry = f.now.Add(120 * time.Second)
	}
	if expiry.IsZero() {
		expiry = f.now.Add(2 * time.Hour)
	}
	f.mu.Unlock()
	if status != 0 {
		writeCatalogJSON(w, status, map[string]any{"message": "refresh rejected"})
		return
	}
	if uid == "" {
		uid = strings.TrimPrefix(refresh, "refresh-")
		if uid == refresh {
			uid = strings.TrimPrefix(refresh, "rotated-")
		}
	}
	if uid == "" || uid == refresh {
		writeCatalogJSON(w, http.StatusUnauthorized, map[string]any{"message": "invalid refresh token"})
		return
	}
	token := makeUnsignedJWTNoT(uid, expiry)
	writeCatalogJSON(w, http.StatusOK, map[string]any{
		"code": 0,
		"data": map[string]any{
			"access_token":  token,
			"refresh_token": "rotated-" + uid,
			"token_type":    "Bearer",
			"expires_at":    expiry.Unix(),
		},
	})
}

func (f *raccoonAuthFake) serveUserInfo(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	f.userInfoCalls++
	required := f.iamRequired && !f.iamConfirmed
	uid := f.userInfoUID
	name := f.userInfoName
	f.mu.Unlock()
	if required {
		writeCatalogJSON(w, http.StatusBadRequest, map[string]any{
			"code": 200901, "message": "iam_confirm required",
		})
		return
	}
	writeCatalogJSON(w, http.StatusOK, map[string]any{
		"code": 0,
		"data": map[string]any{
			"id":   uid,
			"name": name,
			"trusted_device": map[string]any{
				"device_bind_state": "unbound",
			},
		},
	})
}

func (f *raccoonAuthFake) serveIAMConfirm(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	f.iamCalls++
	f.iamConfirmed = true
	f.mu.Unlock()
	writeCatalogJSON(w, http.StatusOK, map[string]any{
		"code": 0, "data": map[string]any{"confirmed": true},
	})
}

func (f *raccoonAuthFake) serveDeviceBind(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	f.deviceBindCalls++
	already := f.deviceAlreadyBound
	status := f.deviceStatus
	deviceID := f.deviceID
	f.mu.Unlock()
	if status != 0 {
		writeCatalogJSON(w, status, map[string]any{"message": "device bind rejected"})
		return
	}
	if already {
		writeCatalogJSON(w, http.StatusBadRequest, map[string]any{
			"code": 100002, "message": "device already bound mismatch",
		})
		return
	}
	if deviceID == "" {
		deviceID, _ = body["client_device_id"].(string)
	}
	writeCatalogJSON(w, http.StatusOK, map[string]any{
		"code": 0, "data": map[string]any{"device_id": deviceID, "bound": true},
	})
}

type raccoonAuthFixture struct {
	p      *Provider
	store  *config.Store
	dir    string
	fake   *raccoonAuthFake
	server *httptest.Server
	mux    *http.ServeMux
	now    time.Time
}

func newRaccoonAuthFixture(t *testing.T) *raccoonAuthFixture {
	t.Helper()
	now := time.Unix(1800000000, 0).UTC()
	fake := &raccoonAuthFake{now: now}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	t.Setenv("WB_RACCOON_BASE_URL", server.URL)

	dir := t.TempDir()
	store := config.New(filepath.Join(dir, "settings.json"))
	provider, err := New(store)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	provider.SetNow(func() time.Time { return now })
	provider.SetListenerPort(54321)
	mux := http.NewServeMux()
	api.RegisterProviderRoutes(mux, provider)
	return &raccoonAuthFixture{
		p: provider, store: store, dir: dir, fake: fake, server: server, mux: mux, now: now,
	}
}

func (f *raccoonAuthFixture) do(method, path string, payload any) *httptest.ResponseRecorder {
	var reader io.Reader
	switch value := payload.(type) {
	case nil:
	case string:
		reader = strings.NewReader(value)
	default:
		data, err := json.Marshal(value)
		if err != nil {
			panic(err)
		}
		reader = strings.NewReader(string(data))
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	return rec
}

func (f *raccoonAuthFixture) importValue(t *testing.T, value any) map[string]any {
	t.Helper()
	rec := f.do(http.MethodPost, "/raccoon/accounts/import", value)
	if rec.Code != http.StatusOK {
		t.Fatalf("import status=%d body=%s", rec.Code, rec.Body)
	}
	return decodeRouteJSON(t, rec)
}

func TestRaccoonPasteImportShapes(t *testing.T) {
	t.Run("full JSON", func(t *testing.T) {
		f := newRaccoonAuthFixture(t)
		token := makeUnsignedJWTNoT("20001", f.now.Add(2*time.Hour))
		full := `{"uid":"20001","access_token":"` + token + `","refresh_token":"refresh-20001","office_org_name":"Full JSON"}`
		body := f.importValue(t, map[string]any{"input": full})
		if body["ok"] != true || body["enabled"] != true || body["uid"] != "20001" {
			t.Fatalf("full JSON import = %#v", body)
		}
		if f.p.pool.Get("20001") == nil {
			t.Fatal("full JSON account was not saved")
		}
	})

	t.Run("full JSON with string code field", func(t *testing.T) {
		f := newRaccoonAuthFixture(t)
		token := makeUnsignedJWTNoT("20002", f.now.Add(2*time.Hour))
		body := f.importValue(t, map[string]any{
			"uid": "20002", "access_token": token,
			"refresh_token": "refresh-20002", "code": "0",
		})
		if body["uid"] != "20002" {
			t.Fatalf("auth JSON with code import = %#v", body)
		}
		account := f.p.pool.Get("20002")
		if account == nil {
			t.Fatal("auth JSON with code was not saved")
		}
		if account.Auth.AccessToken != token {
			t.Fatalf("code field was mistaken for a token: %q", account.Auth.AccessToken)
		}
	})

	t.Run("callback URL", func(t *testing.T) {
		f := newRaccoonAuthFixture(t)
		f.fake.loginUID = "10086"
		f.fake.loginCode = "ac_cb1"
		body := f.importValue(t, map[string]any{
			"input": "office-raccoon://auth/callback?code=ac_cb1&state=s1",
		})
		if body["uid"] != "10086" || body["enabled"] != true {
			t.Fatalf("callback import = %#v", body)
		}
		if f.p.pool.Get("10086") == nil {
			t.Fatal("callback account was not saved")
		}
	})

	t.Run("bare ac code", func(t *testing.T) {
		f := newRaccoonAuthFixture(t)
		f.fake.loginUID = "10087"
		f.fake.loginCode = "ac_bare"
		body := f.importValue(t, map[string]any{"input": "ac_bare"})
		if body["uid"] != "10087" || body["enabled"] != true {
			t.Fatalf("bare ac import = %#v", body)
		}
	})

	t.Run("bare JWT", func(t *testing.T) {
		f := newRaccoonAuthFixture(t)
		token := makeUnsignedJWTNoT("30003", f.now.Add(2*time.Hour))
		body := f.importValue(t, map[string]any{"input": "Bearer " + token})
		if body["uid"] != "30003" || body["enabled"] != true {
			t.Fatalf("bare JWT import = %#v", body)
		}
		if strings.Contains(f.do(http.MethodPost, "/raccoon/accounts/import", map[string]any{"input": token}).Body.String(), token) {
			t.Fatal("import response leaked the access token")
		}
	})

	t.Run("dirty RT equals access token", func(t *testing.T) {
		f := newRaccoonAuthFixture(t)
		token := makeUnsignedJWTNoT("30004", f.now.Add(2*time.Hour))
		body := f.importValue(t, map[string]any{
			"uid": "30004", "access_token": token, "refresh_token": token,
		})
		if body["uid"] != "30004" {
			t.Fatalf("dirty RT import = %#v", body)
		}
		account := f.p.pool.Get("30004")
		if account == nil {
			t.Fatal("dirty RT account was not saved")
		}
		if account.Auth.RefreshToken != "" {
			t.Fatalf("dirty RT==AT was not cleared: %q", account.Auth.RefreshToken)
		}
	})

	t.Run("refresh token only", func(t *testing.T) {
		f := newRaccoonAuthFixture(t)
		f.fake.refreshUID = "77777"
		body := f.importValue(t, map[string]any{"refresh_token": "refresh-77777"})
		if body["uid"] != "77777" || body["enabled"] != true {
			t.Fatalf("refresh-only import = %#v", body)
		}
		account := f.p.pool.Get("77777")
		if account == nil {
			t.Fatal("refresh-only account was not saved")
		}
		if account.Auth.RefreshToken == "" {
			t.Fatal("refresh-only import did not persist a rotated refresh token")
		}
	})
}

func TestRaccoonAuthIAMConfirmOnPaste(t *testing.T) {
	f := newRaccoonAuthFixture(t)
	f.fake.iamRequired = true
	f.fake.userInfoUID = "30009"
	f.fake.userInfoName = "IAM 账号"
	token := makeUnsignedJWT(t, map[string]any{
		"sub": "pu-temp-user",
		"iss": "https://sso.sensetime.com/iam",
		"exp": f.now.Add(2 * time.Hour).Unix(),
	})

	body := f.importValue(t, map[string]any{"input": token})
	if body["uid"] != "30009" {
		t.Fatalf("IAM import uid = %v, want 30009", body["uid"])
	}
	if !f.fake.iamConfirmed || f.fake.iamCalls != 1 {
		t.Fatalf("iam confirm calls = %d confirmed=%v", f.fake.iamCalls, f.fake.iamConfirmed)
	}
	if account := f.p.pool.Get("30009"); account == nil {
		t.Fatal("IAM account was not saved under the numeric uid")
	}
	blob, _ := json.Marshal(body)
	if strings.Contains(string(blob), token) {
		t.Fatalf("IAM import response leaked the token: %s", blob)
	}
}

func TestRaccoonDeviceBind(t *testing.T) {
	f := newRaccoonAuthFixture(t)
	token := makeUnsignedJWTNoT("10086", f.now.Add(2*time.Hour))
	f.importValue(t, map[string]any{
		"uid": "10086", "access_token": token, "refresh_token": "refresh-10086",
	})

	first := f.do(http.MethodPost, "/raccoon/accounts/bind-device", map[string]any{"uid": "10086"})
	if first.Code != http.StatusOK {
		t.Fatalf("bind status=%d body=%s", first.Code, first.Body)
	}
	if body := decodeRouteJSON(t, first); body["ok"] != true || body["device_bound"] != "bound" {
		t.Fatalf("bind = %#v", body)
	}

	f.fake.mu.Lock()
	f.fake.deviceAlreadyBound = true
	f.fake.mu.Unlock()
	already := f.do(http.MethodPost, "/raccoon/accounts/bind-device", map[string]any{"uid": "10086"})
	if already.Code != http.StatusOK {
		t.Fatalf("100002 bind status=%d body=%s", already.Code, already.Body)
	}
	body := decodeRouteJSON(t, already)
	if body["ok"] != true || body["device_bound"] != "bound" {
		t.Fatalf("100002 bind = %#v", body)
	}
	if strings.Contains(already.Body.String(), "100002") {
		t.Fatalf("100002 was surfaced as an error: %s", already.Body)
	}

	path, err := AuthPath(f.dir, "10086")
	if err != nil {
		t.Fatal(err)
	}
	saved, err := LoadAuth(path)
	if err != nil {
		t.Fatal(err)
	}
	if saved.DeviceBound != "bound" || saved.ClientDeviceID == "" {
		t.Fatalf("device binding was not persisted: %#v", saved)
	}
}

func TestRaccoonSessionCapAndRelogin(t *testing.T) {
	t.Run("30-day session cap is terminal", func(t *testing.T) {
		f := newRaccoonAuthFixture(t)
		token := makeUnsignedJWTNoT("88888", f.now.Add(60*time.Second))
		f.importValue(t, map[string]any{
			"uid": "88888", "access_token": token, "refresh_token": "refresh-88888",
		})
		f.fake.mu.Lock()
		f.fake.sessionCap = true
		f.fake.refreshUID = "88888"
		f.fake.mu.Unlock()

		result, err := f.p.keepalive(nil)
		if err != nil {
			t.Fatalf("keepalive: %v", err)
		}
		if len(result["errors"].([]string)) == 0 {
			t.Fatal("session cap was not reported by keepalive")
		}
		account := f.p.pool.Get("88888")
		if account == nil {
			t.Fatal("account missing")
		}
		view := account.View()
		if !view.SessionCapped || !view.NeedsRelogin {
			t.Fatalf("view did not expose session cap: %#v", view)
		}
		if strings.Contains(view.Reason, "88888") || strings.Contains(view.Reason, token) {
			t.Fatalf("session-cap reason leaked a credential: %q", view.Reason)
		}

		// A healthy re-import clears the marker.
		long := makeUnsignedJWTNoT("88888", f.now.Add(2*time.Hour))
		f.importValue(t, map[string]any{
			"uid": "88888", "access_token": long, "refresh_token": "refresh-fresh",
		})
		if f.p.pool.Get("88888").View().SessionCapped {
			t.Fatal("healthy re-import did not clear session_capped")
		}
	})

	t.Run("401 refresh needs relogin", func(t *testing.T) {
		f := newRaccoonAuthFixture(t)
		token := makeUnsignedJWTNoT("99999", f.now.Add(60*time.Second))
		f.importValue(t, map[string]any{
			"uid": "99999", "access_token": token, "refresh_token": "refresh-99999",
		})
		f.fake.mu.Lock()
		f.fake.refreshCode = http.StatusUnauthorized
		f.fake.mu.Unlock()

		result, err := f.p.keepalive(nil)
		if err != nil {
			t.Fatalf("keepalive: %v", err)
		}
		blob, _ := json.Marshal(result)
		if strings.Contains(string(blob), token) || strings.Contains(string(blob), "refresh-99999") {
			t.Fatalf("keepalive leaked a token: %s", blob)
		}
		view := f.p.pool.Get("99999").View()
		if !view.NeedsRelogin {
			t.Fatalf("401 refresh did not need relogin: %#v", view)
		}
	})
}

func TestRaccoonAuthImportRejectsEmpty(t *testing.T) {
	f := newRaccoonAuthFixture(t)
	rec := f.do(http.MethodPost, "/raccoon/accounts/import", map[string]any{"input": "   "})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty import status=%d body=%s", rec.Code, rec.Body)
	}
	body := routeErrorBody(t, decodeRouteJSON(t, rec))
	if !strings.Contains(strings.ToLower(routeText(body["message"])), "access_token") {
		t.Fatalf("empty import message = %v", body["message"])
	}
}

func TestRaccoonAuthImportPersistsFile(t *testing.T) {
	f := newRaccoonAuthFixture(t)
	token := makeUnsignedJWTNoT("40004", f.now.Add(2*time.Hour))
	f.importValue(t, map[string]any{"input": token})
	path, err := AuthPath(f.dir, "40004")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("auth file missing: %v", err)
	}
}
