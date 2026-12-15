// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package sandbox works out which files a Skywave command may still
// reach, and takes away its access to every other, with Landlock on
// Linux. Elsewhere, or on a kernel without Landlock, it restricts
// nothing.
package sandbox

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"github.com/xogium/skywave/internal/config"
)

// Rules lists what a process may still reach once restricted. Each
// entry is a file or a directory, and covers everything beneath a
// directory. Running programs is never allowed.
type Rules struct {
	// Read lists what the process may read and, for a directory, list.
	Read []string
	// Write lists what the process may also write, and, beneath a
	// directory, create, rename within one directory and remove.
	Write []string
	// Sockets lists the Unix sockets, named by path, that the process
	// may connect to.
	Sockets []string
	// ReadAll lets the process read everything, leaving Read unused:
	// for a command that reads whatever names it is given.
	ReadAll bool
}

// Env is what the rules depend on outside the configuration: the
// environment, and the target of a link.
type Env struct {
	// Getenv returns an environment variable, as os.Getenv does.
	Getenv func(string) string
	// EvalSymlinks returns the name a path leads to after every link,
	// as filepath.EvalSymlinks does.
	EvalSymlinks func(string) (string, error)
}

// systemReads are what the Go runtime and the standard library may read
// while Skywave runs: /etc for name resolution, the local time zone and
// the trusted certificates, which systems keep beneath it and often
// replace by renaming, so that a rule on a file alone would stop
// matching; the time zone database and the certificates that /etc
// links into; and the process's own entries in /proc and its control
// group, which the runtime reads to size itself; of /proc/self, only
// what Skywave's metrics read, and not, for one, its environment.
var systemReads = []string{
	"/etc",
	"/usr/share/zoneinfo",
	"/usr/share/lib/zoneinfo",
	"/usr/lib/locale/TZ",
	"/usr/share/ca-certificates",
	"/usr/local/share/ca-certificates",
	"/usr/share/pki",
	"/var/lib/ca-certificates",
	"/proc/self/statm",
	"/proc/self/fd",
	"/proc/sys/net/core/somaxconn",
	"/sys/fs/cgroup",
	"/dev/urandom",
	"/dev/random",
}

// ErrBlocked is the error of Restrict when the kernel offers Landlock
// but a system call filter, such as a service manager's or a container's,
// refuses its system calls.
var ErrBlocked = errors.New("a system call filter refuses the Landlock system calls")

// etcFiles are the files beneath /etc that the standard library reads
// after a command has restricted itself: for name resolution, which
// reads them again when they change, and for the trusted certificates.
// Many systems make them links out of /etc, such as /etc/resolv.conf to
// /run/systemd/resolve/stub-resolv.conf, and Landlock judges the file a
// link leads to, so the directory of that file is allowed as well; the
// directory, since the programs that keep these files replace them by
// renaming.
var etcFiles = []string{
	"/etc/resolv.conf",
	"/etc/hosts",
	"/etc/nsswitch.conf",
	"/etc/services",
	"/etc/protocols",
	"/etc/localtime",
	"/etc/ssl/cert.pem",
	"/etc/ssl/ca-bundle.pem",
	"/etc/ssl/certs/ca-certificates.crt",
	"/etc/pki/tls/cacert.pem",
	"/etc/pki/tls/certs/ca-bundle.crt",
	"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem",
}

// etcDirs are the directories beneath /etc whose certificates the
// standard library reads, allowed where a link leads too.
var etcDirs = []string{
	"/etc/ssl/certs",
	"/etc/pki/tls/certs",
}

// System returns the rules that every command needs: the system files
// that the Go runtime and the standard library read, those that
// SSL_CERT_FILE, SSL_CERT_DIR and ZONEINFO name, writing to /dev/null,
// and connecting to the socket that NOTIFY_SOCKET names.
func System(env Env) Rules {
	r := Rules{Read: slices.Clone(systemReads), Write: []string{"/dev/null"}}
	for _, name := range []string{"SSL_CERT_FILE", "ZONEINFO"} {
		if v := env.Getenv(name); v != "" {
			r.Read = append(r.Read, v)
		}
	}
	r.Read = append(r.Read, filepath.SplitList(env.Getenv("SSL_CERT_DIR"))...)
	outside := func(p string) bool {
		return !slices.ContainsFunc(systemReads, func(dir string) bool { return beneath(p, dir) })
	}
	for _, f := range etcFiles {
		if real, err := env.EvalSymlinks(f); err == nil && outside(filepath.Dir(real)) {
			r.Read = append(r.Read, filepath.Dir(real))
		}
	}
	for _, d := range etcDirs {
		if real, err := env.EvalSymlinks(d); err == nil && outside(real) {
			r.Read = append(r.Read, real)
		}
	}
	// A name that starts with @ is an abstract socket, which no file
	// rule concerns.
	if s := env.Getenv("NOTIFY_SOCKET"); strings.HasPrefix(s, "/") {
		r.Sockets = append(r.Sockets, s)
	}
	return r.withTargets(env).clean()
}

// Serve returns the rules of skywave serve with the configuration cfg,
// loaded from configPath: those of System, reading the configuration's
// directory and the directory of every file it names, and writing in
// server.state_dir, server.cache_dir and, with admin.edit_config, the
// configuration's directory, the one ConfigHome gives. A directory is
// allowed both under the name the configuration gives and under the one
// its links lead to.
func Serve(cfg *config.Config, configPath string, env Env) Rules {
	r := System(env)
	dirs := ConfigDirs(configPath, env)
	r.Read = append(r.Read, dirs...)
	for _, f := range cfg.Files() {
		r.Read = append(r.Read, filepath.Dir(f.Path))
		if real, err := env.EvalSymlinks(f.Path); err == nil {
			r.Read = append(r.Read, filepath.Dir(real))
		}
	}
	if cfg.Server.StateDir != "" {
		r.Write = append(r.Write, cfg.Server.StateDir)
	}
	if cfg.NeedsCache() && cfg.Server.CacheDir != "" {
		r.Write = append(r.Write, cfg.Server.CacheDir)
	}
	if cfg.Admin.EditConfig {
		r.Write = append(r.Write, ConfigHome(configPath, env))
	}
	return r.withTargets(env).clean()
}

// Command returns the rules of a command that reads read and writes in
// write, as well as what System allows: an entry is a file or a
// directory, and a link counts with the name it leads to.
func Command(env Env, read, write []string) Rules {
	r := System(env)
	r.Read = append(r.Read, read...)
	r.Write = append(r.Write, write...)
	return r.withTargets(env).clean()
}

// Check returns the rules of skywave check: those of Serve, with
// everything that serve may write only read, since check writes
// nothing. With files false, check reads only the configuration file,
// and the directories of the files it names are left out.
func Check(cfg *config.Config, configPath string, env Env, files bool) Rules {
	if !files {
		return Command(env, ConfigDirs(configPath, env), nil)
	}
	r := Serve(cfg, configPath, env)
	r.Read = append(r.Read, slices.DeleteFunc(r.Write, func(p string) bool { return p == "/dev/null" })...)
	r.Write = []string{"/dev/null"}
	return r.clean()
}

// ConfigHome returns the directory that holds the name configPath,
// after the links that lead to that directory but not a link that the
// name itself is: the directory where a command may write the
// configuration. When the name is a link that leads out of it, Landlock
// refuses to write the file the link leads to.
func ConfigHome(configPath string, env Env) string {
	dir := filepath.Dir(absolute(configPath))
	if real, err := env.EvalSymlinks(dir); err == nil {
		dir = absolute(real)
	}
	return dir
}

// ConfigLeavesHome returns the file that configPath leads to, when it is
// a link that leads out of ConfigHome.
func ConfigLeavesHome(configPath string, env Env) (string, bool) {
	real, err := env.EvalSymlinks(configPath)
	if err != nil {
		return "", false
	}
	real = absolute(real)
	return real, filepath.Dir(real) != ConfigHome(configPath, env)
}

// ConfigDirs returns the configuration file's directory, under the name
// given and under the one its link leads to.
func ConfigDirs(configPath string, env Env) []string {
	dirs := []string{filepath.Dir(absolute(configPath))}
	if real, err := env.EvalSymlinks(configPath); err == nil {
		dirs = append(dirs, filepath.Dir(absolute(real)))
	}
	return dirs
}

// withTargets adds, for every entry that is a link, the name it leads
// to, so that a rule names the file Landlock judges as well as the
// name.
func (r Rules) withTargets(env Env) Rules {
	add := func(list []string) []string {
		for _, p := range list {
			if real, err := env.EvalSymlinks(p); err == nil && real != p {
				list = append(list, real)
			}
		}
		return list
	}
	r.Read, r.Write, r.Sockets = add(r.Read), add(r.Write), add(r.Sockets)
	return r
}

// clean makes every entry absolute and clean, sorts each list and
// removes repeats, and drops from Read what Write also allows.
func (r Rules) clean() Rules {
	// The root directory is never allowed: it would allow everything,
	// and it comes only from a file placed directly in it or from a
	// name such as "/" or "." in a setting or a variable, which a
	// configuration that Skywave itself may rewrite could give.
	tidy := func(list []string) []string {
		out := make([]string, 0, len(list))
		for _, p := range list {
			if p != "" && absolute(p) != "/" {
				out = append(out, absolute(p))
			}
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	r.Write, r.Sockets = tidy(r.Write), tidy(r.Sockets)
	r.Read = slices.DeleteFunc(tidy(r.Read), func(p string) bool {
		_, found := slices.BinarySearch(r.Write, p)
		return found
	})
	return r
}

// absolute returns p as an absolute, clean name, or p cleaned when the
// working directory is unknown.
func absolute(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return filepath.Clean(p)
}

// Existing returns r without the entries for which exists is false, as
// Restrict leaves them out.
func (r Rules) Existing(exists func(string) bool) Rules {
	keep := func(list []string) []string {
		return slices.DeleteFunc(slices.Clone(list), func(p string) bool { return !exists(p) })
	}
	return Rules{Read: keep(r.Read), Write: keep(r.Write), Sockets: keep(r.Sockets), ReadAll: r.ReadAll}
}

// Gap is an entry of rules that a restriction does not allow.
type Gap struct {
	// Path is the file or directory.
	Path string
	// Write is true when it must be written, false when only read.
	Write bool
	// Socket is true when it is a socket to connect to.
	Socket bool
}

// Gaps returns the entries of want, among those for which exists is
// true, that a process restricted to r could not use: a read not
// beneath an entry of r.Read or r.Write, a write not beneath an entry of
// r.Write, a socket that is not in r.Sockets. Entries that do not exist
// are left out, since using them fails anyway, and with a clearer
// error.
func (r Rules) Gaps(want Rules, exists func(string) bool) []Gap {
	var gaps []Gap
	check := func(list []string, allowed []string, g Gap) {
		for _, p := range list {
			if exists(p) && !slices.ContainsFunc(allowed, func(a string) bool { return beneath(p, a) }) {
				g.Path = p
				gaps = append(gaps, g)
			}
		}
	}
	check(want.Read, append(slices.Clone(r.Read), r.Write...), Gap{})
	check(want.Write, r.Write, Gap{Write: true})
	check(want.Sockets, r.Sockets, Gap{Socket: true})
	return gaps
}

// beneath reports whether p is dir or a name inside it.
func beneath(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}
