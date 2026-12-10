// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package keys

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/fxamacker/cbor/v2"

	"github.com/xogium/skywave/internal/state"
)

// authenticator is a software WebAuthn authenticator with one ES256
// key, for tests. It attests with format "none".
type authenticator struct {
	t        *testing.T
	key      *ecdsa.PrivateKey
	credID   []byte
	userID   []byte
	counter  uint32
	verified bool
}

func newAuthenticator(t *testing.T, verified bool) *authenticator {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		t.Fatal(err)
	}
	return &authenticator{t: t, key: key, credID: id, verified: verified}
}

var b64 = base64.RawURLEncoding

// browserOptions reads the challenge, relying party ID and user handle of
// creation or request options.
type browserOptions struct {
	PublicKey struct {
		Challenge string `json:"challenge"`
		RPID      string `json:"rpId"`
		RP        struct {
			ID string `json:"id"`
		} `json:"rp"`
		User struct {
			ID string `json:"id"`
		} `json:"user"`
		AllowCredentials []struct {
			ID string `json:"id"`
		} `json:"allowCredentials"`
	} `json:"publicKey"`
}

func (a *authenticator) parse(raw []byte) browserOptions {
	a.t.Helper()
	var o browserOptions
	if err := json.Unmarshal(raw, &o); err != nil {
		a.t.Fatalf("the options are not JSON: %v\n%s", err, raw)
	}
	return o
}

func (a *authenticator) clientData(typ, challenge, origin string) []byte {
	b, err := json.Marshal(map[string]any{"type": typ, "challenge": challenge, "origin": origin, "crossOrigin": false})
	if err != nil {
		a.t.Fatal(err)
	}
	return b
}

func (a *authenticator) authData(rpID string, attested bool) []byte {
	h := sha256.Sum256([]byte(rpID))
	flags := byte(0x01) // user present
	if a.verified {
		flags |= 0x04
	}
	if attested {
		flags |= 0x40
	}
	out := append([]byte{}, h[:]...)
	out = append(out, flags)
	out = binary.BigEndian.AppendUint32(out, a.counter)
	if attested {
		out = append(out, make([]byte, 16)...) // AAGUID
		out = append(out, 0, 16)               // The length of credID, which is 16 bytes.
		out = append(out, a.credID...)
		// The uncompressed point is 0x04, then X, then Y.
		point, err := a.key.PublicKey.Bytes()
		if err != nil {
			a.t.Fatal(err)
		}
		x, y := point[1:33], point[33:65]
		cose, err := cbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: x, -3: y})
		if err != nil {
			a.t.Fatal(err)
		}
		out = append(out, cose...)
	}
	return out
}

// create answers creation options as navigator.credentials.create
// would, at origin.
func (a *authenticator) create(raw []byte, origin string) []byte {
	a.t.Helper()
	o := a.parse(raw)
	uid, err := b64.DecodeString(o.PublicKey.User.ID)
	if err != nil {
		a.t.Fatal(err)
	}
	a.userID = uid
	att, err := cbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": a.authData(o.PublicKey.RP.ID, true)})
	if err != nil {
		a.t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{
		"id": b64.EncodeToString(a.credID), "rawId": b64.EncodeToString(a.credID), "type": "public-key",
		"response": map[string]any{
			"clientDataJSON":    b64.EncodeToString(a.clientData("webauthn.create", o.PublicKey.Challenge, origin)),
			"attestationObject": b64.EncodeToString(att),
			"transports":        []string{"usb"},
		},
		"clientExtensionResults": map[string]any{},
	})
	if err != nil {
		a.t.Fatal(err)
	}
	return body
}

// get answers request options as navigator.credentials.get would, at
// origin, sending the user handle when withHandle is set.
func (a *authenticator) get(raw []byte, origin, rpID string, withHandle bool) []byte {
	a.t.Helper()
	o := a.parse(raw)
	a.counter++
	auth := a.authData(rpID, false)
	cd := a.clientData("webauthn.get", o.PublicKey.Challenge, origin)
	hash := sha256.Sum256(cd)
	digest := sha256.Sum256(append(append([]byte{}, auth...), hash[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, a.key, digest[:])
	if err != nil {
		a.t.Fatal(err)
	}
	resp := map[string]any{
		"clientDataJSON":    b64.EncodeToString(cd),
		"authenticatorData": b64.EncodeToString(auth),
		"signature":         b64.EncodeToString(sig),
	}
	if withHandle {
		resp["userHandle"] = b64.EncodeToString(a.userID)
	}
	body, err := json.Marshal(map[string]any{
		"id": b64.EncodeToString(a.credID), "rawId": b64.EncodeToString(a.credID), "type": "public-key",
		"response": resp, "clientExtensionResults": map[string]any{},
	})
	if err != nil {
		a.t.Fatal(err)
	}
	return body
}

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
	rp, err := New(origin + "/")
	if err != nil {
		t.Fatal(err)
	}
	return rp
}

// register registers a key from a for acct and adds it.
func register(t *testing.T, rp *RP, acct Account, a *authenticator, passkey bool, name string) state.Key {
	t.Helper()
	opts, c, err := rp.BeginRegistration(acct, passkey)
	if err != nil {
		t.Fatal(err)
	}
	k, err := rp.FinishRegistration(acct, c, a.create(opts, origin), name, time.Unix(1_800_000_000, 0))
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
		rp, err := New(url)
		if ok != (err == nil) {
			t.Errorf("New(%q) = %v", url, err)
		}
		if !ok && !errors.Is(err, ErrUnavailable) {
			t.Errorf("New(%q) did not return ErrUnavailable: %v", url, err)
		}
		if ok && strings.TrimSuffix(url, "/") != rp.Origin() {
			t.Errorf("New(%q).Origin() = %q", url, rp.Origin())
		}
	}
}

func TestSecurityKeySecondStep(t *testing.T) {
	rp := newRP(t)
	acct := newAccount(t)
	a := newAuthenticator(t, false)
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
	if o := a.parse(opts); len(o.PublicKey.AllowCredentials) != 1 || o.PublicKey.AllowCredentials[0].ID != k.ID {
		t.Errorf("the sign-in options do not list the key: %s", opts)
	}
	got, err := rp.FinishLogin(acct, c, a.get(opts, origin, "radio.example.com", false), time.Unix(1_800_000_100, 0))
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
	if _, err := rp.FinishLogin(acct, c2, a.get(opts, origin, "radio.example.com", false), time.Now()); err == nil {
		t.Error("an answer to another challenge was accepted")
	}
	// Another origin is refused.
	opts, c, err = rp.BeginLogin(acct)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rp.FinishLogin(acct, c, a.get(opts, "https://evil.example.net", "radio.example.com", false), time.Now()); err == nil {
		t.Error("an answer from another origin was accepted")
	}
	// A key that is not the account's is refused.
	other := newAuthenticator(t, false)
	other.userID = a.userID
	opts, c, err = rp.BeginLogin(acct)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rp.FinishLogin(acct, c, other.get(opts, origin, "radio.example.com", false), time.Now()); err == nil {
		t.Error("an unregistered key was accepted")
	}
}

func TestClonedKeyIsRefused(t *testing.T) {
	rp := newRP(t)
	acct := newAccount(t)
	a := newAuthenticator(t, false)
	register(t, rp, acct, a, false, "Key")
	a.counter = 10
	opts, c, err := rp.BeginLogin(acct)
	if err != nil {
		t.Fatal(err)
	}
	k, err := rp.FinishLogin(acct, c, a.get(opts, origin, "radio.example.com", false), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	acct.Keys.Keys[0] = k
	a.counter = 3 // A copy that signed fewer times.
	opts, c, err = rp.BeginLogin(acct)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rp.FinishLogin(acct, c, a.get(opts, origin, "radio.example.com", false), time.Now()); !errors.Is(err, ErrCloned) {
		t.Errorf("a counter that went backwards gave %v", err)
	}
}

func TestPasskeySignsInAlone(t *testing.T) {
	rp := newRP(t)
	acct := newAccount(t)
	a := newAuthenticator(t, true)
	k := register(t, rp, acct, a, true, "Phone")
	if !k.Passkey || !k.UserVerified {
		t.Fatalf("the passkey is %+v", k)
	}
	lookup := func(userID string) (Account, string, bool, error) {
		if userID == acct.Keys.UserID {
			return acct, "admin", true, nil
		}
		return Account{}, "", false, nil
	}
	opts, c, err := rp.BeginPasskeyLogin()
	if err != nil {
		t.Fatal(err)
	}
	if o := a.parse(opts); len(o.PublicKey.AllowCredentials) != 0 || o.PublicKey.RPID != "radio.example.com" {
		t.Errorf("the passkey options are %s", opts)
	}
	who, used, err := rp.FinishPasskeyLogin(c, a.get(opts, origin, "radio.example.com", true), lookup, time.Now())
	if err != nil || who != "admin" || used.ID != k.ID {
		t.Fatalf("FinishPasskeyLogin = %q, %+v, %v", who, used, err)
	}

	// Without verifying its user, a passkey does not sign in alone.
	a.verified = false
	opts, c, err = rp.BeginPasskeyLogin()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := rp.FinishPasskeyLogin(c, a.get(opts, origin, "radio.example.com", true), lookup, time.Now()); err == nil {
		t.Error("a passkey sign-in without user verification was accepted")
	}

	// A passkey that names no account is refused.
	a.verified = true
	stranger := newAccount(t)
	if a.userID, err = b64.DecodeString(stranger.Keys.UserID); err != nil {
		t.Fatal(err)
	}
	opts, c, err = rp.BeginPasskeyLogin()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := rp.FinishPasskeyLogin(c, a.get(opts, origin, "radio.example.com", true), lookup, time.Now()); err == nil {
		t.Error("a passkey of no account signed in")
	}
}

func TestSecondStepKeyDoesNotSignInAlone(t *testing.T) {
	rp := newRP(t)
	acct := newAccount(t)
	a := newAuthenticator(t, true)
	register(t, rp, acct, a, false, "Key")
	lookup := func(string) (Account, string, bool, error) { return acct, "admin", true, nil }
	opts, c, err := rp.BeginPasskeyLogin()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := rp.FinishPasskeyLogin(c, a.get(opts, origin, "radio.example.com", true), lookup, time.Now()); err == nil || !strings.Contains(err.Error(), "not as a passkey") {
		t.Errorf("a second-step key signed in alone: %v", err)
	}
}

func TestRegistrationRefusals(t *testing.T) {
	rp := newRP(t)
	acct := newAccount(t)
	a := newAuthenticator(t, false)
	opts, c, err := rp.BeginRegistration(acct, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rp.FinishRegistration(acct, c, a.create(opts, origin), "Phone", time.Now()); err == nil {
		t.Error("a passkey that did not verify its user was registered")
	}
	opts, c, err = rp.BeginRegistration(acct, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rp.FinishRegistration(acct, c, a.create(opts, origin), "", time.Now()); err == nil {
		t.Error("a key without a name was registered")
	}
	if _, err := rp.FinishRegistration(acct, c, []byte("{"), "Key", time.Now()); err == nil {
		t.Error("an answer that is not JSON was accepted")
	}
	if _, err := rp.FinishRegistration(acct, c, a.create(opts, "https://evil.example.net"), "Key", time.Now()); err == nil {
		t.Error("an answer from another origin was registered")
	}
}

// FuzzAnswers sends arbitrary answers to every finishing step, which
// must refuse them without panicking.
func FuzzAnswers(f *testing.F) {
	f.Add([]byte(`{}`))
	f.Add([]byte(`{"id":"AQID","rawId":"AQID","type":"public-key","response":{"clientDataJSON":"e30","attestationObject":"oA"}}`))
	f.Add([]byte(`{"id":"AQID","rawId":"AQID","type":"public-key","response":{"clientDataJSON":"e30","authenticatorData":"AA","signature":"AA","userHandle":"AA"}}`))
	rp, err := New(origin)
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
	lookup := func(string) (Account, string, bool, error) { return acct, "admin", true, nil }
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
