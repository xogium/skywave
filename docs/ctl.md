<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# The ctl command

skywave ctl sends one request to a running server's JSON API and prints the answer as sentences, one per line, so it reads well in a terminal and with a screen reader.
Its form is:

```sh
skywave ctl [flags] command [arguments]
```

It takes these flags, before the command:

- -server is the server's base URL, http://localhost:8000 by default.
  The scheme may be left out, as in example.com:8000; https is used when the URL says so, for a server behind a TLS-terminating proxy.
  With http and a host other than localhost or a loopback address, skywave ctl prints a warning on standard error, since the password then crosses the network unencrypted.
  It never follows a redirect, so that the password is not sent on to another address; it reports the redirect and where it points instead.
- -user is the user name, admin by default: the administrator's, or a mount's source user for the commands about that mount.
- -password-file names a file whose first line is the password, of at most 1024 bytes; a longer line is refused.
  Without it, the password is read from the environment variable SKYWAVE_ADMIN_PASSWORD.
  There is no flag for the password itself, so that it never appears in the process list or the shell history.
- -json prints the server's JSON answer, indented, instead of sentences.

skywave ctl exits with status 0 when the server did what was asked, 1 when the server refused the request or could not be reached, with the server's reason on standard error, and 2 when the command line is invalid or no password was given.
For example:

```sh
read -rs SKYWAVE_ADMIN_PASSWORD
SKYWAVE_ADMIN_PASSWORD=$SKYWAVE_ADMIN_PASSWORD skywave ctl -server http://localhost:8000 mounts
```

The read command takes the password without showing it, and the variable is given to skywave ctl alone, rather than exported to every program the shell starts afterwards.

## Commands

### skywave ctl status

Describes the server, from GET /api/v1/status: its version, how long it has been running, and how many listeners and mounts it has.

### skywave ctl mounts

Lists every mount, from GET /api/v1/mounts, one per line: whether it is listed, its source and how long it has been connected, or the fallback or file it plays, its stream type, its listeners and limit, its fallback, its fallback_file and its title.

### skywave ctl mount

Takes a mount's path and describes that mount, like skywave ctl mounts, from GET /api/v1/mount.
When the source's format gives durations, a second line gives its timing: the audio received, its speed against real time, its current and peak burst, once known, its clock drift and jitter, and while its latest audio is digital silence, how many seconds of it.
For an SRT source, a further line gives its link's round-trip time and latency, and the packets received, found missing, resent and never arrived in time.

### skywave ctl listeners

Takes a mount's path and lists its listeners, from GET /api/v1/listeners: each listener's ID, address, user agent, connection time and bytes sent.

### skywave ctl kick

Takes a mount's path and a listener ID, as skywave ctl listeners shows it, and disconnects that listener, with POST /api/v1/kick-listener.

### skywave ctl kill-source

Takes a mount's path and disconnects its source, with POST /api/v1/kill-source.

### skywave ctl midroll

Takes a mount's path and plays the next of its [mid-roll](rolls.md#mid-rolls) files in the place of its source's stream, with POST /api/v1/midroll.
It prints the name of the file and how long it lasts.

### skywave ctl move

Takes a mount's path and a destination mount's path, and moves the mount's listeners to the destination, with POST /api/v1/move-listeners.

### skywave ctl metadata

Takes a mount's path and a title, and sets the title of the mount's source, with POST /api/v1/metadata, replacing its other fields.
Quote a title that holds spaces.

### skywave ctl reload

Reloads the server's configuration file, with POST /api/v1/reload, and lists the mounts and addresses that changed.
A rejected reload prints each problem on standard error and exits with status 1.
