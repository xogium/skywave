// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

// rfc6238Secret is the SHA-1 seed of RFC 6238 appendix B: the ASCII
// digits 1234567890 repeated to 20 bytes.
var rfc6238Secret = []byte("12345678901234567890")

func TestTOTPCodeMatchesRFC6238(t *testing.T) {
	// Appendix B gives eight digits; the last six are what a six-digit
	// code is, since both are the same value modulo a power of ten.
	vectors := []struct {
		unix  int64
		eight string
	}{
		{59, "94287082"},
		{1111111109, "07081804"},
		{1111111111, "14050471"},
		{1234567890, "89005924"},
		{2000000000, "69279037"},
		{20000000000, "65353130"},
	}
	for _, v := range vectors {
		got := TOTPCode(rfc6238Secret, TOTPStep(time.Unix(v.unix, 0)))
		if want := v.eight[2:]; got != want {
			t.Errorf("TOTPCode at %d = %s, want %s", v.unix, got, want)
		}
	}
}

func TestCheckTOTP(t *testing.T) {
	now := time.Unix(1234567890, 0)
	cur := TOTPStep(now)
	code := TOTPCode(rfc6238Secret, cur)

	step, ok := CheckTOTP(rfc6238Secret, code, now, 0)
	if !ok || step != cur {
		t.Fatalf("CheckTOTP of the current code = %d, %v; want %d, true", step, ok, cur)
	}
	if _, ok := CheckTOTP(rfc6238Secret, code, now, cur); ok {
		t.Error("a code was accepted a second time")
	}
	prev := TOTPCode(rfc6238Secret, cur-1)
	if step, ok := CheckTOTP(rfc6238Secret, prev, now, 0); !ok || step != cur-1 {
		t.Errorf("the previous step's code = %d, %v; want %d, true", step, ok, cur-1)
	}
	if _, ok := CheckTOTP(rfc6238Secret, TOTPCode(rfc6238Secret, cur-2), now, 0); ok {
		t.Error("a code two steps old was accepted")
	}
	if _, ok := CheckTOTP(rfc6238Secret, TOTPCode(rfc6238Secret, cur+2), now, 0); ok {
		t.Error("a code two steps ahead was accepted")
	}
	if _, ok := CheckTOTP(rfc6238Secret, "12345", now, 0); ok {
		t.Error("a five-digit code was accepted")
	}
}

func TestNormalizeTOTPCode(t *testing.T) {
	for in, want := range map[string]string{"123456": "123456", "123 456": "123456", " 123-456 ": "123456", "123 456": "123456"} {
		if got, ok := NormalizeTOTPCode(in); !ok || got != want {
			t.Errorf("NormalizeTOTPCode(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "12345", "1234567", "12345a", "１２３４５６"} {
		if got, ok := NormalizeTOTPCode(in); ok {
			t.Errorf("NormalizeTOTPCode(%q) = %q, accepted", in, got)
		}
	}
}

func TestTOTPSecretRoundTrip(t *testing.T) {
	secret, err := NewTOTPSecret()
	if err != nil {
		t.Fatal(err)
	}
	if len(secret) != TOTPSecretBytes {
		t.Fatalf("secret is %d bytes", len(secret))
	}
	enc := EncodeTOTPSecret(secret)
	if strings.Contains(enc, "=") {
		t.Errorf("encoded secret %q has padding", enc)
	}
	back, err := DecodeTOTPSecret(strings.ToLower(enc))
	if err != nil || string(back) != string(secret) {
		t.Fatalf("DecodeTOTPSecret = %x, %v", back, err)
	}
	if _, err := DecodeTOTPSecret("AAAA"); err == nil {
		t.Error("a short secret was accepted")
	}
	if _, err := DecodeTOTPSecret("not base32!"); err == nil {
		t.Error("a secret that is not base32 was accepted")
	}
}

func TestTOTPURI(t *testing.T) {
	uri := TOTPURI(rfc6238Secret, "Skywave example.com", "admin")
	u, err := url.Parse(uri)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "otpauth" || u.Host != "totp" {
		t.Errorf("URI %q has scheme %q and host %q", uri, u.Scheme, u.Host)
	}
	if u.Path != "/Skywave example.com:admin" {
		t.Errorf("label = %q", u.Path)
	}
	q := u.Query()
	if q.Get("secret") != EncodeTOTPSecret(rfc6238Secret) || q.Get("issuer") != "Skywave example.com" || q.Get("digits") != "6" || q.Get("period") != "30" || q.Get("algorithm") != "SHA1" {
		t.Errorf("query = %v", q)
	}
}

func TestRecoveryCodes(t *testing.T) {
	codes, hashes, err := NewRecoveryCodes()
	if err != nil {
		t.Fatal(err)
	}
	if len(codes) != RecoveryCodes || len(hashes) != RecoveryCodes {
		t.Fatalf("got %d codes and %d hashes", len(codes), len(hashes))
	}
	seen := map[string]bool{}
	for i, c := range codes {
		if n, ok := NormalizeRecoveryCode(c); !ok || n != c {
			t.Errorf("code %q does not normalize to itself: %q, %v", c, n, ok)
		}
		if seen[c] {
			t.Errorf("code %q appears twice", c)
		}
		seen[c] = true
		if MatchRecoveryCode(hashes, c) != i {
			t.Errorf("code %d does not match its own hash", i)
		}
	}
	typed := strings.ToUpper(strings.ReplaceAll(codes[3], "-", " "))
	n, ok := NormalizeRecoveryCode(typed)
	if !ok || MatchRecoveryCode(hashes, n) != 3 {
		t.Errorf("code typed as %q did not match", typed)
	}
	if MatchRecoveryCode(hashes, "aaaaa-aaaaa") != -1 {
		t.Error("an unknown code matched")
	}
	for _, bad := range []string{"", "abcde-fghi", "abcde-fghij1", "abcde-fgh0j", "abcde-fgh8j"} {
		if _, ok := NormalizeRecoveryCode(bad); ok {
			t.Errorf("NormalizeRecoveryCode(%q) accepted it", bad)
		}
	}
}

func FuzzNormalizeTOTPCode(f *testing.F) {
	for _, s := range []string{"123456", "123 456", "12-34-56", "", "abcdef", " "} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got, ok := NormalizeTOTPCode(s)
		if !ok {
			return
		}
		if len(got) != TOTPDigits {
			t.Fatalf("accepted %q as %q", s, got)
		}
		for i := 0; i < len(got); i++ {
			if got[i] < '0' || got[i] > '9' {
				t.Fatalf("accepted %q as %q", s, got)
			}
		}
	})
}

func FuzzNormalizeRecoveryCode(f *testing.F) {
	for _, s := range []string{"abcde-fghij", "ABCDE FGHIJ", "abcdefghij", "", "0oO1lI", "a b"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got, ok := NormalizeRecoveryCode(s)
		if !ok {
			return
		}
		again, ok2 := NormalizeRecoveryCode(got)
		if !ok2 || again != got || len(got) != recoveryChars+1 || got[5] != '-' {
			t.Fatalf("accepted %q as %q, which normalizes to %q, %v", s, got, again, ok2)
		}
	})
}

func FuzzDecodeTOTPSecret(f *testing.F) {
	for _, s := range []string{"GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ", "", "a", "====", "gezdgnbvgy"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		secret, err := DecodeTOTPSecret(s)
		if err != nil {
			return
		}
		if len(secret) < 10 {
			t.Fatalf("accepted a secret of %d bytes", len(secret))
		}
		_ = TOTPCode(secret, 1)
	})
}
