// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package keys registers WebAuthn security keys and passkeys and checks
// sign-ins with them, through github.com/go-webauthn/webauthn. It keeps
// nothing itself: registered keys are state.Key values, and what must
// be remembered between the start and the end of a ceremony is a
// Ceremony the caller keeps.
package keys

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/xogium/skywave/internal/state"
)

// ErrUnavailable is returned by New when keys cannot be used at the
// configured address.
var ErrUnavailable = errors.New("security keys need server.public_url set to an https address, or an http address on localhost, with a domain name rather than an IP address")

// ErrCloned is returned when a key's signature counter went backwards,
// a sign that the key was copied.
var ErrCloned = errors.New("the key's signature counter went backwards, so the key may have been copied")

// ErrInvalidAnswer is matched by the error FinishPasskeyLogin returns
// when the browser's answer fails its checks, such as its signature or
// its origin: nothing then shows that the account's owner sent it, since
// a passkey's user handle and ID are not secret.
var ErrInvalidAnswer = errors.New("the passkey's answer was not valid")

// invalidAnswer is an error that matches ErrInvalidAnswer.
type invalidAnswer struct{ error }

// Is reports whether target is ErrInvalidAnswer.
func (invalidAnswer) Is(target error) bool { return target == ErrInvalidAnswer }

// Unwrap returns the error it describes.
func (e invalidAnswer) Unwrap() error { return e.error }

// ErrUnknownPasskey is returned when no account has the passkey used,
// as when it was removed but is still on the device that offers it.
var ErrUnknownPasskey = errors.New("no account has this passkey: it was removed, or adding it was never finished, but the device or password manager that offered it still has it")

// ceremonyTimeout is how long a browser has to finish a ceremony.
const ceremonyTimeout = 5 * time.Minute

// userIDBytes is the length of a new WebAuthn user handle.
const userIDBytes = 32

// rpName is the name authenticators show for Skywave.
const rpName = "Skywave"

// RP is Skywave as a WebAuthn relying party at one address.
type RP struct {
	wa      *webauthn.WebAuthn
	origins []string
}

// New returns the relying party for publicURL: its host is the
// relying party ID, and its origin is accepted together with those of
// trusted, such as server.trusted_origins, that have the same host, as
// the same host on another TLS port does. WebAuthn ties a credential
// to the host, not the port, so a key works at all of them. Other
// entries of trusted are skipped. It returns ErrUnavailable unless
// publicURL names a domain, not an IP address, and is https, or http
// on localhost, where browsers allow WebAuthn.
func New(publicURL string, trusted []string) (*RP, error) {
	if publicURL == "" {
		return nil, ErrUnavailable
	}
	u, err := url.Parse(publicURL)
	if err != nil || u.Host == "" {
		return nil, ErrUnavailable
	}
	host := u.Hostname()
	if net.ParseIP(host) != nil {
		// A relying party ID must be a domain name; browsers refuse
		// an IP address, even a loopback one.
		return nil, ErrUnavailable
	}
	if !secureContext(u.Scheme, host) {
		return nil, ErrUnavailable
	}
	origin := u.Scheme + "://" + u.Host
	origins := []string{origin}
	for _, t := range trusted {
		o, err := url.Parse(t)
		if err != nil || !strings.EqualFold(o.Hostname(), host) || !secureContext(o.Scheme, host) {
			continue
		}
		// Browsers send the host in lower case.
		if s := o.Scheme + "://" + strings.ToLower(o.Host); !slices.Contains(origins, s) {
			origins = append(origins, s)
		}
	}
	wa, err := webauthn.New(&webauthn.Config{
		RPID:                  host,
		RPDisplayName:         rpName,
		RPOrigins:             origins,
		AttestationPreference: protocol.PreferNoAttestation,
		Timeouts: webauthn.TimeoutsConfig{
			Login:        webauthn.TimeoutConfig{Enforce: true, Timeout: ceremonyTimeout, TimeoutUVD: ceremonyTimeout},
			Registration: webauthn.TimeoutConfig{Enforce: true, Timeout: ceremonyTimeout, TimeoutUVD: ceremonyTimeout},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("security keys could not be set up for %s: %w", origin, err)
	}
	return &RP{wa: wa, origins: origins}, nil
}

// secureContext reports whether browsers allow WebAuthn on pages of
// scheme at host: https, or http on localhost.
func secureContext(scheme, host string) bool {
	return scheme == "https" || (scheme == "http" && (host == "localhost" || strings.HasSuffix(host, ".localhost")))
}

// Origins returns the origins the relying party accepts, server.public_url's
// first, such as https://radio.example.com and https://radio.example.com:8443.
func (rp *RP) Origins() []string { return slices.Clone(rp.origins) }

// NewUserID returns a new random WebAuthn user handle, base64url
// without padding, as state.Keys keeps it.
func NewUserID() (string, error) {
	b := make([]byte, userIDBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("making a WebAuthn user handle: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// Account is a user of the web admin as authenticators see it.
type Account struct {
	// Name is how the account is shown in an authenticator's list, such
	// as "admin" or "source /live".
	Name string
	// Keys are the account's keys, whose UserID must be set.
	Keys *state.Keys
}

// user adapts an Account to webauthn.User.
type user struct {
	id    []byte
	name  string
	creds []webauthn.Credential
}

func (u *user) WebAuthnID() []byte                         { return u.id }
func (u *user) WebAuthnName() string                       { return u.name }
func (u *user) WebAuthnDisplayName() string                { return u.name }
func (u *user) WebAuthnCredentials() []webauthn.Credential { return u.creds }

// toUser returns a as a webauthn.User.
func toUser(a Account) (*user, error) {
	if a.Keys == nil {
		return nil, errors.New("the account has no WebAuthn user handle")
	}
	id, err := base64.RawURLEncoding.DecodeString(a.Keys.UserID)
	if err != nil {
		return nil, fmt.Errorf("the account's WebAuthn user handle is not base64url: %w", err)
	}
	u := &user{id: id, name: a.Name}
	for _, k := range a.Keys.Keys {
		c, err := toCredential(k)
		if err != nil {
			return nil, err
		}
		u.creds = append(u.creds, c)
	}
	return u, nil
}

// toCredential returns a stored key as the library's credential.
func toCredential(k state.Key) (webauthn.Credential, error) {
	id, err := base64.RawURLEncoding.DecodeString(k.ID)
	if err != nil {
		return webauthn.Credential{}, fmt.Errorf("the key %q has an id that is not base64url: %w", k.Name, err)
	}
	pub, err := base64.RawURLEncoding.DecodeString(k.PublicKey)
	if err != nil {
		return webauthn.Credential{}, fmt.Errorf("the key %q has a public key that is not base64url: %w", k.Name, err)
	}
	var aaguid []byte
	if k.AAGUID != "" {
		if aaguid, err = hex.DecodeString(k.AAGUID); err != nil {
			return webauthn.Credential{}, fmt.Errorf("the key %q has an AAGUID that is not hex: %w", k.Name, err)
		}
	}
	c := webauthn.Credential{
		ID: id, PublicKey: pub, AttestationType: "none", AttestationFormat: k.AttestationFormat,
		Flags:         webauthn.CredentialFlags{UserPresent: true, UserVerified: k.UserVerified, BackupEligible: k.BackupEligible, BackupState: k.BackupState},
		Authenticator: webauthn.Authenticator{AAGUID: aaguid, SignCount: k.SignCount},
	}
	for _, t := range k.Transports {
		c.Transport = append(c.Transport, protocol.AuthenticatorTransport(t))
	}
	return c, nil
}

// descriptors returns the credential descriptors of keys, for an
// exclusion list.
func descriptors(u *user) []protocol.CredentialDescriptor {
	out := make([]protocol.CredentialDescriptor, 0, len(u.creds))
	for _, c := range u.creds {
		out = append(out, c.Descriptor())
	}
	return out
}

// Ceremony is what must be kept between the start of a registration
// or sign-in and its end.
type Ceremony struct {
	session webauthn.SessionData
	passkey bool
}

// options returns v, the options for the browser, as JSON.
func options(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("the WebAuthn options could not be encoded: %w", err)
	}
	return b, nil
}

// BeginRegistration starts registering a new key for a: a passkey,
// which must be discoverable and verify its user, or a security key for
// the second step. It returns the options for
// navigator.credentials.create, as JSON, and the ceremony to keep.
func (rp *RP) BeginRegistration(a Account, passkey bool) ([]byte, Ceremony, error) {
	u, err := toUser(a)
	if err != nil {
		return nil, Ceremony{}, err
	}
	sel := protocol.AuthenticatorSelection{
		ResidentKey:      protocol.ResidentKeyRequirementDiscouraged,
		UserVerification: protocol.VerificationDiscouraged,
	}
	if passkey {
		sel.ResidentKey = protocol.ResidentKeyRequirementRequired
		sel.RequireResidentKey = protocol.ResidentKeyRequired()
		sel.UserVerification = protocol.VerificationRequired
	}
	creation, session, err := rp.wa.BeginRegistration(u,
		webauthn.WithAuthenticatorSelection(sel),
		webauthn.WithConveyancePreference(protocol.PreferNoAttestation),
		webauthn.WithAttestationFormats([]protocol.AttestationFormat{protocol.AttestationFormatNone}),
		webauthn.WithExclusions(descriptors(u)),
	)
	if err != nil {
		return nil, Ceremony{}, fmt.Errorf("a key registration could not be started: %w", err)
	}
	out, err := options(creation)
	if err != nil {
		return nil, Ceremony{}, err
	}
	return out, Ceremony{session: *session, passkey: passkey}, nil
}

// FinishRegistration checks body, the browser's answer to
// BeginRegistration, and returns the new key, named name, added at now.
func (rp *RP) FinishRegistration(a Account, c Ceremony, body []byte, name string, now time.Time) (state.Key, error) {
	if err := state.CheckKeyName(name); err != nil {
		return state.Key{}, err
	}
	u, err := toUser(a)
	if err != nil {
		return state.Key{}, err
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(body)
	if err != nil {
		return state.Key{}, describe("the key's answer could not be read", err)
	}
	// Skywave asks for no attestation, and browsers then answer with
	// format "none"; that request is only a hint, so any other format
	// is refused here, before the library verifies it, so that the
	// parsers and checks of the other formats are never reached.
	if f := parsed.Response.AttestationObject.Format; protocol.AttestationFormat(f) != protocol.AttestationFormatNone {
		return state.Key{}, fmt.Errorf("the key's answer carries an attestation of format %q, but Skywave asks for none and accepts no other", f)
	}
	cred, err := rp.wa.CreateCredential(u, c.session, parsed)
	if err != nil {
		return state.Key{}, describe("the key's answer was not valid", err)
	}
	for _, old := range u.creds {
		if bytes.Equal(old.ID, cred.ID) {
			return state.Key{}, errors.New("this key is already registered")
		}
	}
	if c.passkey && !cred.Flags.UserVerified {
		return state.Key{}, errors.New("the passkey did not verify its user with a PIN, fingerprint or face")
	}
	k := state.Key{
		ID:                base64.RawURLEncoding.EncodeToString(cred.ID),
		PublicKey:         base64.RawURLEncoding.EncodeToString(cred.PublicKey),
		Name:              strings.TrimSpace(name),
		Passkey:           c.passkey,
		SignCount:         cred.Authenticator.SignCount,
		UserVerified:      cred.Flags.UserVerified,
		BackupEligible:    cred.Flags.BackupEligible,
		BackupState:       cred.Flags.BackupState,
		AttestationFormat: cred.AttestationFormat,
		Added:             now.UTC(),
	}
	if len(cred.Authenticator.AAGUID) == 16 {
		k.AAGUID = hex.EncodeToString(cred.Authenticator.AAGUID)
	}
	for _, t := range cred.Transport {
		if len(k.Transports) < 8 && len(t) > 0 && len(t) <= 32 {
			k.Transports = append(k.Transports, string(t))
		}
	}
	return k, nil
}

// BeginLogin starts a sign-in with one of a's keys, as the second step
// after the password. It returns the options for
// navigator.credentials.get, as JSON, and the ceremony to keep.
func (rp *RP) BeginLogin(a Account) ([]byte, Ceremony, error) {
	u, err := toUser(a)
	if err != nil {
		return nil, Ceremony{}, err
	}
	if len(u.creds) == 0 {
		return nil, Ceremony{}, errors.New("the account has no keys")
	}
	assertion, session, err := rp.wa.BeginLogin(u, webauthn.WithUserVerification(protocol.VerificationDiscouraged))
	if err != nil {
		return nil, Ceremony{}, fmt.Errorf("a key sign-in could not be started: %w", err)
	}
	out, err := options(assertion)
	if err != nil {
		return nil, Ceremony{}, err
	}
	return out, Ceremony{session: *session}, nil
}

// FinishLogin checks body, the browser's answer to BeginLogin, and
// returns the key used, with its counter, flags and time of use
// brought up to date for storing.
func (rp *RP) FinishLogin(a Account, c Ceremony, body []byte, now time.Time) (state.Key, error) {
	u, err := toUser(a)
	if err != nil {
		return state.Key{}, err
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(body)
	if err != nil {
		return state.Key{}, describe("the key's answer could not be read", err)
	}
	cred, err := rp.wa.ValidateLogin(u, c.session, parsed)
	if err != nil {
		return state.Key{}, describe("the key's answer was not valid", err)
	}
	return used(a.Keys, cred, now)
}

// BeginPasskeyLogin starts a sign-in with a passkey alone, for an
// account the passkey names. It returns the options for
// navigator.credentials.get, as JSON, and the ceremony to keep.
func (rp *RP) BeginPasskeyLogin() ([]byte, Ceremony, error) {
	assertion, session, err := rp.wa.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return nil, Ceremony{}, fmt.Errorf("a passkey sign-in could not be started: %w", err)
	}
	out, err := options(assertion)
	if err != nil {
		return nil, Ceremony{}, err
	}
	return out, Ceremony{session: *session, passkey: true}, nil
}

// Lookup returns the account whose WebAuthn user handle is userID and
// that has the key keyID, both base64url without padding, and a name for
// it the caller understands, or reports false.
type Lookup func(userID, keyID string) (account Account, who string, ok bool, err error)

// FinishPasskeyLogin checks body, the browser's answer to
// BeginPasskeyLogin, finds its account with lookup, and returns who
// lookup named and the passkey used, brought up to date for storing.
// A key registered for the second step only does not sign in alone.
func (rp *RP) FinishPasskeyLogin(c Ceremony, body []byte, lookup Lookup, now time.Time) (string, state.Key, error) {
	parsed, err := protocol.ParseCredentialRequestResponseBytes(body)
	if err != nil {
		return "", state.Key{}, describe("the passkey's answer could not be read", err)
	}
	var account Account
	var who string
	var unknown bool
	handler := func(rawID, userHandle []byte) (webauthn.User, error) {
		a, w, ok, err := lookup(base64.RawURLEncoding.EncodeToString(userHandle), base64.RawURLEncoding.EncodeToString(rawID))
		if err != nil {
			return nil, err
		}
		if !ok {
			unknown = true
			return nil, ErrUnknownPasskey
		}
		account, who = a, w
		return toUser(a)
	}
	_, cred, err := rp.wa.ValidatePasskeyLogin(handler, c.session, parsed)
	if unknown {
		return "", state.Key{}, ErrUnknownPasskey
	}
	if err != nil {
		return "", state.Key{}, invalidAnswer{describe(ErrInvalidAnswer.Error(), err)}
	}
	k, err := used(account.Keys, cred, now)
	if err != nil {
		return "", state.Key{}, err
	}
	if !k.Passkey {
		return "", state.Key{}, fmt.Errorf("the key %q was added as a second step after the password, not as a passkey", k.Name)
	}
	return who, k, nil
}

// used returns the stored key of keys that cred is, updated after a
// sign-in at now, or ErrCloned when its counter went backwards.
func used(keys *state.Keys, cred *webauthn.Credential, now time.Time) (state.Key, error) {
	if cred.Authenticator.CloneWarning {
		return state.Key{}, ErrCloned
	}
	id := base64.RawURLEncoding.EncodeToString(cred.ID)
	for _, k := range keys.Keys {
		if k.ID != id {
			continue
		}
		k.SignCount = cred.Authenticator.SignCount
		k.UserVerified = cred.Flags.UserVerified
		k.BackupState = cred.Flags.BackupState
		k.LastUsed = now.UTC()
		return k, nil
	}
	return state.Key{}, errors.New("the key used is not one of the account's")
}

// describe wraps err, an error of the WebAuthn library, after what,
// with the detail the library gives for developers when there is one.
func describe(what string, err error) error {
	var perr *protocol.Error
	if errors.As(err, &perr) && perr.DevInfo != "" {
		return fmt.Errorf("%s: %s (%s)", what, perr.Details, perr.DevInfo)
	}
	if errors.As(err, &perr) && perr.Details != "" {
		return fmt.Errorf("%s: %s", what, perr.Details)
	}
	return fmt.Errorf("%s: %w", what, err)
}
