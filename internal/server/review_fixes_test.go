package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	authkit "github.com/x0c/shell-gate/internal/auth"
	"github.com/x0c/shell-gate/internal/server/store"
)

func TestHandleDebugLogRejectsNullPayload(t *testing.T) {
	s := newTestServer(t)
	s.cfg.DebugLogs = true
	token, err := s.mintSessionWithFactors(&authkit.Identity{UserID: "u1", Email: "operator@example.com"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	req := withSession(httptest.NewRequest(http.MethodPost, "/__shellgate/debug-log", strings.NewReader("null")), token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.handleDebugLog(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for JSON null debug payload, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestNetmonProbeNon2xxMarksUnhealthyAndPopulatesLastAgeMs(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "proxy auth required", http.StatusProxyAuthRequired)
	}))
	defer upstream.Close()

	u, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	mon := newNetMonitor(u, 15*time.Second, "probe@example.com")
	if got := mon.upstreamSnapshot().Probe.LastAgeMs; got != -1 {
		t.Fatalf("expected LastAgeMs=-1 before first probe, got %d", got)
	}
	for i := 0; i < 3; i++ {
		mon.probeOnce(context.Background())
	}
	healthy, streak, lastErr := mon.healthSummary()
	if healthy || streak != 3 || !strings.Contains(lastErr, "407") {
		t.Fatalf("expected unhealthy after 3x 407 probes: healthy=%v streak=%d lastErr=%q", healthy, streak, lastErr)
	}
	snap := mon.upstreamSnapshot()
	if snap.Probe.FailCount != 3 || snap.Probe.OKCount != 0 || snap.Probe.LastStatus != http.StatusProxyAuthRequired {
		t.Fatalf("unexpected probe snapshot: %+v", snap.Probe)
	}
	if snap.Probe.LastAgeMs < 0 {
		t.Fatalf("expected non-negative LastAgeMs after probe, got %d", snap.Probe.LastAgeMs)
	}
}

func TestInsertBeforeBodyCloseHandlesMultibyteUnicode(t *testing.T) {
	// U+0130 ('İ', 2 UTF-8 bytes) expands to 3 bytes under bytes.ToLower.
	html := []byte("<html><body><p>İstanbul</p></BODY></html>")
	got := string(insertBeforeBodyClose(html, []byte(enhanceScriptTag)))
	want := "<html><body><p>İstanbul</p>" + enhanceScriptTag + "</BODY></html>"
	if got != want {
		t.Fatalf("unexpected HTML after injection:\ngot:  %q\nwant: %q", got, want)
	}
}

func TestGetLogoutBlocksCrossSiteCSRF(t *testing.T) {
	s := newTestServer(t)

	cross := httptest.NewRequest(http.MethodGet, "/logout", nil)
	cross.Header.Set("Sec-Fetch-Site", "cross-site")
	crossRec := httptest.NewRecorder()
	s.handleLogout(crossRec, cross)
	if crossRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site GET /logout, got %d", crossRec.Code)
	}

	same := httptest.NewRequest(http.MethodGet, "/logout", nil)
	same.Header.Set("Sec-Fetch-Site", "same-origin")
	sameRec := httptest.NewRecorder()
	s.handleLogout(sameRec, same)
	if sameRec.Code != http.StatusFound {
		t.Fatalf("expected 302 for same-origin GET /logout, got %d", sameRec.Code)
	}
}

func TestConsumeTOTPChallengeReturnsNilOnError(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "totp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	if err := st.StartTOTPSetup("operator@example.com", "setup1", "cipher"); err != nil {
		t.Fatal(err)
	}
	ver, err := st.ConfirmTOTPSetup("operator@example.com", "setup1", []string{"h1"}, func(string, int64) (int64, error) {
		return 100, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	err = st.CreateTOTPChallenge(store.TOTPChallenge{
		Hash:          "chhash",
		Email:         "operator@example.com",
		UserID:        "uid1",
		FactorVersion: ver,
		PrimaryAt:     time.Now().Unix(),
		ExpiresAt:     time.Now().Add(5 * time.Minute).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ch, err := st.ConsumeTOTPChallenge("chhash", "", func(string, int64) (int64, error) {
		return 0, store.ErrTOTPCode
	})
	if err == nil {
		t.Fatal("expected error for invalid TOTP code")
	}
	if ch != nil {
		t.Fatalf("expected nil challenge on error, got %+v", ch)
	}
}
