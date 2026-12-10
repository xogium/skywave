// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package keytest is a software WebAuthn authenticator for tests: it
// answers the options a relying party sends as a browser with a
// security key would.
package keytest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"testing"

	"github.com/fxamacker/cbor/v2"
)

// Authenticator is a software WebAuthn authenticator with one ES256
// key, for tests. It attests with format "none".
type Authenticator struct {
	t   testing.TB
	key *ecdsa.PrivateKey
	// CredID is the credential ID, and UserID the user handle the
	// last Create was given.
	CredID []byte
	UserID []byte
	// Counter is the signature counter, which Get adds one to.
	Counter uint32
	// Verified makes the authenticator say it verified its user.
	Verified bool
}

// New returns an authenticator with a new key and credential ID that
// says it verified its user when verified is set.
func New(t testing.TB, verified bool) *Authenticator {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		t.Fatal(err)
	}
	return &Authenticator{t: t, key: key, CredID: id, Verified: verified}
}

var b64 = base64.RawURLEncoding

// Options reads the challenge, relying party ID and user handle of
// creation or request options.
type Options struct {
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

// Parse reads creation or request options as a relying party sends
// them.
func (a *Authenticator) Parse(raw []byte) Options {
	a.t.Helper()
	var o Options
	if err := json.Unmarshal(raw, &o); err != nil {
		a.t.Fatalf("the options are not JSON: %v\n%s", err, raw)
	}
	return o
}

func (a *Authenticator) clientData(typ, challenge, origin string) []byte {
	b, err := json.Marshal(map[string]any{"type": typ, "challenge": challenge, "origin": origin, "crossOrigin": false})
	if err != nil {
		a.t.Fatal(err)
	}
	return b
}

func (a *Authenticator) authData(rpID string, attested bool) []byte {
	h := sha256.Sum256([]byte(rpID))
	flags := byte(0x01) // user present
	if a.Verified {
		flags |= 0x04
	}
	if attested {
		flags |= 0x40
	}
	out := append([]byte{}, h[:]...)
	out = append(out, flags)
	out = binary.BigEndian.AppendUint32(out, a.Counter)
	if attested {
		out = append(out, make([]byte, 16)...) // AAGUID
		out = append(out, 0, 16)               // The length of credID, which is 16 bytes.
		out = append(out, a.CredID...)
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

// Create answers creation options as navigator.credentials.create
// would, at origin.
func (a *Authenticator) Create(raw []byte, origin string) []byte {
	a.t.Helper()
	o := a.Parse(raw)
	uid, err := b64.DecodeString(o.PublicKey.User.ID)
	if err != nil {
		a.t.Fatal(err)
	}
	a.UserID = uid
	att, err := cbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": a.authData(o.PublicKey.RP.ID, true)})
	if err != nil {
		a.t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{
		"id": b64.EncodeToString(a.CredID), "rawId": b64.EncodeToString(a.CredID), "type": "public-key",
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

// Get answers request options as navigator.credentials.get would, at
// origin, sending the user handle when withHandle is set.
func (a *Authenticator) Get(raw []byte, origin, rpID string, withHandle bool) []byte {
	a.t.Helper()
	o := a.Parse(raw)
	a.Counter++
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
		resp["userHandle"] = b64.EncodeToString(a.UserID)
	}
	body, err := json.Marshal(map[string]any{
		"id": b64.EncodeToString(a.CredID), "rawId": b64.EncodeToString(a.CredID), "type": "public-key",
		"response": resp, "clientExtensionResults": map[string]any{},
	})
	if err != nil {
		a.t.Fatal(err)
	}
	return body
}
