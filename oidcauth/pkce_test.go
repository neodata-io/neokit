package oidcauth_test

import (
	"strings"
	"testing"

	"golang.org/x/oauth2"

	"github.com/neodata-io/neokit/oidcauth"
)

func TestVerifyPKCEAcceptsTheRFC7636Example(t *testing.T) {
	// RFC 7636, Appendix B.
	if !oidcauth.VerifyPKCE("dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk", "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM") {
		t.Fatal("the RFC's own verifier and challenge do not match")
	}
}

func TestVerifyPKCEAcceptsWhatTheHandshakeSends(t *testing.T) {
	v := oidcauth.NewHandshake().Verifier
	if !oidcauth.VerifyPKCE(v, oauth2.S256ChallengeFromVerifier(v)) {
		t.Fatal("a verifier from NewHandshake fails against its own S256 challenge")
	}
}

func TestVerifyPKCERefusesAnythingElse(t *testing.T) {
	good := oidcauth.NewHandshake().Verifier
	challenge := oauth2.S256ChallengeFromVerifier(good)
	cases := map[string]struct{ verifier, challenge string }{
		"another verifier":   {oidcauth.NewHandshake().Verifier, challenge},
		"no challenge":       {good, ""},
		"no verifier":        {"", oauth2.S256ChallengeFromVerifier("")},
		"the plain method":   {good, good},
		"42 characters":      {good[:42], oauth2.S256ChallengeFromVerifier(good[:42])},
		"129 characters":     {strings.Repeat("a", 129), oauth2.S256ChallengeFromVerifier(strings.Repeat("a", 129))},
		"a reserved byte":    {good[:42] + "+", oauth2.S256ChallengeFromVerifier(good[:42] + "+")},
		"a non-ASCII letter": {good[:41] + "é", oauth2.S256ChallengeFromVerifier(good[:41] + "é")},
	}
	for name, c := range cases {
		if oidcauth.VerifyPKCE(c.verifier, c.challenge) {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The verifier and challenge come from a client: only a well-formed verifier
// that hashes to exactly the challenge may pass.
func FuzzVerifyPKCE(f *testing.F) {
	f.Add("dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk", "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM")
	f.Add(strings.Repeat("~", 43), "")
	f.Fuzz(func(t *testing.T, verifier, challenge string) {
		if oidcauth.VerifyPKCE(verifier, challenge) && challenge != oauth2.S256ChallengeFromVerifier(verifier) {
			t.Fatalf("accepted %q for a challenge it does not hash to", verifier)
		}
		if oidcauth.VerifyPKCE(verifier, oauth2.S256ChallengeFromVerifier(verifier)) != wellFormed(verifier) {
			t.Fatalf("%q: verdict disagrees with RFC 7636's verifier syntax", verifier)
		}
	})
}

// wellFormed is RFC 7636 §4.1 written independently of the code under test.
func wellFormed(v string) bool {
	if len(v) < 43 || len(v) > 128 {
		return false
	}
	return strings.Trim(v, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~") == ""
}
