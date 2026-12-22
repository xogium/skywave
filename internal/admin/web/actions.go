// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/mount"
)

// Paths of the web admin's actions. Each takes POST, with the mount in
// the query string where it acts on one.
const (
	KickPath       = "/admin/mount/kick"
	KillSourcePath = "/admin/mount/kill-source"
	MidrollPath    = "/admin/mount/midroll"
	MovePath       = "/admin/mount/move"
	MetadataPath   = "/admin/mount/metadata"
	ReloadPath     = "/admin/reload"
)

// maxActionForm is the largest form body of an action other than a
// metadata update.
const maxActionForm = 16 << 10

// confirmation is the content of a page that asks before an action.
type confirmation struct {
	// Question is the page's title; Detail says what will happen.
	Detail string
	// Action is the form's address, and Fields its hidden fields
	// besides confirm=yes.
	Action string
	Fields map[string]string
	// Password is set when the form asks for the user's password, and
	// Error says why the last try failed.
	Password bool
	Error    string
	// Code is set when the form also asks for a TOTP or recovery code,
	// and CodeWrong when it is the code that Error is about.
	Code      bool
	CodeWrong bool
	// Button is the label of the button that confirms.
	Button string
	// Back is the page to return to without acting.
	Back string
}

// action checks a request to an action that may act on the mount its
// query names: the method, the session, and that the signed-in user may
// manage the mount, or for adminOnly that it is the administrator. It
// returns who, the session token and the mount, nil for an action on no
// mount, or answers and reports false.
func (h *Handler) action(w http.ResponseWriter, r *http.Request, onMount, adminOnly bool) (api.Identity, string, *mount.Mount, bool) {
	if !h.allow(w, r, http.MethodPost) {
		return api.Identity{}, "", nil, false
	}
	who, token, ok := h.signedIn(w, r)
	if !ok {
		return who, "", nil, false
	}
	if adminOnly && !who.Admin() {
		h.problem(w, r, &who, http.StatusForbidden, "Administrator only", "Only the administrator can do this; you are signed in as the source user of "+who.Mount+".")
		return who, "", nil, false
	}
	if !onMount {
		return who, token, nil, true
	}
	path := r.URL.Query().Get("mount")
	if !who.May(path) {
		h.problem(w, r, &who, http.StatusForbidden, "Not your mount",
			fmt.Sprintf("You are signed in as the source user of %s, so you can act only on that mount.", who.Mount))
		return who, "", nil, false
	}
	m := h.svc.Mount(path)
	if m == nil {
		h.problem(w, r, &who, http.StatusNotFound, "No such mount", fmt.Sprintf("There is no mount at %s.", path))
		return who, "", nil, false
	}
	return who, token, m, true
}

// readForm reads a small form-encoded action body, or answers and
// reports false.
func (h *Handler) readForm(w http.ResponseWriter, r *http.Request, who *api.Identity) bool {
	return h.readFormUpTo(w, r, who, maxActionForm)
}

// readFormUpTo is readForm for a body of at most limit bytes.
func (h *Handler) readFormUpTo(w http.ResponseWriter, r *http.Request, who *api.Identity, limit int64) bool {
	h.svc.LimitBody(w, r, limit)
	if err := r.ParseForm(); err != nil {
		if api.IsBodyTimeout(err) {
			w.Header().Set("Connection", "close")
			h.problem(w, r, who, http.StatusRequestTimeout, "Form timed out", "The form was not sent in time. Go back and try again.")
			return false
		}
		h.problem(w, r, who, http.StatusBadRequest, "Form not readable", fmt.Sprintf("The form could not be read: %v.", err))
		return false
	}
	return true
}

// done keeps f for the session's next page and redirects to back,
// which is IndexPath or a mount's page from mountURL.
func (h *Handler) done(w http.ResponseWriter, r *http.Request, token string, f *flash, back string) {
	h.sessions.setFlash(token, f)
	http.Redirect(w, r, back, http.StatusSeeOther) //nolint:gosec // back starts with /admin/ and holds only an escaped mount path after it.
}

// confirm answers with a page that asks before an action.
func (h *Handler) confirm(w http.ResponseWriter, r *http.Request, who *api.Identity, title string, c confirmation) {
	h.render(w, r, http.StatusOK, "confirm", view{Title: title, Who: who, Data: c})
}

// remoteHost returns the host part of a host:port address.
func remoteHost(addr string) string {
	if i := strings.LastIndexByte(addr, ':'); i > 0 {
		return strings.Trim(addr[:i], "[]")
	}
	return addr
}

// ServeKick answers POST /admin/mount/kick?mount=... with the form field
// id: without confirm=yes it asks whether to disconnect that listener,
// with it it disconnects the listener and returns to the mount's page.
func (h *Handler) ServeKick(w http.ResponseWriter, r *http.Request) {
	who, token, m, ok := h.action(w, r, true, false)
	if !ok || !h.readForm(w, r, &who) {
		return
	}
	back := mountURL(m.Path())
	id, err := strconv.ParseUint(r.PostForm.Get("id"), 10, 64)
	if err != nil {
		h.done(w, r, token, &flash{Error: true, Text: "No listener was named, so none was disconnected."}, back)
		return
	}
	if r.PostForm.Get("confirm") != "yes" {
		var found *api.Listener
		for _, l := range h.svc.Listeners(m) {
			if l.ID == id {
				found = &l
				break
			}
		}
		if found == nil {
			h.done(w, r, token, &flash{Error: true, Text: fmt.Sprintf("Listener %d is no longer connected to %s.", id, m.Path())}, back)
			return
		}
		player := found.UserAgent
		if player == "" {
			player = "a player that gave no name"
		}
		h.confirm(w, r, &who, fmt.Sprintf("Disconnect listener %d?", id), confirmation{
			Detail: fmt.Sprintf("Listener %d, at %s with %s, will be disconnected from %s. Many players connect again on their own.", id, remoteHost(found.Remote), player, m.Path()),
			Action: KickPath + "?mount=" + escapeQuery(m.Path()), Fields: map[string]string{"id": strconv.FormatUint(id, 10)},
			Button: fmt.Sprintf("Disconnect listener %d", id), Back: back,
		})
		return
	}
	if !h.svc.Kick(m, id, r.RemoteAddr) {
		h.done(w, r, token, &flash{Error: true, Text: fmt.Sprintf("Listener %d is no longer connected to %s.", id, m.Path())}, back)
		return
	}
	h.done(w, r, token, &flash{Text: fmt.Sprintf("Listener %d was disconnected from %s.", id, m.Path())}, back)
}

// ServeKillSource answers POST /admin/mount/kill-source?mount=...:
// without confirm=yes it asks whether to disconnect the mount's source,
// with it it disconnects the source and returns to the mount's page.
func (h *Handler) ServeKillSource(w http.ResponseWriter, r *http.Request) {
	who, token, m, ok := h.action(w, r, true, false)
	if !ok || !h.readForm(w, r, &who) {
		return
	}
	back := mountURL(m.Path())
	if r.PostForm.Get("confirm") != "yes" {
		st := h.svc.Describe(m)
		if st.Source == nil {
			h.done(w, r, token, &flash{Error: true, Text: fmt.Sprintf("The mount %s has no source.", m.Path())}, back)
			return
		}
		detail := fmt.Sprintf("The source of %s, at %s, will be disconnected. A source that reconnects on its own will come back.", m.Path(), remoteHost(st.Source.Remote))
		switch {
		case st.Fallback != "" && st.FallbackFile != "":
			detail += fmt.Sprintf(" Until then, listeners hear the fallback %s if it is playing, or else the file %s.", st.Fallback, st.FallbackFile)
		case st.Fallback != "":
			detail += fmt.Sprintf(" Until then, listeners hear the fallback %s if it is playing.", st.Fallback)
		case st.FallbackFile != "":
			detail += fmt.Sprintf(" Until then, listeners hear the file %s.", st.FallbackFile)
		}
		h.confirm(w, r, &who, "Disconnect the source of "+m.Path()+"?", confirmation{
			Detail: detail, Action: KillSourcePath + "?mount=" + escapeQuery(m.Path()), Button: "Disconnect the source", Back: back,
		})
		return
	}
	if !h.svc.KillSource(m, r.RemoteAddr) {
		h.done(w, r, token, &flash{Error: true, Text: fmt.Sprintf("The mount %s has no source.", m.Path())}, back)
		return
	}
	h.done(w, r, token, &flash{Text: fmt.Sprintf("The source of %s was disconnected.", m.Path())}, back)
}

// ServeMidroll answers POST /admin/mount/midroll?mount=... by playing the
// mount's next mid-roll file and returning to the mount's page.
func (h *Handler) ServeMidroll(w http.ResponseWriter, r *http.Request) {
	who, token, m, ok := h.action(w, r, true, false)
	if !ok || !h.readForm(w, r, &who) {
		return
	}
	message, started := h.svc.PlayMidroll(m, r.RemoteAddr)
	h.done(w, r, token, &flash{Error: !started, Text: message}, mountURL(m.Path()))
}

// ServeMove answers POST /admin/mount/move?mount=... with the form field
// destination, for the administrator, by moving the mount's listeners
// to the destination and returning to the mount's page.
func (h *Handler) ServeMove(w http.ResponseWriter, r *http.Request) {
	who, token, m, ok := h.action(w, r, true, true)
	if !ok || !h.readForm(w, r, &who) {
		return
	}
	back := mountURL(m.Path())
	dest := r.PostForm.Get("destination")
	res, _, refusal := h.svc.MoveTo(m, dest)
	if refusal != "" {
		h.done(w, r, token, &flash{Error: true, Text: refusal}, back)
		return
	}
	text := fmt.Sprintf("%s moved from %s to %s.", plural(int64(res.Moved), "listener was", "listeners were"), m.Path(), dest)
	f := &flash{Text: text}
	if res.Stayed > 0 {
		f.Items = append(f.Items, fmt.Sprintf("%s, because %s reached its max_listeners.", plural(int64(res.Stayed), "listener stayed", "listeners stayed"), dest))
	}
	if res.StayedHLS > 0 {
		f.Items = append(f.Items, fmt.Sprintf("%s, because an HLS session cannot switch mounts.", plural(int64(res.StayedHLS), "HLS listener stayed", "HLS listeners stayed")))
	}
	h.done(w, r, token, f, back)
}

// ServeMetadata answers POST /admin/mount/metadata?mount=... with a
// multipart or form-encoded body of metadata fields and cover art, by
// setting them as the mount's metadata and returning to its page.
func (h *Handler) ServeMetadata(w http.ResponseWriter, r *http.Request) {
	_, token, m, ok := h.action(w, r, true, false)
	if !ok {
		return
	}
	back := mountURL(m.Path())
	up := h.svc.SetMetadataFromForm(w, r, m)
	form := &typedMetadata{Mount: m.Path(), Values: up.Typed, Wrong: up.Wrong, FileAgain: up.FileSent, Error: up.Reason + up.LeftOut}
	switch {
	case up.Status == 0 && up.LeftOut != "":
		h.done(w, r, token, &flash{Error: true, Text: fmt.Sprintf("The metadata of %s was updated, but its cover art was left out. %s", m.Path(), up.LeftOut), Form: form}, back)
	case up.Status == 0:
		h.done(w, r, token, &flash{Text: fmt.Sprintf("The metadata of %s was updated. Listeners receive it with the next audio.", m.Path())}, back)
	case up.Status == http.StatusRequestTimeout:
		w.Header().Set("Connection", "close")
		h.done(w, r, token, &flash{Error: true, Text: "The form was not sent in time, so the metadata was not updated."}, back)
	default:
		h.done(w, r, token, &flash{Error: true, Text: "The metadata was not updated: " + strings.TrimSuffix(up.Reason, ".") + ".", Form: form}, back)
	}
}

// typedMetadata is what the metadata form of a mount's page holds: nothing,
// or after an update that was refused, or made without its cover art, what
// was typed.
type typedMetadata struct {
	// Mount is the path of the mount it was sent for.
	Mount string
	// Values holds what was typed, by field name.
	Values map[string]string
	// Wrong is the name of the field that Error, a sentence, is about, or
	// empty.
	Wrong, Error string
	// FileAgain is set when a file was chosen, which a browser does not
	// let a page fill in.
	FileAgain bool
}

// Shown reports whether the form holds what was typed.
func (f typedMetadata) Shown() bool { return f.Values != nil }

// ServeReload answers POST /admin/reload, for the administrator, by
// reloading the configuration and returning to the overview, which
// shows what changed or every problem that rejected the reload.
func (h *Handler) ServeReload(w http.ResponseWriter, r *http.Request) {
	_, token, _, ok := h.action(w, r, false, true)
	if !ok {
		return
	}
	done, problems, err := h.svc.Reload(r.Context(), r.RemoteAddr)
	switch {
	case errors.Is(err, api.ErrCannotReload):
		h.done(w, r, token, &flash{Error: true, Text: "This server cannot reload its configuration."}, IndexPath)
	case len(problems) > 0:
		h.done(w, r, token, &flash{Error: true, Text: "The configuration was not reloaded; the running configuration stays in effect. These problems were found:", Items: problems}, IndexPath)
	case err != nil:
		h.done(w, r, token, &flash{Error: true, Text: fmt.Sprintf("The configuration could not be reloaded: %v.", err)}, IndexPath)
	default:
		h.done(w, r, token, &flash{Text: "The configuration was reloaded.", Items: reloadChanges(done)}, IndexPath)
	}
}

// reloadChanges says in sentences what a reload changed, or that it
// changed no mounts or addresses.
func reloadChanges(d api.Reloaded) []string {
	if out := reloadEffects(d); len(out) > 0 {
		return out
	}
	return []string{"No mounts or addresses changed."}
}

// reloadEffects says in sentences what a reload did to mounts and
// addresses.
func reloadEffects(d api.Reloaded) []string {
	var out []string
	for _, c := range []struct {
		label string
		list  []string
	}{
		{"Mounts added", d.MountsAdded}, {"Mounts now listed", d.MountsListed}, {"Mounts removed", d.MountsRemoved},
		{"Mounts keeping their old settings until their source leaves", d.MountsKept}, {"Mounts whose new buffer size waits for their next stream", d.BufferPending},
		{"Mounts without a source whose listeners switched to a changed fallback", d.FallbackSwitched},
		{"Addresses now listened on", d.ListenAdded}, {"Addresses closed", d.ListenRemoved},
		{"Waiting for the next start of Skywave, with the old value in use until then", d.RestartPending},
	} {
		if len(c.list) > 0 {
			out = append(out, c.label+": "+strings.Join(c.list, ", ")+".")
		}
	}
	return out
}

// mountURL returns the address of the page of the mount at path.
func mountURL(path string) string { return MountPagePath + "?mount=" + escapeQuery(path) }
