// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package keys

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fxamacker/cbor/v2"
	"github.com/xogium/skywave/internal/keys/keytest"
	"github.com/xogium/skywave/internal/state"
)

var b64 = base64.RawURLEncoding

func newAccount(t *testing.T) Account {
	t.Helper()
	id, err := NewUserID()
	if err != nil {
		t.Fatal(err)
	}
	return Account{Name: "admin", Keys: &state.Keys{UserID: id}}
}

const origin = "https://radio.example.com"

func newRP(t *testing.T) *RP {
	t.Helper()
	rp, err := New(origin+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	return rp
}

// register registers a key from a for acct and adds it.
func register(t *testing.T, rp *RP, acct Account, a *keytest.Authenticator, passkey bool, name string) state.Key {
	t.Helper()
	opts, c, err := rp.BeginRegistration(acct, passkey)
	if err != nil {
		t.Fatal(err)
	}
	k, err := rp.FinishRegistration(acct, c, a.Create(opts, origin), name, time.Unix(1_800_000_000, 0))
	if err != nil {
		t.Fatalf("FinishRegistration: %v", err)
	}
	acct.Keys.Keys = append(acct.Keys.Keys, k)
	return k
}

func TestNew(t *testing.T) {
	for url, ok := range map[string]bool{
		"https://radio.example.com":      true,
		"https://radio.example.com:8443": true,
		"http://localhost:8000":          true,
		"http://127.0.0.1:8000":          false,
		"http://[::1]:8000":              false,
		"http://radio.example.com":       false,
		"https://192.0.2.1":              false,
		"":                               false,
		"ftp://radio.example.com":        false,
	} {
		rp, err := New(url, nil)
		if ok != (err == nil) {
			t.Errorf("New(%q) = %v", url, err)
		}
		if !ok && !errors.Is(err, ErrUnavailable) {
			t.Errorf("New(%q) did not return ErrUnavailable: %v", url, err)
		}
		if ok && !slices.Equal(rp.Origins(), []string{strings.TrimSuffix(url, "/")}) {
			t.Errorf("New(%q).Origins() = %q", url, rp.Origins())
		}
	}
}

// TestTrustedOrigins checks that trusted origins of public_url's host
// are accepted as well, and that a key registered at one of them signs
// in at another, while other trusted origins stay refused.
func TestTrustedOrigins(t *testing.T) {
	const port = origin + ":8443"
	rp, err := New(origin, []string{
		port,
		"https://panel.example.com",      // another host
		"http://radio.example.com:8000",  // not a secure context
		origin,                           // listed already
		"https://RADIO.example.com:8443", // the same, as browsers send it
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{origin, port}
	if got := rp.Origins(); !slices.Equal(got, want) {
		t.Fatalf("Origins() = %q, want %q", got, want)
	}

	acct := newAccount(t)
	a := keytest.New(t, true)
	opts, c, err := rp.BeginRegistration(acct, true)
	if err != nil {
		t.Fatal(err)
	}
	k, err := rp.FinishRegistration(acct, c, a.Create(opts, port), "Phone", time.Unix(1_800_000_000, 0))
	if err != nil {
		t.Fatalf("FinishRegistration at %s: %v", port, err)
	}
	acct.Keys.Keys = append(acct.Keys.Keys, k)

	for o, ok := range map[string]bool{
		origin:                          true,
		port:                            true,
		origin + ":9443":                false,
		"https://panel.example.com":     false,
		"http://radio.example.com:8000": false,
	} {
		opts, c, err := rp.BeginLogin(acct)
		if err != nil {
			t.Fatal(err)
		}
		_, err = rp.FinishLogin(acct, c, a.Get(opts, o, "radio.example.com", false), time.Unix(1_800_000_100, 0))
		if ok != (err == nil) {
			t.Errorf("signing in from %s: err = %v, want accepted %v", o, err, ok)
		}
	}
}

// withFormat returns body, an answer to a registration, with its
// attestation object's format set to format and an empty statement.
func withFormat(t *testing.T, body []byte, format string) []byte {
	t.Helper()
	var answer map[string]any
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatal(err)
	}
	resp := answer["response"].(map[string]any)
	raw, err := base64.RawURLEncoding.DecodeString(resp["attestationObject"].(string))
	if err != nil {
		t.Fatal(err)
	}
	var att map[string]any
	if err := cbor.Unmarshal(raw, &att); err != nil {
		t.Fatal(err)
	}
	att["fmt"], att["attStmt"] = format, map[string]any{}
	if raw, err = cbor.Marshal(att); err != nil {
		t.Fatal(err)
	}
	resp["attestationObject"] = base64.RawURLEncoding.EncodeToString(raw)
	out, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestRegistrationRefusesAttestation checks that registration asks for
// format "none" and refuses an answer with any other format, before the
// library's verification of that format runs.
func TestRegistrationRefusesAttestation(t *testing.T) {
	rp := newRP(t)
	acct := newAccount(t)
	a := keytest.New(t, false)
	// A compound attestation with an empty statement is refused while
	// the answer is read, so it is not listed.
	for _, format := range []string{"packed", "tpm", "android-key", "android-safetynet", "fido-u2f", "apple"} {
		opts, c, err := rp.BeginRegistration(acct, false)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(opts), `"attestationFormats":["none"]`) {
			t.Fatalf("the registration options do not ask for format none: %s", opts)
		}
		_, err = rp.FinishRegistration(acct, c, withFormat(t, a.Create(opts, origin), format), "Key", time.Unix(1_800_000_000, 0))
		if err == nil || !strings.Contains(err.Error(), `attestation of format "`+format+`"`) {
			t.Errorf("an attestation of format %s gave %v, want it refused for its format", format, err)
		}
	}
}

func TestSecurityKeySecondStep(t *testing.T) {
	rp := newRP(t)
	acct := newAccount(t)
	a := keytest.New(t, false)
	k := register(t, rp, acct, a, false, "  Blue key ")
	if k.Name != "Blue key" || k.Passkey || k.UserVerified || len(k.Transports) != 1 || k.AttestationFormat != "none" {
		t.Errorf("the registered key is %+v", k)
	}

	// The same key cannot be registered twice: the options exclude it.
	opts, _, err := rp.BeginRegistration(acct, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(opts), k.ID) {
		t.Error("the registration options do not exclude the registered key")
	}

	opts, c, err := rp.BeginLogin(acct)
	if err != nil {
		t.Fatal(err)
	}
	if o := a.Parse(opts); len(o.PublicKey.AllowCredentials) != 1 || o.PublicKey.AllowCredentials[0].ID != k.ID {
		t.Errorf("the sign-in options do not list the key: %s", opts)
	}
	got, err := rp.FinishLogin(acct, c, a.Get(opts, origin, "radio.example.com", false), time.Unix(1_800_000_100, 0))
	if err != nil {
		t.Fatalf("FinishLogin: %v", err)
	}
	if got.ID != k.ID || got.SignCount != 1 || !got.LastUsed.Equal(time.Unix(1_800_000_100, 0)) {
		t.Errorf("the used key is %+v", got)
	}

	// The same answer cannot be used again, as the challenge differs.
	_, c2, err := rp.BeginLogin(acct)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rp.FinishLogin(acct, c2, a.Get(opts, origin, "radio.example.com", false), time.Now()); err == nil {
		t.Error("an answer to another challenge was accepted")
	}
	// Another origin is refused.
	opts, c, err = rp.BeginLogin(acct)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rp.FinishLogin(acct, c, a.Get(opts, "https://evil.example.net", "radio.example.com", false), time.Now()); err == nil {
		t.Error("an answer from another origin was accepted")
	}
	// A key that is not the account's is refused.
	other := keytest.New(t, false)
	other.UserID = a.UserID
	opts, c, err = rp.BeginLogin(acct)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rp.FinishLogin(acct, c, other.Get(opts, origin, "radio.example.com", false), time.Now()); err == nil {
		t.Error("an unregistered key was accepted")
	}
}

func TestClonedKeyIsRefused(t *testing.T) {
	rp := newRP(t)
	acct := newAccount(t)
	a := keytest.New(t, false)
	register(t, rp, acct, a, false, "Key")
	a.Counter = 10
	opts, c, err := rp.BeginLogin(acct)
	if err != nil {
		t.Fatal(err)
	}
	k, err := rp.FinishLogin(acct, c, a.Get(opts, origin, "radio.example.com", false), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	acct.Keys.Keys[0] = k
	a.Counter = 3 // A copy that signed fewer times.
	opts, c, err = rp.BeginLogin(acct)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rp.FinishLogin(acct, c, a.Get(opts, origin, "radio.example.com", false), time.Now()); !errors.Is(err, ErrCloned) {
		t.Errorf("a counter that went backwards gave %v", err)
	}
}

func TestPasskeySignsInAlone(t *testing.T) {
	rp := newRP(t)
	acct := newAccount(t)
	a := keytest.New(t, true)
	k := register(t, rp, acct, a, true, "Phone")
	if !k.Passkey || !k.UserVerified {
		t.Fatalf("the passkey is %+v", k)
	}
	lookup := func(userID, keyID string) (Account, string, bool, error) {
		if userID == acct.Keys.UserID && keyID == k.ID {
			return acct, "admin", true, nil
		}
		return Account{}, "", false, nil
	}
	opts, c, err := rp.BeginPasskeyLogin()
	if err != nil {
		t.Fatal(err)
	}
	if o := a.Parse(opts); len(o.PublicKey.AllowCredentials) != 0 || o.PublicKey.RPID != "radio.example.com" {
		t.Errorf("the passkey options are %s", opts)
	}
	who, used, err := rp.FinishPasskeyLogin(c, a.Get(opts, origin, "radio.example.com", true), lookup, time.Now())
	if err != nil || who != "admin" || used.ID != k.ID {
		t.Fatalf("FinishPasskeyLogin = %q, %+v, %v", who, used, err)
	}

	// Without verifying its user, a passkey does not sign in alone.
	a.Verified = false
	opts, c, err = rp.BeginPasskeyLogin()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := rp.FinishPasskeyLogin(c, a.Get(opts, origin, "radio.example.com", true), lookup, time.Now()); err == nil {
		t.Error("a passkey sign-in without user verification was accepted")
	}

	// A passkey that names no account is refused.
	a.Verified = true
	stranger := newAccount(t)
	if a.UserID, err = b64.DecodeString(stranger.Keys.UserID); err != nil {
		t.Fatal(err)
	}
	opts, c, err = rp.BeginPasskeyLogin()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := rp.FinishPasskeyLogin(c, a.Get(opts, origin, "radio.example.com", true), lookup, time.Now()); !errors.Is(err, ErrUnknownPasskey) {
		t.Errorf("a passkey of no account gives %v", err)
	}
}

func TestSecondStepKeyDoesNotSignInAlone(t *testing.T) {
	rp := newRP(t)
	acct := newAccount(t)
	a := keytest.New(t, true)
	register(t, rp, acct, a, false, "Key")
	lookup := func(_, _ string) (Account, string, bool, error) { return acct, "admin", true, nil }
	opts, c, err := rp.BeginPasskeyLogin()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := rp.FinishPasskeyLogin(c, a.Get(opts, origin, "radio.example.com", true), lookup, time.Now()); err == nil || !strings.Contains(err.Error(), "not as a passkey") {
		t.Errorf("a second-step key signed in alone: %v", err)
	}
}

func TestRegistrationRefusals(t *testing.T) {
	rp := newRP(t)
	acct := newAccount(t)
	a := keytest.New(t, false)
	opts, c, err := rp.BeginRegistration(acct, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rp.FinishRegistration(acct, c, a.Create(opts, origin), "Phone", time.Now()); err == nil {
		t.Error("a passkey that did not verify its user was registered")
	}
	opts, c, err = rp.BeginRegistration(acct, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rp.FinishRegistration(acct, c, a.Create(opts, origin), "", time.Now()); err == nil {
		t.Error("a key without a name was registered")
	}
	if _, err := rp.FinishRegistration(acct, c, []byte("{"), "Key", time.Now()); err == nil {
		t.Error("an answer that is not JSON was accepted")
	}
	if _, err := rp.FinishRegistration(acct, c, a.Create(opts, "https://evil.example.net"), "Key", time.Now()); err == nil {
		t.Error("an answer from another origin was registered")
	}
}

// FuzzAnswers sends arbitrary answers to every finishing step, which
// must refuse them without panicking.
func FuzzAnswers(f *testing.F) {
	f.Add([]byte(`{}`))
	f.Add([]byte(`{"id":"AQID","rawId":"AQID","type":"public-key","response":{"clientDataJSON":"e30","attestationObject":"oA"}}`))
	f.Add([]byte(`{"id":"AQID","rawId":"AQID","type":"public-key","response":{"clientDataJSON":"e30","authenticatorData":"AA","signature":"AA","userHandle":"AA"}}`))
	rp, err := New(origin, nil)
	if err != nil {
		f.Fatal(err)
	}
	id, err := NewUserID()
	if err != nil {
		f.Fatal(err)
	}
	acct := Account{Name: "admin", Keys: &state.Keys{UserID: id, Keys: []state.Key{{ID: "AQID", PublicKey: "pQECAyYgASFYIAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAIlggAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", Name: "Key", Passkey: true}}}}
	_, reg, err := rp.BeginRegistration(acct, false)
	if err != nil {
		f.Fatal(err)
	}
	_, login, err := rp.BeginLogin(acct)
	if err != nil {
		f.Fatal(err)
	}
	_, pk, err := rp.BeginPasskeyLogin()
	if err != nil {
		f.Fatal(err)
	}
	lookup := func(_, _ string) (Account, string, bool, error) { return acct, "admin", true, nil }
	f.Fuzz(func(t *testing.T, body []byte) {
		if _, err := rp.FinishRegistration(acct, reg, body, "Key", time.Now()); err == nil {
			t.Fatal("an arbitrary registration answer was accepted")
		}
		if _, err := rp.FinishLogin(acct, login, body, time.Now()); err == nil {
			t.Fatal("an arbitrary sign-in answer was accepted")
		}
		if _, _, err := rp.FinishPasskeyLogin(pk, body, lookup, time.Now()); err == nil {
			t.Fatal("an arbitrary passkey answer was accepted")
		}
	})
}
