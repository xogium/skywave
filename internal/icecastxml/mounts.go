// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecastxml

import (
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/xogium/skywave/internal/config"
)

// mountOut is one [[mount]] table of the output.
type mountOut struct {
	path string
	// own holds the keys of [[mount]] that [mount_defaults] lacks;
	// settings the mount settings its <mount> block sets.
	own, settings table
	// block is set when the mount has a <mount> block of its own, rather
	// than only a <relay>.
	block bool
	// file is set when the block describes audio as RSAS wants it for a
	// file that it plays as a mount.
	file bool
}

// The range of buffer_size that Skywave accepts.
const (
	minBufferSize = 64 << 10
	maxBufferSize = 64 << 20
)

// mountFor returns the [[mount]] of path, made at first use.
func (c *converter) mountFor(path string) *mountOut {
	if m, ok := c.byPath[path]; ok {
		return m
	}
	m := &mountOut{path: path, own: table{header: "[[mount]]"}, settings: table{header: "[[mount]]"}}
	m.own.set("path", path)
	c.byPath[path] = m
	c.mounts = append(c.mounts, m)
	return m
}

// mount translates one <mount>.
func (c *converter) mount(e *element) {
	if e.attrs["type"] == "default" {
		own := &table{header: "[mount_defaults]"}
		c.mountBody(e, own, &c.dynamic, true)
		return
	}
	var name *element
	for _, x := range e.children {
		if x.name == "mount-name" {
			name = x
		}
	}
	if name == nil {
		c.warn(&c.server, e.line, "A <mount> without <mount-name> was left out.")
		return
	}
	if problem := config.CheckMountPath(name.value()); problem != "" {
		c.warn(&c.server, e.line, fmt.Sprintf("The mount %q was left out, since a Skywave mount path %s.", name.value(), problem))
		return
	}
	m := c.mountFor(name.value())
	m.block = true
	for _, x := range e.children {
		m.file = m.file || x.name == "channels" || x.name == "samplerate"
	}
	c.mountBody(e, &m.own, &m.settings, false)
}

// mountBody translates the children of a <mount> into own, the keys only
// [[mount]] has, and settings, the mount settings. For the default
// mount, own's keys are reported instead, since [mount_defaults] lacks
// them.
func (c *converter) mountBody(e *element, own, settings *table, isDefault bool) {
	note := settings
	ownKey := func(x *element, key string, val any) {
		if isDefault {
			c.untranslated(note, x, fmt.Sprintf("Skywave sets %s only in a [[mount]] table, not for mounts that sources create.", key))
			return
		}
		own.set(key, val)
	}
	public := ""
	for _, x := range e.children {
		switch x.name {
		case "mount-name":
			if isDefault {
				c.untranslated(note, x, "a default mount has no name.")
			}
		case "username":
			settings.set("source_user", x.value())
		case "password":
			if h, ok := c.hash(x); ok {
				settings.set("source_password_hash", h)
			}
		case "max-listeners":
			if n, ok := c.number(note, x); ok {
				settings.set("max_listeners", max(n, 0))
				if n == 0 {
					c.warn(note, x.line, "<max-listeners> is 0, which in Skywave means no limit of the mount's own.")
				}
			}
		case "burst-size":
			if n, ok := c.number(note, x); ok {
				settings.setAt("burst_size", c.within(note, x, "burst_size", n, 0, maxBufferSize), x.line)
			}
		case "queue-size":
			if n, ok := c.number(note, x); ok {
				settings.setAt("buffer_size", c.within(note, x, "buffer_size", n, minBufferSize, maxBufferSize), x.line)
			}
		case "hls":
			c.untranslated(note, x, hlsReason)
		case "emulation":
			c.untranslated(note, x, emulationReason)
		case "mp3-metadata-interval":
			if n, ok := c.number(note, x); ok {
				settings.set("icy_metaint", c.within(note, x, "icy_metaint", n, 1024, 65536))
			}
		case "hidden":
			if c.flag(note, x) {
				settings.set("public_page", false)
				c.warn(note, x.line, "<hidden> took the mount off the public pages; it is left out of /status-json.xsl too, and only administrators see it, in the web admin and the admin API.")
			}
		case "fallback-mount":
			if problem := config.CheckMountPath(x.value()); problem != "" {
				c.warn(note, x.line, fmt.Sprintf("<fallback-mount> %q was left out, since a Skywave mount path %s.", x.value(), problem))
				continue
			}
			if isDefault {
				ownKey(x, "fallback", x.value())
				continue
			}
			own.setAt("fallback", x.value(), x.line)
		case "fallback-override":
			if x.value() == "0" {
				c.untranslated(note, x, "Skywave always moves listeners back from the fallback when the mount's source returns.")
			}
		case "stream-name":
			ownKey(x, "stream_name", x.value())
		case "stream-description":
			ownKey(x, "stream_description", x.value())
		case "stream-url":
			ownKey(x, "stream_url", x.value())
		case "genre":
			ownKey(x, "stream_genre", x.value())
		case "bitrate":
			if n, ok := c.number(note, x); ok && n > 0 {
				ownKey(x, "stream_bitrate", n)
			}
		case "public":
			switch x.value() {
			case "1":
				public = config.PublicYes
			case "0":
				public = config.PublicNo
			case "":
			default:
				c.warn(note, x.line, fmt.Sprintf("<public> holds %q, which is neither 0 nor 1, so it was left out.", x.value()))
			}
		case "no-yp":
			if c.flag(note, x) && public == "" {
				public = config.PublicNo
			}
		case "authentication":
			c.listenerAuth(x, settings, note, own)
		case "max-listener-duration":
			if n, ok := c.number(note, x); ok {
				n = c.within(note, x, "max_listener_duration", n, 0, int(config.MaxListenerDuration/time.Second))
				settings.set("max_listener_duration", time.Duration(n)*time.Second)
			}
		case "dump-file":
			c.untranslated(note, x, "Skywave does not record streams.")
		case "intro", "preroll":
			c.roll(note, own, x, "preroll_file", isDefault)
		case "postroll":
			c.roll(note, own, x, "postroll_file", isDefault)
		case "midroll-webhook", "default-midroll-title":
			c.untranslated(note, x, "Skywave plays the files that midroll_files lists, when it is asked to or at intervals; see docs/rolls.md.")
		case "fallback-when-full":
			c.untranslated(note, x, "Skywave refuses listeners over max_listeners rather than moving them.")
		case "charset":
			c.untranslated(note, x, "Skywave reads titles sent to /admin/metadata as UTF-8, or as windows-1252 when they are not valid UTF-8, unless the request names its charset; see docs/admin.md.")
		case "channels", "samplerate":
			c.untranslated(note, x, "Skywave takes the stream's format from its source, and that of a fallback_file from the file.")
		case "type", "subtype":
			c.untranslated(note, x, "Skywave takes the stream's type from its source.")
		case "http-headers":
			c.untranslated(note, x, "Skywave adds no headers of the configuration's to its responses.")
		case "on-connect", "on-disconnect":
			c.untranslated(note, x, "Skywave runs no programs; an [[event_webhook]] table can report the source connecting and dropping.")
		default:
			c.untranslated(note, x, "it is not part of Icecast's documented mount settings.")
		}
	}
	if public != "" {
		if isDefault {
			c.warn(note, e.line, "The default mount's <public> was left out, since Skywave sets stream_public only in a [[mount]] table.")
		} else {
			own.set("stream_public", public)
		}
	}
}

// audioFile matches the paths of audio files.
var audioFile = regexp.MustCompile(`(?i)\.(mp3|mp2|aac|ogg|oga|opus|flac)$`)

// fallbackFiles warns about each fallback that may be an audio file under
// webroot, which Icecast and RSAS loop as if it were a mount: Skywave
// would wait for a source on that path, and play nothing. Only the
// operator knows whether it is, since a source may stream to a mount
// whose name looks like a file's.
func (c *converter) fallbackFiles() {
	for _, m := range c.mounts {
		kv, ok := m.own.lookup("fallback")
		if !ok {
			continue
		}
		target, _ := kv.val.(string)
		to := c.byPath[target]
		if to != nil {
			if _, relay := to.own.get("relay_url"); relay {
				continue
			}
		}
		if !audioFile.MatchString(target) && (to == nil || !to.file) {
			continue
		}
		c.warn(&m.settings, kv.line, fmt.Sprintf(
			"The fallback of %s is %s. If that is an audio file under webroot rather than a mount that a source streams to, listeners of %s are disconnected when its source leaves, until you set fallback_file = %s in the [[mount]] table of %s.",
			m.path, target, m.path, config.TOMLValue(path.Join(c.webroot, target)), m.path))
	}
}

// roll translates x, which names an audio file played before or after the
// stream, to key in own.
func (c *converter) roll(note, own *table, x *element, key string, isDefault bool) {
	name := x.value()
	_, set := own.get(key)
	switch {
	case isDefault:
		c.untranslated(note, x, fmt.Sprintf("Skywave sets %s only in a [[mount]] table, not for mounts that sources create.", key))
		return
	case name == "":
		return
	case set:
		c.untranslated(note, x, fmt.Sprintf("the mount already has a %s.", key))
		return
	case strings.Contains(name, "://"):
		c.untranslated(note, x, fmt.Sprintf("Skywave fetches no audio files; download it and name it in %s.", key))
		return
	}
	// Both servers look for the file under webroot, also when its name
	// starts with a slash.
	if c.webroot != "" {
		name = path.Join(c.webroot, name)
	}
	own.setAt(key, name, x.line)
	text := fmt.Sprintf("%s names %q, which skywave serve needs before it starts: it must have the stream's format, sample rate and channels, and may not be Ogg Vorbis.", key, name)
	if key == "preroll_file" {
		text += " A listener who comes back within 10 minutes does not hear it again, unless you set preroll_repeat_after."
	}
	c.warn(note, x.line, text)
}

// listenerAuth translates a mount's <authentication>.
func (c *converter) listenerAuth(e *element, settings, note, own *table) {
	options := make(map[string]*element)
	var order []*element
	for _, x := range e.children {
		if x.name != "option" {
			c.untranslated(note, x, "a mount's authentication holds only <option> elements.")
			continue
		}
		// An option's name and value are attributes; give the element
		// the option's name so warnings name it.
		o := &element{name: x.attrs["name"], text: []byte(x.attrs["value"]), line: x.line}
		options[o.name] = o
		order = append(order, o)
	}
	mountPath := ""
	if p, ok := own.get("path"); ok {
		mountPath, _ = p.(string)
	}
	switch e.attrs["type"] {
	case "htpasswd":
		name := c.fileName("listeners", mountPath, ".users")
		settings.set("listener_users_file", name)
		c.warn(note, e.line, fmt.Sprintf(
			"The mount's listener accounts were not carried over: Skywave cannot read Icecast's password file. listener_users_file names %s, which skywave serve needs before it starts: write one line per account, the user name, a colon and the hash skywave hash-password prints.", name))
		for _, o := range order {
			switch o.name {
			case "filename":
			case "allow_duplicate_users":
				if o.value() == "0" {
					c.untranslated(note, o, "Skywave lets one account play the mount several times at once.")
				}
			default:
				c.untranslated(note, o, "it is not a documented option of htpasswd authentication.")
			}
		}
	case "url":
		c.urlAuth(options, order, settings, note)
	default:
		c.warn(note, e.line, fmt.Sprintf("The mount's authentication of type %q was not translated, so listeners can play the mount without logging in; Skywave offers listener_users_file, listener_url_key_file and listener_webhook_url.", e.attrs["type"]))
	}
}

// urlAuth translates the options of URL authentication.
func (c *converter) urlAuth(options map[string]*element, order []*element, settings, note *table) {
	add := options["listener_add"]
	for _, o := range order {
		switch o.name {
		case "listener_add":
			u, err := url.Parse(o.value())
			switch {
			case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "":
				c.warn(note, o.line, fmt.Sprintf("listener_add %q is not an http or https URL, so listeners can play the mount without logging in.", o.value()))
				add = nil
			case u.User != nil || u.Fragment != "":
				c.warn(note, o.line, "listener_add holds a user name or a fragment, which listener_webhook_url may not, so listeners can play the mount without logging in; move any token into the URL's query.")
				add = nil
			default:
				settings.set("listener_webhook_url", o.value())
			}
		case "listener_remove":
			if add == nil || o.value() != add.value() {
				c.untranslated(note, o, "Skywave tells the listener_add URL, with action listener_remove, when a listener leaves.")
			}
		case "auth_header":
			v := strings.ToLower(strings.Join(strings.Fields(o.value()), " "))
			if v != "icecast-auth-user: 1" {
				c.untranslated(note, o, "Skywave admits a listener only when the answer has the header icecast-auth-user: 1.")
			}
		case "mount_add", "mount_remove", "stream_auth":
			c.untranslated(note, o, "Skywave asks the webhook about listeners only; an [[event_webhook]] table can report sources connecting and dropping.")
		case "timelimit_header":
			if name := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(o.value()), ":")); !strings.EqualFold(name, "icecast-auth-timelimit") {
				c.untranslated(note, o, "Skywave reads how long a listener may stay only from a header named Icecast-Auth-Timelimit.")
			}
		case "headers", "header_prefix":
			c.untranslated(note, o, "Skywave sends no request headers of the listener's to the webhook.")
		case "username", "password":
			c.untranslated(note, o, "Skywave sends the webhook no credentials; a token in the URL's query can take their place.")
		default:
			c.untranslated(note, o, "it is not a documented option of URL authentication.")
		}
	}
	if add == nil && options["listener_add"] == nil {
		c.warn(note, 0, "The mount's URL authentication has no listener_add, so listeners can play the mount without asking it.")
	}
}
