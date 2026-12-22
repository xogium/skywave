// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/auth/authtest"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/configfile"
)

// TestSettingsComplete checks that the pages say how to present every
// configuration key, and nothing that is not one.
func TestSettingsComplete(t *testing.T) {
	known := make(map[string]bool)
	for _, k := range config.Keys() {
		known[k.Path] = true
		s, ok := settingFor(k)
		if !ok {
			t.Errorf("settings does not say how to present %s; add it as basic, advanced or fileOnly.", k.Path)
			continue
		}
		if s.level == fileOnly {
			continue
		}
		if s.label == "" || s.group == "" {
			t.Errorf("%s has no label or no group.", k.Path)
		}
		shown := false
		for _, tab := range configTables {
			for _, on := range keysOn(tab, s.level) {
				shown = shown || on.Path == k.Path
			}
		}
		if !shown {
			t.Errorf("%s is on no page; add its table to configTables.", k.Path)
		}
	}
	for path := range settings {
		if !known[path] {
			t.Errorf("settings has %s, which is not a configuration key.", path)
		}
	}
}

// configFixture is a fixture whose configuration can be edited.
type configFixture struct {
	*fixture
	path   string
	text   string
	cookie *http.Cookie
	// problems are what the next reloads are rejected for.
	problems []string
	// waiting is what the next reloads say waits for the next start.
	waiting []string
	reloads int
}

func newConfigFixture(t *testing.T) *configFixture {
	t.Helper()
	c := &configFixture{path: filepath.Join(t.TempDir(), "skywave.toml")}
	c.fixture = newFixtureWith(t, true, func(context.Context) (api.Reloaded, []string, error) {
		c.reloads++
		if len(c.problems) > 0 {
			return api.Reloaded{}, c.problems, nil
		}
		return api.Reloaded{MountsAdded: []string{"/new"}, RestartPending: c.waiting}, nil, nil
	})
	c.text = `# Kept comment.
[mount_defaults]
source_password_hash = "` + authtest.Hash(t, "source-pw") + `"
max_listeners = 40

[[mount]]
path = "/live" # The main one.
stream_name = "Old name"
fallback = "/other"

[[mount]]
path = "/other"
source_password_hash = "` + authtest.Hash(t, "other-pw") + `"
`
	c.write(t, c.text)
	c.h.config.file = configfile.NewEditor(c.path, func(*config.Config) []error { return nil })
	c.h.config.hashParams = auth.Params{Memory: 64, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}
	c.h.SetEditing(true)
	c.cookie = c.signIn(t, "admin", "admin-pw", "")
	return c
}

func (c *configFixture) write(t *testing.T, text string) {
	t.Helper()
	if err := os.WriteFile(c.path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// file returns what the configuration file holds.
func (c *configFixture) file(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(c.path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (c *configFixture) get(t *testing.T, target string, status int) string {
	t.Helper()
	return c.body(t, c.serve(t, http.MethodGet, target, nil, c.cookie), status)
}

func (c *configFixture) post(t *testing.T, target string, form url.Values, status int) string {
	t.Helper()
	return c.body(t, c.serve(t, http.MethodPost, target, form, c.cookie), status)
}

func (c *configFixture) body(t *testing.T, w *httptest.ResponseRecorder, status int) string {
	t.Helper()
	if w.Code != status {
		t.Fatalf("answered %d, want %d:\n%s", w.Code, status, w.Body)
	}
	return html.UnescapeString(w.Body.String())
}

var (
	inputTag  = regexp.MustCompile(`<input[^>]*>`)
	selectTag = regexp.MustCompile(`(?s)<select id="[^"]*" name="([^"]*)".*?</select>`)
	chosenTag = regexp.MustCompile(`<option value="([^"]*)" selected>`)
	areaTag   = regexp.MustCompile(`(?s)<textarea id="[^"]*" name="([^"]*)"[^>]*>\n(.*?)</textarea>`)
	attribute = regexp.MustCompile(`(name|value|type)="([^"]*)"`)
)

// formValues returns what a browser would send for the form on page without
// the visitor changing anything.
func formValues(page string) url.Values {
	out := url.Values{}
	for _, tag := range inputTag.FindAllString(page, -1) {
		a := map[string]string{}
		for _, m := range attribute.FindAllStringSubmatch(tag, -1) {
			a[m[1]] = m[2]
		}
		if a["type"] != "checkbox" || strings.Contains(tag, " checked") {
			out.Set(a["name"], a["value"])
		}
	}
	for _, m := range selectTag.FindAllStringSubmatch(page, -1) {
		if v := chosenTag.FindStringSubmatch(m[0]); v != nil {
			out.Set(m[1], v[1])
		}
	}
	for _, m := range areaTag.FindAllStringSubmatch(page, -1) {
		out.Set(m[1], m[2])
	}
	return out
}

// mustContain fails the test for each of want that page lacks.
func mustContain(t *testing.T, page string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(page, w) {
			t.Errorf("the page lacks %q:\n%s", w, page)
		}
	}
}

// save confirms the review page with password.
func (c *configFixture) save(t *testing.T, target, review, password string, status int) string {
	t.Helper()
	form := formValues(review)
	form.Set("password", password)
	form.Set("confirm", "yes")
	return c.post(t, target, form, status)
}

const (
	editLive = ConfigEditPath + "?table=mount&index=1"
	seeOther = http.StatusSeeOther
)

func TestConfigEdit(t *testing.T) {
	c := newConfigFixture(t)
	mustContain(t, c.get(t, ConfigPath, http.StatusOK), c.path, "Change /live", "Change the server's settings", "Add a mount", "Add an SRT address", "Add an event webhook")

	page := c.get(t, editLive, http.StatusOK)
	mustContain(t, page, `value="Old name"`, "As for every mount: yes", "Leave it empty to use the setting for every mount: 40.")
	form := formValues(page)
	form.Set("mount.stream_name", "New & <b")
	form.Set("mount.hls", "false")
	form.Set("mount.max_listeners", "7")
	form.Set("mount.fallback", "")
	review := c.post(t, editLive, form, http.StatusOK)
	mustContain(t, review, "Name: changed from Old name to New & <b.", "Serve HLS as well: set to no.", "Fallback mount: /other is removed, which leaves none.", "Your password")
	if c.file(t) != c.text {
		t.Fatal("the file was changed before the administrator confirmed")
	}

	mustContain(t, c.save(t, editLive, review, "wrong", http.StatusUnauthorized), "The password is wrong.")
	if c.file(t) != c.text || c.reloads != 0 {
		t.Fatal("the file was changed with a wrong password")
	}
	c.save(t, editLive, review, "admin-pw", seeOther)
	mustContain(t, c.get(t, ConfigPath, http.StatusOK), "The configuration was saved and is in use.", "Mounts added: /new.")
	got := c.file(t)
	mustContain(t, got, "# Kept comment.", `path = "/live" # The main one.`, `"New & <b"`, "hls = false", "max_listeners = 7")
	if strings.Contains(got, "fallback") || c.reloads != 1 {
		t.Errorf("%d reloads; the file holds:\n%s", c.reloads, got)
	}
	logs := c.logs.String()
	if !strings.Contains(logs, "mount.stream_name") || strings.Contains(logs, "New & <b") || strings.Contains(logs, "admin-pw") {
		t.Errorf("the log does not name just the changed keys:\n%s", logs)
	}

	// A setting the request leaves out stays.
	mustContain(t, c.post(t, editLive, url.Values{"version": {formValues(c.get(t, editLive, http.StatusOK)).Get("version")}}, http.StatusUnprocessableEntity), "You changed none")

	// The form was made from the file as it was before.
	c.post(t, editLive, form, seeOther)
	mustContain(t, c.get(t, ConfigPath, http.StatusOK), "was changed meanwhile")
}

// TestConfigFormsRoundTrip checks that sending any form unchanged
// changes nothing.
func TestConfigFormsRoundTrip(t *testing.T) {
	c := newConfigFixture(t)
	c.write(t, c.text+`
[server]
listen = []
metrics_from = ["127.0.0.1", "192.0.2.0/24"]
public_url = ""
request_body_timeout = "90s"

[[server.listener]]
address = "127.0.0.1:8001"

[[event_webhook]]
url = "https://example.com/hook"
events = ["source_connected", "source_ended"]
`)
	for _, query := range []string{"table=mount&index=1", "table=mount&index=2&level=advanced", "table=mount_defaults", "table=mount_defaults&level=advanced",
		"table=server", "table=server&level=advanced", "table=server.listener&index=1", "table=event_webhook&index=1"} {
		target := ConfigEditPath + "?" + query
		mustContain(t, c.post(t, target, formValues(c.get(t, target, http.StatusOK)), http.StatusUnprocessableEntity), "You changed none of these settings")
	}
}

// TestConfigNoAutofill checks that the configuration forms keep browsers
// from filling them in: settings such as server.proxy_protocol_from are
// labeled with addresses, and a browser would otherwise offer the postal
// addresses it has saved. Every text field and list has an autocomplete
// value that browsers do not know, which Chrome honors where it ignores
// "off", and the form has autocomplete="off" for the other browsers.
func TestConfigNoAutofill(t *testing.T) {
	c := newConfigFixture(t)
	fields := 0
	for _, query := range []string{"table=mount&index=1", "table=mount&index=1&level=advanced", "table=mount_defaults&level=advanced", "table=server", "table=server&level=advanced"} {
		page := c.get(t, ConfigEditPath+"?"+query, http.StatusOK)
		tags := append(inputTag.FindAllString(page, -1), regexp.MustCompile(`<textarea[^>]*>`).FindAllString(page, -1)...)
		for _, tag := range tags {
			if strings.Contains(tag, `type="hidden"`) || strings.Contains(tag, `type="checkbox"`) || strings.Contains(tag, `type="password"`) {
				continue
			}
			fields++
			if !strings.Contains(tag, `autocomplete="skywave-setting"`) {
				t.Errorf("%s: a field lets the browser fill it in: %s", query, tag)
			}
		}
	}
	if fields == 0 {
		t.Fatal("the forms have no text fields to check")
	}
	if page := c.get(t, ConfigEditPath+"?table=server", http.StatusOK); !strings.Contains(page, `method="post" action="`) || !regexp.MustCompile(`<form class="panel wide"[^>]* autocomplete="off">`).MatchString(page) {
		t.Error("the configuration form does not turn autocomplete off")
	}
}

// TestConfigEmptiedSettings checks that a mount whose table switches off
// a setting for every mount is not shown as having that setting.
func TestConfigEmptiedSettings(t *testing.T) {
	c := newConfigFixture(t)
	text := strings.Replace(c.text, "max_listeners = 40\n", "max_listeners = 40\nlistener_allow_from = [\"192.0.2.0/24\"]\n", 1)
	text = strings.Replace(text, "fallback = \"/other\"\n", "fallback = \"/other\"\nlistener_allow_from = []\n", 1)
	c.write(t, text)
	const inherits, emptied = "Leave it empty to use the setting for every mount: 192.0.2.0/24.", "so the setting for every mount does not apply to it: 192.0.2.0/24."
	for index, want := range map[string]bool{"1": true, "2": false} {
		page := c.get(t, ConfigEditPath+"?table=mount&index="+index, http.StatusOK) + c.get(t, ConfigEditPath+"?table=mount&level=advanced&index="+index, http.StatusOK)
		if strings.Contains(page, emptied) != want || strings.Contains(page, inherits) == want {
			t.Errorf("the form for mount %s does not say whether the setting for every mount applies, want emptied %v", index, want)
		}
	}
}

func TestConfigProblems(t *testing.T) {
	c := newConfigFixture(t)
	form := formValues(c.get(t, editLive, http.StatusOK))
	form.Set("mount.max_listeners", "many")
	form.Set("mount.stream_name", "Kept")
	page := c.post(t, editLive, form, http.StatusUnprocessableEntity)
	mustContain(t, page, "<h1>Not saved: Mount /live</h1>", `<a href="#c-mount-max_listeners">`, "This must be a whole number", `aria-invalid="true" aria-describedby="c-mount-max_listeners-error c-mount-max_listeners-hint"`, `value="many"`, `value="Kept"`)

	// A problem that only the whole configuration shows, on a later
	// page that keeps the new password typed before.
	form.Set("mount.max_listeners", "-3")
	form.Set("mount.source_password_hash", "brand-new")
	// A new password typed differently the second time is refused.
	form.Set("mount.source_password_hash.again", "brand-mew")
	page = c.post(t, editLive, form, http.StatusUnprocessableEntity)
	mustContain(t, page, `<a href="#c-mount-source_password_hash">`, "The two new passwords you typed differ.")
	if strings.Contains(page, "brand-new") || strings.Contains(page, "brand-mew") {
		t.Error("the page shows the new password")
	}
	form.Set("mount.source_password_hash.again", "brand-new")
	page = c.post(t, editLive, form, http.StatusUnprocessableEntity)
	mustContain(t, page, `<a href="#c-mount-max_listeners">`, "The new password you typed before is kept.")
	if strings.Contains(page, "brand-new") {
		t.Error("the page shows the new password")
	}
	form = formValues(page)
	form.Set("mount.max_listeners", "3")
	review := c.post(t, editLive, form, http.StatusOK)
	mustContain(t, review, "The source password is changed.")
	back := formValues(review)
	back.Set("back", "yes")
	mustContain(t, c.post(t, editLive, back, http.StatusOK), `value="Kept"`, "The new password you typed before is kept.")
	c.save(t, editLive, review, "admin-pw", seeOther)
	cfg, err := config.Load(c.path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := auth.ParseHash(cfg.Mounts[0].SourcePasswordHash)
	if err != nil || !h.Verify([]byte("brand-new")) {
		t.Errorf("the new password does not work: %v", err)
	}

	// The mount's own password goes when asked.
	form = formValues(c.get(t, editLive, http.StatusOK))
	form.Set("mount.source_password_hash.clear", "yes")
	c.save(t, editLive, c.post(t, editLive, form, http.StatusOK), "admin-pw", seeOther)
	if cfg, err = config.Load(c.path); err != nil || cfg.Mounts[0].SourcePasswordHash != cfg.MountDefaults.SourcePasswordHash {
		t.Errorf("the mount kept its own password: %v", err)
	}
}

// TestConfigFilesAfterPassword checks that nothing is said about the
// files a change names before the password is given, since that could
// quote them.
func TestConfigFilesAfterPassword(t *testing.T) {
	c := newConfigFixture(t)
	checks := 0
	c.h.config.file = configfile.NewEditor(c.path, func(*config.Config) []error {
		checks++
		return []error{errors.New(`line 1 is "secret"`)}
	})
	form := formValues(c.get(t, editLive, http.StatusOK))
	form.Set("mount.stream_name", "Kept")
	remove := ConfigRemovePath + "?table=mount&index=2"
	for target, review := range map[string]string{editLive: c.post(t, editLive, form, http.StatusOK), remove: c.get(t, remove, http.StatusOK)} {
		if wrong := c.save(t, target, review, "wrong", http.StatusUnauthorized); checks > 0 || strings.Contains(review+wrong, "secret") {
			t.Fatalf("%s looked at the files before the password was right", target)
		}
	}
	page := c.save(t, editLive, c.post(t, editLive, form, http.StatusOK), "admin-pw", http.StatusUnprocessableEntity)
	mustContain(t, page, "Not saved: Mount /live", `A file cannot be used: line 1 is "secret".`, `value="Kept"`)
	mustContain(t, c.save(t, remove, c.get(t, remove, http.StatusOK), "admin-pw", http.StatusConflict), "cannot be removed", "secret")
	if c.file(t) != c.text || c.reloads != 0 {
		t.Error("the file was changed although the files it names cannot be used")
	}
}

func TestConfigRejectedReload(t *testing.T) {
	c := newConfigFixture(t)
	c.problems = []string{"The address is in use."}
	form := formValues(c.get(t, editLive, http.StatusOK))
	form.Set("mount.stream_name", "Never used")
	c.save(t, editLive, c.post(t, editLive, form, http.StatusOK), "admin-pw", seeOther)
	mustContain(t, c.get(t, ConfigPath, http.StatusOK), "Not done: Configuration", "as it was before", "The address is in use.")
	if c.file(t) != c.text {
		t.Errorf("the file was not put back:\n%s", c.file(t))
	}
}

// TestConfigWaitingForRestart checks that the page does not call a
// setting in use that waits for the next start.
func TestConfigWaitingForRestart(t *testing.T) {
	c := newConfigFixture(t)
	c.waiting = []string{"server.cache_dir"}
	form := formValues(c.get(t, editLive, http.StatusOK))
	form.Set("mount.stream_name", "New name")
	c.save(t, editLive, c.post(t, editLive, form, http.StatusOK), "admin-pw", seeOther)
	mustContain(t, c.get(t, ConfigPath, http.StatusOK), "in use, except for what this list says is waiting:",
		"Waiting for the next start of Skywave, with the old value in use until then: server.cache_dir.")
}

func TestConfigAddAndRemove(t *testing.T) {
	c := newConfigFixture(t)
	add := ConfigAddPath + "?table=mount"
	page := c.get(t, add+"&path=/new", http.StatusOK)
	form := formValues(page)
	if form.Get("mount.path") != "/new" {
		t.Errorf("the form for a new mount does not hold the path asked for:\n%s", page)
	}
	form.Set("mount.path", "/live")
	mustContain(t, c.post(t, add, form, http.StatusUnprocessableEntity), "Nothing was saved yet")
	form.Set("mount.path", "/new")
	review := c.post(t, add, form, http.StatusOK)
	mustContain(t, review, "<h1>Add a mount?</h1>", "A new mount will be added", "Path: set to /new.")
	c.save(t, add, review, "admin-pw", seeOther)
	cfg, err := config.Load(c.path)
	if err != nil || len(cfg.Mounts) != 3 || cfg.Mounts[2].Path != "/new" {
		t.Fatalf("mounts after adding one: %v", err)
	}

	remove := ConfigRemovePath + "?table=mount&index=2"
	review = c.get(t, remove, http.StatusOK)
	mustContain(t, review, "Remove the mount /other?", "/live still names it as its fallback mount.")
	c.save(t, remove, review, "admin-pw", seeOther)
	mustContain(t, c.get(t, ConfigPath, http.StatusOK), "The mount /other is removed.")
	cfg, err = config.Load(c.path)
	if err != nil || len(cfg.Mounts) != 2 || cfg.Mounts[1].Path != "/new" {
		t.Errorf("mounts after removing one: %v", err)
	}
	mustContain(t, c.get(t, ConfigEditPath+"?table=mount&path=/new", http.StatusOK), `value="/new"`)
}

func TestConfigRefusals(t *testing.T) {
	c := newConfigFixture(t)
	for _, target := range []string{ConfigEditPath + "?table=admin", ConfigEditPath + "?table=mount&index=9", ConfigEditPath + "?table=mount&path=/nope",
		ConfigAddPath + "?table=server", ConfigRemovePath + "?table=server"} {
		c.get(t, target, http.StatusNotFound)
	}
	src := c.signIn(t, "source", "source-pw", "/live")
	for _, target := range []string{ConfigPath, editLive, ConfigAddPath + "?table=mount", ConfigRemovePath + "?table=mount&index=1"} {
		if w := c.serve(t, http.MethodGet, target, nil, src); w.Code != http.StatusForbidden {
			t.Errorf("GET %s as a source user answered %d, want 403", target, w.Code)
		}
		if w := c.serve(t, http.MethodGet, target, nil, nil); w.Code != http.StatusSeeOther {
			t.Errorf("GET %s without a session answered %d, want 303", target, w.Code)
		}
	}

	form := formValues(c.get(t, editLive, http.StatusOK))
	form.Set("mount.stream_name", "Other")
	c.h.SetEditing(false)
	page := c.get(t, editLive, http.StatusOK)
	mustContain(t, page, "edit_config = true", "Old name")
	if strings.Contains(page, "<textarea") || strings.Contains(page, "Review changes") || strings.Contains(page, "$argon2id") {
		t.Errorf("the read-only page has a form, or shows a hash:\n%s", page)
	}
	if page = c.get(t, ConfigPath, http.StatusOK); strings.Contains(page, "Add a mount") || strings.Contains(page, ConfigRemovePath) {
		t.Errorf("the read-only overview offers changes:\n%s", page)
	}
	c.post(t, editLive, form, http.StatusForbidden)
	c.get(t, ConfigRemovePath+"?table=mount&index=1", http.StatusForbidden)
	c.h.SetEditing(true)

	c.write(t, "[mount_defaults]\nnonsense = 1\n")
	mustContain(t, c.get(t, ConfigPath, http.StatusConflict), "corrected by hand", "nonsense")
	c.h.config.file = nil
	c.get(t, ConfigPath, http.StatusNotFound)
}
