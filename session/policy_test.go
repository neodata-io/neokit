package session_test

import (
	"testing"
	"time"

	"github.com/neodata-io/neokit/session"
)

// The sliding TTL must never push expiry past the absolute cap: a row that
// outlives the cap is rejected at read time but never *expires*, so no sweep
// ever collects it.
func TestExpiryForClampsToTheAbsoluteCap(t *testing.T) {
	p := session.Policy{TTL: 30 * 24 * time.Hour, MaxLifetime: 24 * time.Hour}
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := created.Add(12 * time.Hour)

	got := p.ExpiryFor(created, now)
	if want := created.Add(24 * time.Hour); !got.Equal(want) {
		t.Errorf("ExpiryFor = %v, want the cap %v", got, want)
	}
}

// Live is the enforcement point. It re-checks both bounds rather than trusting
// the store, because Store is an interface and a security property must not
// depend on which implementation is wired in.
func TestLiveRejectsExpiredAndOverAgedSessions(t *testing.T) {
	now := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	p := session.Policy{TTL: time.Hour, MaxLifetime: 24 * time.Hour, TouchInterval: time.Hour}

	expired := session.Session{CreatedAt: now.Add(-2 * time.Hour), ExpiresAt: now.Add(-time.Minute)}
	if p.Live(expired, now) {
		t.Error("a session past ExpiresAt must not be live")
	}

	overAged := session.Session{CreatedAt: now.Add(-48 * time.Hour), ExpiresAt: now.Add(time.Hour)}
	if p.Live(overAged, now) {
		t.Error("a session past MaxLifetime must not be live, however recently it was used")
	}

	fresh := session.Session{CreatedAt: now.Add(-time.Hour), ExpiresAt: now.Add(time.Hour)}
	if !p.Live(fresh, now) {
		t.Error("a session inside both bounds must be live")
	}
}

// A store that leaves the expiry unset must not get a session that never ends:
// unknown means no, so the rule holds whichever store is wired in.
func TestASessionWithNoExpiryIsNotLive(t *testing.T) {
	now := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	if session.DefaultPolicy().Live(session.Session{}, now) {
		t.Error("a session with no timestamps must not be live")
	}
	if session.DefaultPolicy().Live(session.Session{CreatedAt: now.Add(-time.Hour)}, now) {
		t.Error("a session with no expiry must not be live")
	}
}

// A zero field means "unset", so one override does not force restating the rest.
func TestZeroFieldsFallBackToDefaults(t *testing.T) {
	base := time.Unix(0, 0).UTC()
	got := session.Policy{TTL: time.Minute}.ExpiryFor(time.Time{}, base)
	if want := base.Add(time.Minute); !got.Equal(want) {
		t.Errorf("ExpiryFor = %v, want the supplied TTL honoured at %v", got, want)
	}
	if session.DefaultPolicy().TouchInterval != time.Hour {
		t.Error("DefaultPolicy must record activity at most hourly")
	}
}

// The hash is what the store holds, so it must be stable and must not be the
// token.
func TestHashTokenIsStableAndNotTheToken(t *testing.T) {
	if first, second := session.HashToken("abc"), session.HashToken("abc"); first != second {
		t.Error("HashToken must be stable")
	}
	if session.HashToken("abc") == "abc" {
		t.Error("HashToken must not return the token")
	}
	if session.HashToken("abc") == session.HashToken("abd") {
		t.Error("HashToken must distinguish different tokens")
	}
	if n := len(session.HashToken("abc")); n != 64 {
		t.Errorf("want a hex sha256 (64 chars), got %d", n)
	}
}

// A token that repeats is a token that can be predicted.
func TestRandomTokenIsUnpredictable(t *testing.T) {
	seen := make(map[string]bool, 100)
	for range 100 {
		tok := session.RandomToken(32)
		if seen[tok] {
			t.Fatal("RandomToken repeated a value")
		}
		seen[tok] = true
	}
}

// A sub is unique only per issuer, so the identity a session projects names both.
func TestASessionsIdentityNamesItsIssuer(t *testing.T) {
	id := session.Session{Issuer: "https://id.example.com", Subject: "u-1"}.Identity()
	if id.Issuer != "https://id.example.com" || id.Subject != "u-1" {
		t.Errorf("identity = %+v, want the session's issuer and subject", id)
	}
}
