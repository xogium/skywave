// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/xogium/skywave/internal/observe"
)

// authTimeout bounds the wait for a free password verification in
// Authenticate.
const authTimeout = 10 * time.Second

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

// Authenticate checks r's Basic credentials against user and the
// password hash h, as CheckBasic does, waiting at most 10 seconds for a
// free verification, and logs a refusal to log at warning level with
// id. subject names what is being authenticated, such as "A source", and
// starts each log message.
func (v *Verifier) Authenticate(r *http.Request, user string, h *Hash, log *slog.Logger, subject string, id observe.MessageID) bool {
	ctx, cancel := context.WithTimeout(r.Context(), authTimeout)
	defer cancel()
	err := v.CheckBasic(ctx, r, user, h)
	switch {
	case err == nil:
		return true
	case errors.Is(err, ErrNoCredentials):
		log.Warn(subject+" sent no user name and password, so it was refused.", id.Attr())
	case errors.Is(err, ErrWrongCredentials):
		log.Warn(subject+" gave a wrong user name or password, so it was refused.", id.Attr())
	default:
		log.Warn(subject+" was refused because its password could not be checked in time.", id.Attr(), "error", err)
	}
	return false
}
