// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"context"
	"errors"
	"net/http"
)

// Errors CheckBasic returns for credentials that do not match.
var (
	// ErrNoCredentials means the request has no Basic Authorization
	// header.
	ErrNoCredentials = errors.New("the request has no user name and password")
	// ErrWrongCredentials means the user name or the password is wrong.
	ErrWrongCredentials = errors.New("the user name or password is wrong")
)

// CheckBasic checks the HTTP Basic credentials of r against user and
// the password hash h. It returns nil if both match, ErrNoCredentials or
// ErrWrongCredentials if they do not, and Verify's error if the password
// could not be checked before ctx ended. The password is verified even
// when the user name is wrong, so the time a refusal takes does not
// reveal which part was wrong.
func (v *Verifier) CheckBasic(ctx context.Context, r *http.Request, user string, h *Hash) error {
	gotUser, password, ok := r.BasicAuth()
	if !ok {
		return ErrNoCredentials
	}
	match, err := v.Verify(ctx, h, []byte(password))
	if err != nil {
		return err
	}
	if !match || gotUser != user {
		return ErrWrongCredentials
	}
	return nil
}
