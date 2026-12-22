// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/sandbox"
)

// Defaults of skywave ctl's flags.
const (
	defaultServer = "http://localhost:8000"
	defaultUser   = "admin"
	// passwordEnv names the environment variable holding the password.
	passwordEnv = "SKYWAVE_ADMIN_PASSWORD" //nolint:gosec // The name of the variable, not a password.
	// ctlTimeout bounds one request to the server.
	ctlTimeout = time.Minute
	// maxResponse bounds the body ctl reads from the server.
	maxResponse = 16 << 20
)

// ctlCommand is one command of skywave ctl.
type ctlCommand struct {
	name string
	// args names the command's arguments, for the usage text, and
	// nargs is how many it takes.
	args    string
	nargs   int
	summary string
	run     func(c *ctlClient, args []string) error
}

// ctlCommands returns skywave ctl's commands in the order the usage text
// lists them.
func ctlCommands() []ctlCommand {
	return []ctlCommand{
		{name: "status", summary: "describe the server.", run: (*ctlClient).status},
		{name: "mounts", summary: "list the mounts and their sources.", run: (*ctlClient).mounts},
		{name: "mount", args: "path", nargs: 1, summary: "describe one mount, with its source's timing.", run: (*ctlClient).mount},
		{name: "listeners", args: "mount", nargs: 1, summary: "list a mount's listeners.", run: (*ctlClient).listeners},
		{name: "kick", args: "mount id", nargs: 2, summary: "disconnect the listener with that ID.", run: (*ctlClient).kick},
		{name: "kill-source", args: "mount", nargs: 1, summary: "disconnect the mount's source.", run: (*ctlClient).killSource},
		{name: "midroll", args: "mount", nargs: 1, summary: "play the mount's next mid-roll file in place of its stream.", run: (*ctlClient).midroll},
		{name: "move", args: "mount destination", nargs: 2, summary: "move a mount's listeners to another mount.", run: (*ctlClient).move},
		{name: "metadata", args: "mount title", nargs: 2, summary: "set the title of the mount's source.", run: (*ctlClient).metadata},
		{name: "reload", summary: "reload the server's configuration file.", run: (*ctlClient).reload},
	}
}

// runCtl implements "skywave ctl": send one administration request to a
// running server's JSON API and print the answer.
func runCtl(args []string, stdout, stderr io.Writer) int {
	return ctl(args, os.Getenv, http.DefaultTransport, stdout, stderr)
}

// ctl runs skywave ctl with the environment getenv, sending requests
// through transport.
func ctl(args []string, getenv func(string) string, transport http.RoundTripper, stdout, stderr io.Writer) int {
	cmds := ctlCommands()
	fs := flag.NewFlagSet("ctl", flag.ContinueOnError)
	fs.SetOutput(stderr)
	server := fs.String("server", defaultServer, "the server's base `URL`")
	user := fs.String("user", defaultUser, "the user `name`: the administrator's, or a mount's source user")
	passwordFile := fs.String("password-file", "", "read the password from the first line of `file` instead of "+passwordEnv)
	raw := fs.Bool("json", false, "print the server's JSON answer instead of sentences")
	fs.Usage = func() {
		var b strings.Builder
		b.WriteString("Usage: skywave ctl [flags] <command> [arguments]\n\n")
		b.WriteString("Sends one request to a running server's JSON API and prints the answer.\n")
		b.WriteString("The password comes from the environment variable " + passwordEnv + ", or from -password-file.\n\nCommands:\n")
		for _, c := range cmds {
			fmt.Fprintf(&b, "  %s: %s\n", strings.TrimSpace(c.name+" "+c.args), c.summary)
		}
		b.WriteString("\nFlags:\n")
		_, _ = io.WriteString(fs.Output(), b.String())
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if fs.NArg() == 0 {
		_, _ = fmt.Fprintln(stderr, "skywave ctl needs a command; run skywave ctl -h for the list.")
		return exitUsage
	}
	name, rest := fs.Arg(0), fs.Args()[1:]
	var cmd *ctlCommand
	for i := range cmds {
		if cmds[i].name == name {
			cmd = &cmds[i]
		}
	}
	switch {
	case cmd == nil:
		_, _ = fmt.Fprintf(stderr, "skywave ctl has no command named %q; run skywave ctl -h for the list.\n", name)
		return exitUsage
	case len(rest) != cmd.nargs:
		if i := slices.IndexFunc(rest, func(a string) bool { return strings.HasPrefix(a, "-") }); i >= 0 {
			_, _ = fmt.Fprintf(stderr, "skywave ctl takes flags before the command, but %s was given after %s; run skywave ctl -h for the list.\n", rest[i], name)
			return exitUsage
		}
		takes := "no arguments"
		switch cmd.nargs {
		case 0:
		case 1:
			takes = fmt.Sprintf("1 argument (%s)", cmd.args)
		default:
			takes = fmt.Sprintf("%d arguments (%s)", cmd.nargs, cmd.args)
		}
		_, _ = fmt.Fprintf(stderr, "skywave ctl %s takes %s, but was given %d.\n", name, takes, len(rest))
		return exitUsage
	}
	var read []string
	if *passwordFile != "" {
		read = []string{*passwordFile}
	}
	if err := restrictCommand("ctl", sandbox.Command(sandboxEnv(), read, nil)); err != nil {
		_, _ = fmt.Fprintln(stderr, err.Error()+".")
		return exitFailure
	}
	password, err := ctlPassword(*passwordFile, getenv)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "skywave ctl: %v\n", err)
		return exitUsage
	}
	base, err := serverURL(*server)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "skywave ctl: %v\n", err)
		return exitUsage
	}
	if base.Scheme == "http" && !loopback(base.Hostname()) {
		_, _ = fmt.Fprintf(stderr, "skywave ctl: warning: %s is not https, so the password is sent unencrypted to %s.\n", base.Redacted(), base.Hostname())
	}
	c := &ctlClient{
		base: base, user: *user, password: password, raw: *raw, out: stdout,
		http: &http.Client{
			Transport: transport, Timeout: ctlTimeout,
			// A redirect could carry the credentials to another
			// scheme or path; the API never sends one.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	if err := cmd.run(c, rest); err != nil {
		var refused *ctlRefusal
		if errors.As(err, &refused) {
			_, _ = fmt.Fprintf(stderr, "The server refused the request with status %d: %s\n", refused.status, refused.message)
			for _, p := range refused.problems {
				_, _ = fmt.Fprintf(stderr, "Problem: %s\n", p)
			}
		} else {
			_, _ = fmt.Fprintf(stderr, "skywave ctl: %v\n", err)
		}
		return exitFailure
	}
	return exitOK
}

// ctlPassword returns the password from the first line of file, or from
// the environment when file is empty.
func ctlPassword(file string, getenv func(string) string) (string, error) {
	if file == "" {
		if p := getenv(passwordEnv); p != "" {
			return p, nil
		}
		return "", fmt.Errorf("no password was given: set the environment variable %s, or name a file holding it with -password-file", passwordEnv)
	}
	f, err := os.Open(file) //nolint:gosec // The user names the file to read.
	if err != nil {
		return "", fmt.Errorf("the password file could not be opened: %w", err)
	}
	defer func() { _ = f.Close() }() // Only read from.
	line, err := bufio.NewReader(io.LimitReader(f, maxPasswordLen+2)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("the password file %s could not be read: %w", file, err)
	}
	line = strings.TrimRight(line, "\r\n")
	if line == "" {
		return "", fmt.Errorf("the first line of the password file %s is empty", file)
	}
	// The read stops two bytes past the limit, so a longer line is
	// refused here rather than cut short.
	if len(line) > maxPasswordLen {
		return "", fmt.Errorf("the first line of the password file %s is longer than %d bytes", file, maxPasswordLen)
	}
	return line, nil
}

// serverURL parses the -server flag, which may leave out the scheme.
func serverURL(s string) (*url.URL, error) {
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("-server must be a URL such as %s, not %q", defaultServer, s)
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	return u, nil
}

// loopback reports whether host, a URL's host name, is localhost or a
// loopback address, where an unencrypted password stays on the machine.
func loopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	a, err := netip.ParseAddr(host)
	return err == nil && a.Unmap().IsLoopback()
}

// ctlClient sends ctl's requests and prints their answers.
type ctlClient struct {
	base           *url.URL
	user, password string
	raw            bool
	http           *http.Client
	out            io.Writer
}

// ctlRefusal is an answer other than 200 from the server.
type ctlRefusal struct {
	status   int
	message  string
	problems []string
}

func (r *ctlRefusal) Error() string { return fmt.Sprintf("status %d: %s", r.status, r.message) }

// call sends a request to path, with params in the query string for GET
// and as a form body for POST, and decodes a 200 answer into v. With -json
// it prints the answer instead.
func (c *ctlClient) call(method, path string, params url.Values, v any) error {
	u := *c.base
	u.Path += path
	var body io.Reader
	if method == http.MethodGet {
		u.RawQuery = params.Encode()
	} else {
		body = strings.NewReader(params.Encode())
	}
	ctx, cancel := context.WithTimeout(context.Background(), ctlTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return fmt.Errorf("the request to %s could not be made: %w", u.Redacted(), err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("User-Agent", "skywave-ctl")
	req.SetBasicAuth(c.user, c.password)
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("the server at %s could not be reached: %w", c.base.Redacted(), err)
	}
	defer func() { _ = resp.Body.Close() }() // The body has been read.
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return fmt.Errorf("the server's answer could not be read: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error    string   `json:"error"`
			Problems []string `json:"problems"`
		}
		switch {
		case resp.StatusCode >= 300 && resp.StatusCode < 400:
			e.Error = "the server answered with a redirect, which skywave ctl does not follow so as not to send the password elsewhere; give the address it names with -server"
			if loc := resp.Header.Get("Location"); loc != "" {
				e.Error += fmt.Sprintf(" (%s)", loc)
			}
		case json.Unmarshal(data, &e) != nil || e.Error == "":
			e.Error = fmt.Sprintf("the answer was not one of Skywave's JSON API (%s)", resp.Header.Get("Content-Type"))
		}
		return &ctlRefusal{status: resp.StatusCode, message: e.Error, problems: e.Problems}
	}
	if c.raw {
		var b bytes.Buffer
		if err := json.Indent(&b, data, "", "  "); err != nil {
			return fmt.Errorf("the server's answer is not JSON: %w", err)
		}
		b.WriteByte('\n')
		_, err := b.WriteTo(c.out)
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("the server's answer is not the JSON expected: %w", err)
	}
	return nil
}

// printf writes to the output, unless -json printed the answer already.
func (c *ctlClient) printf(format string, args ...any) error {
	if c.raw {
		return nil
	}
	_, err := fmt.Fprintf(c.out, format, args...)
	return err
}

func (c *ctlClient) status(_ []string) error {
	var st api.ServerStatus
	if err := c.call(http.MethodGet, api.StatusPath, nil, &st); err != nil {
		return err
	}
	return c.printf("Skywave %s has been running for %s, since %s.\n%d listeners are connected, of at most %d, across %d mounts.\n",
		st.Version, seconds(st.UptimeSeconds), st.Started.Format(time.RFC3339), st.Listeners, st.MaxListeners, st.Mounts)
}

func (c *ctlClient) mounts(_ []string) error {
	var list api.MountList
	if err := c.call(http.MethodGet, api.MountsPath, nil, &list); err != nil {
		return err
	}
	if len(list.Mounts) == 0 {
		return c.printf("There are no mounts.\n")
	}
	for _, m := range list.Mounts {
		if err := c.printf("%s\n", describeMount(m)); err != nil {
			return err
		}
	}
	return nil
}

func (c *ctlClient) mount(args []string) error {
	var m api.Mount
	if err := c.call(http.MethodGet, api.MountPath, url.Values{"mount": {args[0]}}, &m); err != nil {
		return err
	}
	if err := c.printf("%s\n", describeMount(m)); err != nil {
		return err
	}
	if m.Source == nil {
		return nil
	}
	if t := m.Source.Timing; t != nil {
		line := fmt.Sprintf("Its source has sent %.3f seconds of audio at %.3f times real time; its burst is %.3f seconds, at most %.3f so far",
			t.AudioSeconds, t.Speed, t.BurstSeconds, t.PeakBurstSeconds)
		if t.DriftPPM != nil && t.JitterMS != nil {
			line += fmt.Sprintf("; its clock drifts by %.1f ppm, with %.1f ms of jitter", *t.DriftPPM, *t.JitterMS)
		}
		if t.SilenceSeconds > 0 {
			line += fmt.Sprintf("; its latest %.1f seconds of audio are digital silence", t.SilenceSeconds)
		}
		if err := c.printf("%s.\n", line); err != nil {
			return err
		}
	}
	if l := m.Source.SRT; l != nil {
		return c.printf("It streams over SRT with a round-trip time of %.1f ms and a latency of %d ms; of %d packets received, %d were found missing, %d arrived resent and %d were dropped on arrival.\n",
			l.RTTMS, l.LatencyMS, l.PacketsReceived, l.PacketsLost, l.PacketsRetransmitted, l.PacketsDropped)
	}
	return nil
}

// printable returns s, which a client sent, without characters that could
// control a terminal: HTTP refuses the ASCII ones in a header, but not
// U+0080 to U+009F, one of which starts an escape sequence.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return unicode.ReplacementChar
		}
		return r
	}, s)
}

// describeMount returns a sentence describing m.
func describeMount(m api.Mount) string {
	var b strings.Builder
	b.WriteString(m.Path)
	if m.Listed {
		b.WriteString(", listed")
	} else {
		b.WriteString(", created on the fly")
	}
	switch {
	case m.Source != nil:
		fmt.Fprintf(&b, ": source %s", m.Source.Remote)
		if m.Source.UserAgent != "" {
			fmt.Fprintf(&b, " (%s)", printable(m.Source.UserAgent))
		}
		fmt.Fprintf(&b, " connected for %s", seconds(m.Source.ConnectedSeconds))
		switch {
		case m.PlayingFallbackFile:
			fmt.Fprintf(&b, " but has sent no audio yet, playing the fallback file %s", m.FallbackFile)
		case m.PlayingFallback:
			fmt.Fprintf(&b, " but has sent no audio yet, playing the fallback %s", m.Fallback)
		}
	case m.PlayingFallbackFile:
		fmt.Fprintf(&b, ": no source, playing its fallback file %s", m.FallbackFile)
	case m.PlayingFallback:
		fmt.Fprintf(&b, ": no source, playing its fallback %s", m.Fallback)
	default:
		b.WriteString(": no source")
	}
	if m.ContentType != "" {
		fmt.Fprintf(&b, "; plays %s", printable(m.ContentType))
	}
	fmt.Fprintf(&b, "; %d listeners", m.Listeners)
	if m.MaxListeners > 0 {
		fmt.Fprintf(&b, " of at most %d", m.MaxListeners)
	}
	if m.Fallback != "" && (!m.PlayingFallback || m.PlayingFallbackFile) {
		fmt.Fprintf(&b, "; fallback %s", m.Fallback)
	}
	if m.FallbackFile != "" && !m.PlayingFallbackFile {
		fmt.Fprintf(&b, "; fallback file %s", m.FallbackFile)
	}
	if m.Title != "" {
		fmt.Fprintf(&b, "; title %q", m.Title)
	}
	b.WriteString(".")
	return b.String()
}

func (c *ctlClient) listeners(args []string) error {
	var list api.ListenerList
	if err := c.call(http.MethodGet, api.ListenersPath, url.Values{"mount": {args[0]}}, &list); err != nil {
		return err
	}
	if err := c.printf("%s has %d listeners.\n", list.Mount, len(list.Listeners)); err != nil {
		return err
	}
	for _, l := range list.Listeners {
		if err := c.printf("Listener %d: %s (%s), connected for %s, %d bytes sent.\n",
			l.ID, l.Remote, printable(l.UserAgent), seconds(l.ConnectedSeconds), l.BytesSent); err != nil {
			return err
		}
	}
	return nil
}

// act sends an action and prints the sentence the server answers with.
func (c *ctlClient) act(path string, params url.Values) error {
	var res api.Result
	if err := c.call(http.MethodPost, path, params, &res); err != nil {
		return err
	}
	return c.printf("%s\n", res.Message)
}

func (c *ctlClient) kick(args []string) error {
	return c.act(api.KickListenerPath, url.Values{"mount": {args[0]}, "id": {args[1]}})
}

func (c *ctlClient) killSource(args []string) error {
	return c.act(api.KillSourcePath, url.Values{"mount": {args[0]}})
}

func (c *ctlClient) midroll(args []string) error {
	return c.act(api.MidrollPath, url.Values{"mount": {args[0]}})
}

func (c *ctlClient) move(args []string) error {
	return c.act(api.MovePath, url.Values{"mount": {args[0]}, "destination": {args[1]}})
}

func (c *ctlClient) metadata(args []string) error {
	return c.act(api.MetadataPath, url.Values{"mount": {args[0]}, "song": {args[1]}})
}

func (c *ctlClient) reload(_ []string) error {
	var res api.Reloaded
	if err := c.call(http.MethodPost, api.ReloadPath, nil, &res); err != nil {
		return err
	}
	if err := c.printf("%s\n", res.Message); err != nil {
		return err
	}
	for _, l := range []struct {
		what  string
		items []string
	}{
		{"Mounts added", res.MountsAdded}, {"Mounts now listed", res.MountsListed}, {"Mounts removed", res.MountsRemoved},
		{"Mounts kept until their source leaves", res.MountsKept}, {"Mounts whose new buffer_size waits for their next stream", res.BufferPending},
		{"Mounts switched to a new fallback", res.FallbackSwitched}, {"Addresses now listened on", res.ListenAdded},
		{"Addresses no longer listened on", res.ListenRemoved},
		{"Waiting for the next start of Skywave", res.RestartPending},
	} {
		if len(l.items) == 0 {
			continue
		}
		if err := c.printf("%s: %s.\n", l.what, strings.Join(l.items, ", ")); err != nil {
			return err
		}
	}
	return nil
}

// seconds returns n seconds as a duration such as 1h2m3s.
func seconds(n int64) string { return (time.Duration(n) * time.Second).String() }
