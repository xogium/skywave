// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6238 TOTP as authenticator apps implement it uses HMAC-SHA-1, which stays sound as an HMAC.
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// TOTP parameters, as RFC 6238 defines them and authenticator apps
// expect by default: HMAC-SHA-1, six digits, 30-second steps.
const (
	TOTPDigits = 6
	TOTPPeriod = 30 * time.Second
	// TOTPSecretBytes is the length of a new secret: 160 bits, the
	// HMAC-SHA-1 block output size RFC 4226 recommends.
	TOTPSecretBytes = 20
	// totpSkew is how many steps before and after the current one a
	// code may come from, for clocks that differ a little.
	totpSkew = 1
)

// totpEncoding writes secrets as authenticator apps read them: base32
// without padding.
var totpEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewTOTPSecret returns a new random TOTP secret.
func NewTOTPSecret() ([]byte, error) {
	secret := make([]byte, TOTPSecretBytes)
	if _, err := rand.Read(secret); err != nil {
		return nil, fmt.Errorf("making a TOTP secret: %w", err)
	}
	return secret, nil
}

// EncodeTOTPSecret writes secret in base32, as authenticator apps and
// the state file hold it.
func EncodeTOTPSecret(secret []byte) string { return totpEncoding.EncodeToString(secret) }

// DecodeTOTPSecret reads a secret written by EncodeTOTPSecret.
func DecodeTOTPSecret(s string) ([]byte, error) {
	secret, err := totpEncoding.DecodeString(strings.ToUpper(s))
	if err != nil {
		return nil, fmt.Errorf("the TOTP secret is not base32: %w", err)
	}
	if len(secret) < 10 {
		return nil, errors.New("the TOTP secret is shorter than 80 bits")
	}
	return secret, nil
}

// TOTPStep returns the number of the 30-second step t falls in.
func TOTPStep(t time.Time) int64 { return t.Unix() / int64(TOTPPeriod/time.Second) }

// TOTPCode returns the code for secret at step, as RFC 4226 section 5.3
// computes it, with TOTPDigits digits.
func TOTPCode(secret []byte, step int64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step)) //nolint:gosec // Steps since 1970 are never negative.
	mac := hmac.New(sha1.New, secret)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	bin := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff
	return fmt.Sprintf("%0*d", TOTPDigits, bin%1_000_000)
}

// CheckTOTP reports the step whose code matches code, among the steps
// within totpSkew of now's that are later than last, the step of the
// last code accepted for secret, so that no code is accepted twice.
// code must be TOTPDigits digits; NormalizeTOTPCode makes it so.
func CheckTOTP(secret []byte, code string, now time.Time, last int64) (step int64, ok bool) {
	if len(code) != TOTPDigits {
		return 0, false
	}
	cur := TOTPStep(now)
	found := int64(0)
	for s := cur - totpSkew; s <= cur+totpSkew; s++ {
		// Every candidate is compared, in constant time, so the time
		// taken does not tell which step matched.
		if subtle.ConstantTimeCompare([]byte(TOTPCode(secret, s)), []byte(code)) == 1 && s > last && found == 0 {
			found = s
		}
	}
	return found, found != 0
}

// NormalizeTOTPCode returns code without the spaces and dashes people
// type or paste, and reports whether what is left is TOTPDigits digits.
func NormalizeTOTPCode(code string) (string, bool) {
	clean := strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' || r == ' ' {
			return -1
		}
		return r
	}, code)
	if len(clean) != TOTPDigits {
		return "", false
	}
	for i := 0; i < len(clean); i++ {
		if clean[i] < '0' || clean[i] > '9' {
			return "", false
		}
	}
	return clean, true
}

// TOTPURI returns the otpauth: URI that authenticator apps read, for
// the account named account at the service named issuer.
func TOTPURI(secret []byte, issuer, account string) string {
	q := url.Values{}
	q.Set("secret", EncodeTOTPSecret(secret))
	q.Set("issuer", issuer)
	q.Set("algorithm", "SHA1")
	q.Set("digits", fmt.Sprint(TOTPDigits))
	q.Set("period", fmt.Sprint(int(TOTPPeriod/time.Second)))
	label := url.PathEscape(issuer) + ":" + url.PathEscape(account)
	return "otpauth://totp/" + label + "?" + q.Encode()
}

// Recovery codes.
const (
	// RecoveryCodes is how many recovery codes are made at once.
	RecoveryCodes = 10
	// recoveryChars is the length of a recovery code without its dash:
	// ten base32 characters, 50 random bits.
	recoveryChars = 10
)

// recoveryEncoding writes recovery codes in lowercase base32, which has
// no characters that are easy to mistake for one another.
var recoveryEncoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// NewRecoveryCodes returns RecoveryCodes new recovery codes, written as
// two groups of five characters joined by a dash, and their hashes as
// HashRecoveryCode makes them, in the same order.
func NewRecoveryCodes() (codes, hashes []string, err error) {
	for range RecoveryCodes {
		raw := make([]byte, 7)
		if _, err := rand.Read(raw); err != nil {
			return nil, nil, fmt.Errorf("making recovery codes: %w", err)
		}
		s := recoveryEncoding.EncodeToString(raw)[:recoveryChars]
		code := s[:5] + "-" + s[5:]
		codes = append(codes, code)
		hashes = append(hashes, HashRecoveryCode(code))
	}
	return codes, hashes, nil
}

// NormalizeRecoveryCode returns code as NewRecoveryCodes writes it,
// whatever its letter case, spaces and dashes, and reports whether it
// has the form of a recovery code.
func NormalizeRecoveryCode(code string) (string, bool) {
	clean := strings.Map(func(r rune) rune {
		switch {
		case r == ' ' || r == '-' || r == ' ':
			return -1
		case r >= 'A' && r <= 'Z':
			return r + ('a' - 'A')
		}
		return r
	}, code)
	if len(clean) != recoveryChars {
		return "", false
	}
	for i := 0; i < len(clean); i++ {
		if c := clean[i]; (c < 'a' || c > 'z') && (c < '2' || c > '7') {
			return "", false
		}
	}
	return clean[:5] + "-" + clean[5:], true
}

// HashRecoveryCode returns the hash of a recovery code, normalized, as
// the state file keeps it. A recovery code holds 50 random bits, so a
// plain SHA-256 is enough to keep it from being read back.
func HashRecoveryCode(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

// MatchRecoveryCode returns the index in hashes of the hash of code,
// comparing every hash in constant time, or -1.
func MatchRecoveryCode(hashes []string, code string) int {
	h := []byte(HashRecoveryCode(code))
	found := -1
	for i, candidate := range hashes {
		if subtle.ConstantTimeCompare([]byte(candidate), h) == 1 && found < 0 {
			found = i
		}
	}
	return found
}
