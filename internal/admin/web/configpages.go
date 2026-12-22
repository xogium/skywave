// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/configfile"
	"github.com/xogium/skywave/internal/observe"
)

// Paths of the configuration pages, for the administrator. All but the
// first take the table in the query string, as table and, for one of an
// array, index.
const (
	ConfigPath       = "/admin/config"
	ConfigEditPath   = "/admin/config/edit"
	ConfigAddPath    = "/admin/config/add"
	ConfigRemovePath = "/admin/config/remove"
)

const (
	// maxConfigForm is the largest form body of the configuration pages.
	maxConfigForm = 256 << 10
	// maxNewPassword is the longest new password accepted, in bytes, as
	// skywave hash-password does.
	maxNewPassword = 1024
)

// Names of the form fields that are not settings.
const (
	versionField  = "version"
	confirmField  = "confirm"
	backField     = "back"
	passwordField = "password"
)

// configAccess is what the configuration pages work with.
type configAccess struct {
	// file changes the configuration file, or is nil when the server has
	// none.
	file *configfile.Editor
	// editing is set while the administrator may change the file.
	editing atomic.Bool
	// hashing lets one new password be hashed at a time, with hashParams.
	hashing    sync.Mutex
	hashParams auth.Params
}

// SetEditing sets whether the administrator may change the configuration
// on the pages, as admin.edit_config says. The server calls it at start
// and on every reload.
func (h *Handler) SetEditing(on bool) { h.config.editing.Store(on) }

// readOnly returns why the configuration cannot be changed here, in full
// sentences, or an empty string when it can.
func (h *Handler) readOnly() string {
	if !h.config.editing.Load() {
		return "Changing the configuration here is turned off. To turn it on, set edit_config = true in the [admin] table of the configuration file and reload; docs/web-admin.md describes what else that needs."
	}
	if err := h.config.file.Writable(); err != nil {
		return fmt.Sprintf("The configuration cannot be changed here, because Skywave may not write to the directory of its configuration file: %v. docs/web-admin.md says how to allow it.", err)
	}
	return ""
}

// configRequest is a request to one of the configuration pages.
type configRequest struct {
	who   api.Identity
	token string
	snap  *configfile.Snapshot
}

// configRequest checks the method and that the administrator is signed
// in, and reads the configuration file, or answers and reports false.
func (h *Handler) configRequest(w http.ResponseWriter, r *http.Request, methods ...string) (configRequest, bool) {
	var c configRequest
	if !h.allow(w, r, methods...) {
		return c, false
	}
	var ok bool
	if c.who, c.token, ok = h.signedIn(w, r); !ok {
		return c, false
	}
	if !c.who.Admin() {
		h.problem(w, r, &c.who, http.StatusForbidden, "Administrator only", "Only the administrator can see the configuration; you are signed in as the source user of "+c.who.Mount+".")
		return c, false
	}
	if h.config.file == nil {
		h.problem(w, r, &c.who, http.StatusNotFound, "No configuration file", "This server was started without a configuration file.")
		return c, false
	}
	var err error
	if c.snap, err = h.config.file.Load(); err != nil {
		h.problem(w, r, &c.who, http.StatusConflict, "Configuration not readable",
			fmt.Sprintf("The configuration file has to be corrected by hand before it can be shown here. %v", err))
		return c, false
	}
	return c, true
}

// configOverview is the content of the configuration's first page.
type configOverview struct {
	// Path is the configuration file.
	Path string
	// ReadOnly says why nothing can be changed, or is empty.
	ReadOnly string
	Tables   []configList
}

// configList is a table of the configuration, or an array of them.
type configList struct {
	ID, Title string
	Array     bool
	// Add names one table of the array, in "Add a ..."; AddURL is where.
	Add, AddURL string
	// Items are the tables, or the one table when Array is false.
	Items []configItem
}

// configItem is one table, with the links to its pages.
type configItem struct {
	// Name names the table after "Change", and Of after "Advanced
	// settings of".
	Name, Of                        string
	EditURL, AdvancedURL, RemoveURL string
}

// configURL returns the address of a configuration page for the table t,
// with index for one of an array.
func configURL(path string, t configTable, index int, l level) string {
	u := path + "?table=" + escapeQuery(t.name)
	if index > 0 {
		u += "&index=" + strconv.Itoa(index)
	}
	if l == advanced {
		u += "&level=advanced"
	}
	return u
}

// ServeConfig answers GET /admin/config with what the configuration
// holds and links to change it.
func (h *Handler) ServeConfig(w http.ResponseWriter, r *http.Request) {
	c, ok := h.configRequest(w, r, http.MethodGet, http.MethodHead)
	if !ok {
		return
	}
	data := configOverview{Path: h.config.file.Path(), ReadOnly: h.readOnly()}
	for i, t := range configTables {
		l := configList{ID: "t-" + strconv.Itoa(i+1), Title: t.title, Array: t.array()}
		hasAdvanced := len(keysOn(t, advanced)) > 0
		item := func(name, of string, index int) configItem {
			it := configItem{Name: name, Of: of, EditURL: configURL(ConfigEditPath, t, index, basic)}
			if hasAdvanced {
				it.AdvancedURL = configURL(ConfigEditPath, t, index, advanced)
			}
			if index > 0 && data.ReadOnly == "" {
				it.RemoveURL = configURL(ConfigRemovePath, t, index, basic)
			}
			return it
		}
		if !t.array() {
			l.Items = []configItem{item(t.change, t.of, 0)}
		} else {
			l.Title, l.Add = t.many, t.one
			if data.ReadOnly == "" {
				l.AddURL = configURL(ConfigAddPath, t, 0, basic)
			}
			for n := 1; n <= c.snap.Document.Count(t.name); n++ {
				e := &configEdit{doc: c.snap.Document, table: t, index: n}
				l.Items = append(l.Items, item(e.name(), e.name(), n))
			}
		}
		data.Tables = append(data.Tables, l)
	}
	h.render(w, r, http.StatusOK, "config", view{Title: "Configuration", Who: &c.who, Here: ConfigPath, Flash: h.sessions.takeFlash(c.token), Data: data})
}

// configForm is the content of a page with settings to change.
type configForm struct {
	// Action is the form's address.
	Action string
	// Version names the state of the file the form was made from.
	Version string
	// ReadOnly says why nothing can be changed, or is empty.
	ReadOnly string
	// AdvancedLater is set for a table to add that has advanced settings.
	AdvancedLater bool
	Groups        []formGroup
	// Problems are those not of one field, and Invalid those of fields.
	Problems []string
	Invalid  []formField
	// BasicURL and AdvancedURL lead to the table's other settings.
	BasicURL, AdvancedURL string
}

// configReview is the content of the page that asks before saving.
type configReview struct {
	Action string
	// Detail says what will happen, and Changes lists it.
	Detail  string
	Changes []string
	Hidden  []hiddenField
	// User is the administrator's user name, for password managers.
	User string
	// Error says why the password was not accepted, or is empty.
	Error string
	// Button is the label of the button that saves.
	Button string
	// Danger marks a change that removes something.
	Danger bool
	// Back is set when a button returns to the form, and Cancel is the
	// page to return to without saving.
	Back   bool
	Cancel string
	// done says what was done, once it is.
	done []string
}

// hiddenField is a form field that is not shown.
type hiddenField struct{ Name, Value string }

// tableAsked returns the edit of the table r's query names, or answers
// and reports false. With adding, it is a new table of an array.
func (h *Handler) tableAsked(w http.ResponseWriter, r *http.Request, c configRequest, adding bool) (*configEdit, level, bool) {
	q := r.URL.Query()
	t, ok := configTableNamed(q.Get("table"))
	if !ok || adding && !t.array() {
		h.problem(w, r, &c.who, http.StatusNotFound, "No such settings", "The address names no part of the configuration. Choose one from the Configuration page.")
		return nil, basic, false
	}
	l := basic
	if q.Get("level") == "advanced" && !adding {
		l = advanced
	}
	e := &configEdit{doc: c.snap.Document, cfg: c.snap.Config, table: t, keys: keysOn(t, l), hash: h.hashPassword}
	if adding || !t.array() {
		return e, l, true
	}
	if n, err := strconv.Atoi(q.Get("index")); err == nil && n > 0 {
		e.index = n
	} else if path := q.Get("path"); path != "" && t.name == "mount" {
		e.index = 1 + slices.IndexFunc(c.snap.Config.Mounts, func(m config.Mount) bool { return m.Path == path })
	}
	if e.index < 1 || e.index > e.doc.Count(t.name) {
		h.problem(w, r, &c.who, http.StatusNotFound, "Not in the configuration", "The configuration file has no such "+t.one+". It may have been removed meanwhile.")
		return nil, basic, false
	}
	return e, l, true
}

// hashPassword returns the hash to store for a new password. Hashes are
// made one at a time, since each takes as much memory as a check.
func (h *Handler) hashPassword(password string) (string, error) {
	if len(password) > maxNewPassword {
		return "", fmt.Errorf("the new password is longer than %d bytes", maxNewPassword)
	}
	h.config.hashing.Lock()
	defer h.config.hashing.Unlock()
	return auth.HashPassword([]byte(password), h.config.hashParams, rand.Reader)
}

// ServeConfigEdit answers GET /admin/config/edit with the form for a
// table's settings. POST checks what the form sends and asks before
// saving; with confirm=yes and the password, it saves and reloads.
func (h *Handler) ServeConfigEdit(w http.ResponseWriter, r *http.Request) {
	h.serveConfigForm(w, r, false)
}

// ServeConfigAdd answers as ServeConfigEdit does, for a table to add to
// an array.
func (h *Handler) ServeConfigAdd(w http.ResponseWriter, r *http.Request) {
	h.serveConfigForm(w, r, true)
}

// serveConfigForm answers for ServeConfigEdit and ServeConfigAdd.
func (h *Handler) serveConfigForm(w http.ResponseWriter, r *http.Request, adding bool) {
	c, ok := h.configRequest(w, r, http.MethodGet, http.MethodHead, http.MethodPost)
	if !ok {
		return
	}
	e, l, ok := h.tableAsked(w, r, c, adding)
	if !ok {
		return
	}
	title := e.title(l, adding)
	page := configForm{Version: c.snap.Version, AdvancedLater: adding && len(keysOn(e.table, advanced)) > 0, ReadOnly: h.readOnly()}
	path := ConfigEditPath
	if adding {
		path = ConfigAddPath
		added, err := e.doc.Add(e.table.name)
		if err != nil {
			h.problem(w, r, &c.who, http.StatusConflict, "Not possible here", sentence(err))
			return
		}
		e.index = added.Index
		page.Action = configURL(path, e.table, 0, l)
	} else {
		page.Action = configURL(path, e.table, e.index, l)
		switch {
		case l == advanced:
			page.BasicURL = configURL(path, e.table, e.index, basic)
		case len(keysOn(e.table, advanced)) > 0:
			page.AdvancedURL = configURL(path, e.table, e.index, advanced)
		}
	}
	show := func(status int, form url.Values, problems map[string]string) {
		title := title
		if status != http.StatusOK {
			title = "Not saved: " + title
		}
		page.Groups = e.groups(form, problems)
		for _, g := range page.Groups {
			for _, f := range g.Fields {
				if f.Error != "" {
					page.Invalid = append(page.Invalid, f)
				}
			}
		}
		h.render(w, r, status, "configform", view{Title: title, Who: &c.who, Data: page})
	}
	if r.Method != http.MethodPost {
		var form url.Values
		if path := r.URL.Query().Get("path"); adding && path != "" {
			form = url.Values{"mount.path": {path}}
		}
		show(http.StatusOK, form, nil)
		return
	}

	if !h.configPost(w, r, c, page.ReadOnly) {
		return
	}
	form := r.PostForm
	if form.Get(backField) == "yes" {
		show(http.StatusOK, form, nil)
		return
	}
	original := *e
	if original.doc, ok = h.reparse(w, r, c, e.doc); !ok {
		return
	}
	// invalid shows the form again with what was sent, and what the
	// file gives now taken from the document before the changes.
	invalid := func(problems map[string]string, rest []string) {
		e, page.Problems = &original, rest
		show(http.StatusUnprocessableEntity, form, problems)
	}
	changes, problems, err := e.apply(form)
	if err != nil {
		invalid(nil, []string{sentence(err)})
		return
	}
	if len(problems) > 0 {
		invalid(problems, nil)
		return
	}
	if len(changes) == 0 && !adding {
		invalid(nil, []string{"You changed none of these settings, so there is nothing to save."})
		return
	}
	// changed is the table as changed; invalid puts the original in e.
	changed := e
	// refused shows the form again when there are problems.
	refused := func(found []config.Problem) bool {
		byKey, rest := changed.sortProblems(found)
		if len(byKey)+len(rest) == 0 {
			return false
		}
		invalid(byKey, rest)
		return true
	}
	if refused(h.config.file.CheckValues(e.doc)) {
		return
	}

	review := configReview{Action: page.Action, Detail: "These settings will change:", User: c.who.User, Button: "Save and use now", Back: true, Cancel: ConfigPath}
	question := "Save " + lowerFirst(title) + "?"
	if adding {
		question = title + "?"
		review.Detail = fmt.Sprintf("A new %s will be added with these settings:", e.table.one)
	}
	keys := make([]string, 0, len(changes))
	for _, ch := range changes {
		review.Changes = append(review.Changes, ch.Text)
		keys = append(keys, ch.Key)
	}
	review.Hidden, review.done = e.hidden(form), review.Changes
	h.finishConfig(w, r, c, e, review, question, keys, refused)
}

// reparse returns a copy of doc, or answers and reports false.
func (h *Handler) reparse(w http.ResponseWriter, r *http.Request, c configRequest, doc *configfile.Document) (*configfile.Document, bool) {
	out, err := configfile.Parse(doc.Bytes())
	if err != nil {
		h.problem(w, r, &c.who, http.StatusConflict, "Configuration not readable", sentence(err))
		return nil, false
	}
	return out, true
}

// configPost reads the form of a POST to a configuration page and checks
// that it may change the file, or answers and reports false. readOnly is
// why it may not, if so.
func (h *Handler) configPost(w http.ResponseWriter, r *http.Request, c configRequest, readOnly string) bool {
	if readOnly != "" {
		h.problem(w, r, &c.who, http.StatusForbidden, "Not changed", readOnly)
		return false
	}
	if !h.readFormUpTo(w, r, &c.who, maxConfigForm) {
		return false
	}
	if r.PostForm.Get(versionField) != c.snap.Version {
		h.done(w, r, c.token, &flash{Error: true, Text: fileChanged}, ConfigPath)
		return false
	}
	return true
}

// fileChanged says that the file is not the one a form was made from.
const fileChanged = "The configuration file was changed meanwhile, so nothing was saved. Open the settings again to see them as they are now."

// ServeConfigRemove answers GET /admin/config/remove with a page that
// asks before removing a table of an array, and POST, with the password,
// by removing it and reloading.
func (h *Handler) ServeConfigRemove(w http.ResponseWriter, r *http.Request) {
	c, ok := h.configRequest(w, r, http.MethodGet, http.MethodHead, http.MethodPost)
	if !ok {
		return
	}
	e, _, ok := h.tableAsked(w, r, c, false)
	if !ok {
		return
	}
	if e.index == 0 {
		h.problem(w, r, &c.who, http.StatusNotFound, "No such settings", "The address names nothing that can be removed. Choose it from the Configuration page.")
		return
	}
	readOnly := h.readOnly()
	if r.Method == http.MethodPost {
		if !h.configPost(w, r, c, readOnly) {
			return
		}
	} else if readOnly != "" {
		h.problem(w, r, &c.who, http.StatusForbidden, "Not changed", readOnly)
		return
	}
	what := e.table.one + " " + e.name()
	review := configReview{
		Action: configURL(ConfigRemovePath, e.table, e.index, basic), User: c.who.User, Button: "Remove the " + e.table.one, Danger: true, Cancel: ConfigPath,
		Detail: "The " + what + " and all its settings will be removed from the configuration, with the comments directly above and below it.",
		Hidden: []hiddenField{{versionField, c.snap.Version}},
	}
	review.done = []string{"The " + what + " is removed."}
	if e.table.name == "mount" {
		review.Changes = e.removalEffects()
	}
	table := configfile.Table{Name: e.table.name, Index: e.index}
	if err := e.doc.Remove(table); err != nil {
		h.problem(w, r, &c.who, http.StatusConflict, "Not possible here", sentence(err))
		return
	}
	refused := func(found []config.Problem) bool {
		if len(found) == 0 {
			return false
		}
		_, rest := (&configEdit{}).sortProblems(found)
		h.problem(w, r, &c.who, http.StatusConflict, "Not possible", "The "+what+" cannot be removed, because the configuration would then have problems. "+strings.Join(rest, " "))
		return true
	}
	if refused(h.config.file.CheckValues(e.doc)) {
		return
	}
	h.finishConfig(w, r, c, e, review, "Remove the "+what+"?", []string{table.String()}, refused)
}

// removalEffects says what removing the mount does besides.
func (e *configEdit) removalEffects() []string {
	out := []string{"A source that is streaming to it stays connected until it leaves."}
	path := e.name()
	for _, m := range e.cfg.Mounts {
		if m.Fallback == path {
			out = append(out, fmt.Sprintf("%s still names it as its fallback mount.", m.Path))
		}
	}
	return out
}

// finishConfig saves the changed document when the form confirms it with
// the administrator's password, and otherwise shows review, the page that
// asks for it. keys names what changed, for the log. The files the
// configuration names are looked at only after the password was right,
// since what is wrong with them says what they hold; refused answers when
// they have problems, and reports whether it did.
func (h *Handler) finishConfig(w http.ResponseWriter, r *http.Request, c configRequest, e *configEdit, review configReview, title string, keys []string, refused func([]config.Problem) bool) {
	ask := func(status int) {
		h.render(w, r, status, "configreview", view{Title: title, Who: &c.who, Data: review})
	}
	if r.Method != http.MethodPost || r.PostForm.Get(confirmField) != "yes" {
		ask(http.StatusOK)
		return
	}
	if wrong := h.svc.ConfirmAdmin(r, c.who, r.PostForm.Get(passwordField)); wrong != nil {
		wrong.SetHeaders(w.Header())
		w.Header().Del("WWW-Authenticate") // The form, not the browser's dialog, asks again.
		review.Error = wrong.Message
		if wrong.Status == http.StatusUnauthorized {
			review.Error = "The password is wrong."
		}
		ask(wrong.Status)
		return
	}
	if refused(h.config.file.Check(e.doc)) {
		return
	}
	h.done(w, r, c.token, h.saveConfig(r, c, e, review.done, keys), ConfigPath)
}

// errRejected reports that a reload was rejected.
var errRejected = errors.New("the reload was rejected")

// saveConfig writes the changed document and reloads, and returns what
// to tell the administrator.
func (h *Handler) saveConfig(r *http.Request, c configRequest, e *configEdit, changes, keys []string) *flash {
	var done api.Reloaded
	var problems []string
	// A browser that goes away must not leave the file saved and the
	// reload undecided.
	ctx := context.WithoutCancel(r.Context())
	err := h.config.file.Save(c.snap.Version, e.doc, func() error {
		var err error
		done, problems, err = h.svc.Reload(ctx, r.RemoteAddr)
		if err == nil && len(problems) > 0 {
			err = errRejected
		}
		return err
	})
	var restore *configfile.RestoreError
	if errors.As(err, &restore) {
		h.log.Error("A configuration that Skywave did not accept is still in its file, because the old one could not be put back.",
			append(logWho(c.who, r), observe.ID("SW-CONFIG-NOT-RESTORED"), "config", h.config.file.Path(), "error", restore.Err)...)
		return &flash{Error: true, Text: "The change was not accepted, and the configuration file could not be put back as it was. Correct the file by hand before Skywave restarts. These problems were found:",
			Items: append(problems, sentence(restore))}
	}
	switch {
	case err == nil:
		h.log.Info("The configuration was changed in the web admin.", append(logWho(c.who, r), "config", h.config.file.Path(), "changed", keys)...)
		text := "The configuration was saved and is in use."
		if len(done.BufferPending) > 0 || len(done.RestartPending) > 0 {
			text = "The configuration was saved and is in use, except for what this list says is waiting:"
		}
		return &flash{Text: text, Items: append(slices.Clone(changes), reloadEffects(done)...)}
	case errors.Is(err, configfile.ErrChanged):
		return &flash{Error: true, Text: fileChanged}
	case errors.Is(err, errRejected):
		return &flash{Error: true, Text: "The change was not accepted, so the configuration file is as it was before. These problems were found:", Items: problems}
	}
	h.log.Warn("The configuration could not be changed in the web admin.",
		append(logWho(c.who, r), observe.ID("SW-CONFIG-SAVE-FAILED"), "config", h.config.file.Path(), "error", err)...)
	return &flash{Error: true, Text: "The configuration was not changed. " + sentence(err)}
}

// hidden returns the fields that carry form through the page that asks
// before saving.
func (e *configEdit) hidden(form url.Values) []hiddenField {
	out := []hiddenField{{versionField, form.Get(versionField)}}
	names := make(map[string]bool)
	for _, k := range e.keys {
		if secret(k) {
			names[k.Path+hashSuffix], names[k.Path+clearSuffix] = true, true
		} else {
			names[k.Path] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		if form.Has(name) {
			out = append(out, hiddenField{name, form.Get(name)})
		}
	}
	return out
}

// title returns the heading of the table's form.
func (e *configEdit) title(l level, adding bool) string {
	title := e.table.title
	switch {
	case adding:
		return "Add " + article(e.table.one)
	case e.name() != "":
		title += " " + e.name()
	}
	if l == advanced {
		return title + ", advanced settings"
	}
	return title
}

// article returns noun with "a" or "an" before it.
func article(noun string) string {
	if strings.ContainsRune("aeiouS", rune(noun[0])) {
		return "an " + noun
	}
	return "a " + noun
}

// lowerFirst returns s with its first letter in lower case, unless it
// starts an abbreviation.
func lowerFirst(s string) string {
	if len(s) > 1 && s[1] >= 'A' && s[1] <= 'Z' {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// sentence returns err's message as a sentence.
func sentence(err error) string {
	msg := strings.TrimSuffix(err.Error(), ".")
	if msg == "" {
		return msg
	}
	return strings.ToUpper(msg[:1]) + msg[1:] + "."
}
