<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Configuration reference

Skywave reads its configuration from one TOML file.
skywave serve and skywave check take its path with the -config flag; the default is skywave.toml in the current directory.
skywave serve reads the file at startup, and again each time it is told to reload it.

## How the file is read

A key left out takes the default listed below.
Only mount_defaults.source_password_hash is required in every file.
Each [[mount]], [[server.listener]], [[server.srt]], [[tls.certificate]] and [[event_webhook]] table that the file gives has required keys of its own, which are marked as required below.
The smallest valid file is therefore a [mount_defaults] table with a source password hash.

Unknown keys and unknown tables are errors, so a misspelled key is reported instead of silently ignored.
The file may be at most 1 MiB.

Unknown keys, values of the wrong type and invalid values are all reported together, each on its own line in the form file:line:column: message, where the position is that of the key.
A missing key is reported at the table it belongs in, or without a position when that table is missing too.
A TOML syntax error stops reading at that point and is reported on its own.
For example:

```text
skywave.toml:2:1: server.listne is not a known configuration key.
```

The message for a key that belongs in another table names that table.

Durations are strings made of a number and a unit, such as "10s", "1m30s" or "500ms".
The units are ns, us, ms, s, m and h.

## Creating a configuration

skywave config asks questions and writes a first configuration file from the answers:

```sh
sudo -u skywave -- skywave config -config /etc/skywave/skywave.toml
```

The -config flag names the file to make; the default is skywave.toml in the current directory.
The directory must exist, and the file must not: the command never changes a file that is there already.
It runs only as the user that the file's directory belongs to, and otherwise writes nothing and says which user to run it as: someone else who could change the directory could otherwise put a link there that leads the command to write to another file.

Each question is one line of text, with the answer that pressing Return alone gives in square brackets when there is one.
It asks, in this order, for:

- the addresses and the port to accept HTTP on (server.listen);
- when only programs on this machine can connect, whether listeners come through a reverse proxy on it, which server.trusted_proxies then names;
- unless there is such a proxy, the certificate, private key and port of an HTTPS address, if you want one (tls.certificate and server.listener);
- the URL listeners reach the server at (server.public_url);
- the administrator's user name and password, if you want one (admin.user and admin.password_hash), and the directory for two-step sign-in and passkeys (server.state_dir);
- the user name and password of sources (mount_defaults.source_user and mount_defaults.source_password_hash);
- any number of mounts, each with its path, name, description and genre, and another mount or an audio file to play while it has no source (the [[mount]] tables).

Every other key keeps its default.

Each answer is checked at once as skywave check would check it, including that the files it names can be used.
A refused answer is explained and asked again, and the question for the certificate can be left empty to go on without HTTPS.
A file or directory name is relative to the directory of the configuration file.

Passwords are visible as you type them, and each typed one is asked for a second time: when the two differ, both are asked again.
An empty answer makes a random password instead, which is shown once, after the file is written.
The file holds only the hashes of passwords, made as skywave hash-password makes them by default.

Nothing is written until the last question, which sums up the answers, is answered with yes, so pressing Control-C before then leaves nothing behind.
The file is readable only by the user who made it.

Exit status 0 means that the file was written.
Any other status comes with a message that says whether the file was written.

## Changing a configuration

Edit the file, check it, and reload it, as the next sections describe.
The administrator can also change most settings in the web admin once admin.edit_config is true; [Changing the configuration](web-admin.md#changing-the-configuration) describes how.

## Checking a configuration

To validate a file without starting anything, as the user Skywave runs as:

```sh
sudo -u skywave -- skywave check -config /etc/skywave/skywave.toml
```

It prints a confirmation and exits with status 0 when the file is valid.
Otherwise it prints every problem to standard error and exits with status 1.
A file readable only by the user skywave, as [Running as a systemd service](installation.md#running-as-a-systemd-service) recommends for the systemd unit, is checked as that user.

Once the file is valid, skywave check reads the files it names, as starting or reloading Skywave would: the TLS certificates and keys, the listener users, URL key and SRT passphrase files, the relay password files, the audio files that fallback_file, preroll_file, midroll_files and postroll_file name, and state.json in server.state_dir.
When a mount keeps its hls_rewind on disk, it also checks that server.cache_dir is not something other than a directory, but not that Skywave will be able to write there.
It reports those that cannot be used, such as a missing file, a key that does not belong to its certificate, or a state file other users can read, and exits with status 1.
Of the files of the mounts, the relay password files and the certificates, it reports only the first problem of each kind, so run it again after correcting one.
It creates nothing: a state directory that does not exist yet passes, and Skywave makes it when it first stores something in it.
The check reads the files as the user who runs it.
Run it as the user that the configuration's directory belongs to, which is the user Skywave runs as, so that it also shows that Skywave can read every file; run as another user, on Linux, macOS or another Unix, it says so in a note that starts with skywave check: note.
Another note says when SRT is set up only in part: a mount with srt_passphrase_file without any [[server.srt]] table, or the reverse, so that no SRT source could connect.
A third says when a source_user is also admin.user, since [the administration endpoints](admin.md#credentials) then refuse the source's title updates.
A fourth names the addresses with a shoutcast_mount that are not on loopback, since Shoutcast sources send their password and stream unprotected.
A fifth names the mounts whose SRT passphrase is shorter than 20 characters, which can be guessed from a recorded connection, as [What SRT's encryption does not do](security.md#what-srts-encryption-does-not-do) explains; it never shows the passphrase, and is left out with -no-files.

On those systems it also warns of each file, the configuration included, that is in a directory that a user other than root and that owner can change, such as one that a group may write to.
Such a user could put a link to another file in its place, and a command run on it by root or the owner, such as chmod or an editor, would then change the file the link leads to.
The configuration file's own directory is left out when admin.edit_config is true, since Skywave must be able to write there.
Notes and warnings go to standard error, and do not change the exit status.

The -no-files flag checks only the configuration file and reads none of the files it names, for example to check a configuration on another machine than the one it is for.

## Reloading the configuration

Sending SIGHUP to skywave serve, or POST /api/v1/reload as [Administration endpoints](admin.md#post-apiv1reload) describes, makes it read its configuration file again and apply it without closing any connection.
Check the file with skywave check first.
Under the systemd unit, use systemctl reload, as [Running as a systemd service](installation.md#running-as-a-systemd-service) describes: it sends Skywave SIGHUP through the unit's ExecReload, and the journal says whether the reload was accepted.

A reload applies all of the new file or none of it.
Reloads run one at a time, each reading the file when its turn comes, so when a SIGHUP and an API reload arrive together, Skywave ends up running the file as it was when the last of them read it.
When the file cannot be read, has a problem, names a file or directory that cannot be used, or adds an address to server.listen, a [[server.listener]] table or a [[server.srt]] table that cannot be bound, the reload is rejected: each problem is logged as [SW-RELOAD-REJECTED](troubleshooting.md#sw-reload-rejected), and the running configuration stays in effect.
Addresses are bound before anything else changes, so moving a port from one address to another address that overlaps it, such as from 0.0.0.0:8000 to 127.0.0.1:8000, can fail while the old socket is still open; that change needs a restart.

When the reload is accepted, Skywave logs "The configuration was reloaded." with the mounts and listen addresses that were added or removed.
Each key then applies as follows:

- server.listen and the [[server.listener]] tables: new addresses are bound and accept connections; removed ones stop accepting, while the connections they accepted stay open, except those still in their TLS handshake or PROXY header.
  An address written exactly as before keeps its socket, and a changed proxy_protocol applies to the connections it accepts after the reload.
- The [[server.srt]] tables: new addresses are bound and take SRT sources.
  A removed address takes no new source, while the sources it accepted keep streaming; its socket closes once they have all ended, since they share it.
  An address listed again before then takes new sources again on the same socket.
  A changed latency is logged as pending and applies when the address is next bound, at the next start or after it was removed, closed and listed again.
- server.proxy_protocol_from: applies to connections accepted after the reload.
- server.trusted_proxies, server.trusted_origins and server.metrics_from: apply to requests that arrive after the reload.
- server.listener.tls and server.listener.http2: apply to connections the address accepts after the reload.
- server.listener.http3: turned on, the address's UDP port is bound, and a reload whose UDP port cannot be bound is rejected.
  Turned off, the address accepts no new HTTP/3 connection, while those open stay; its UDP socket closes once they have all ended, and an address that turns it on again before then accepts on the same socket.
  The Alt-Svc header follows at once.
- The [[tls.certificate]] tables: every certificate is loaded again, and a reload that names one that cannot be loaded is rejected.
  The new certificates apply to the next TLS handshake; open connections keep theirs.
- server.read_header_timeout and server.max_header_bytes: connections accepted after the reload use the new values, including for their PROXY header; open connections keep the values they were accepted with.
- server.request_body_timeout: applies to request bodies read after the reload.
- server.listener_write_timeout: applies to every listener's next write; over HTTP/2, the limit on a whole connection applies to connections accepted after the reload.
- server.listener_send_buffer: applies to listeners that connect after the reload.
- server.max_listeners, server.max_listeners_per_address and max_listeners: apply to listeners and metadata event streams that connect after the reload; those beyond a lowered limit stay connected.
- server.max_connections_per_address: applies to connections accepted after the reload; open connections stay.
- server.listener.shoutcast_mount and shoutcast_id: apply to Shoutcast sources that connect after the reload; one already streaming stays connected.
- server.allow_private_destinations: applies at once, to the connections that Skywave makes after the reload.
- server.max_mounts: applies to mounts created after the reload; mounts beyond a lowered limit stay.
- server.shutdown_timeout: applies to the next shutdown.
- server.public_url, server.art_max_bytes and server.art_total_bytes: apply to cover art sent after the reload; server.public_url also to security keys used after the reload.
  Art already stored stays, and the artwork_url fields already set keep their address.
- server.memory_limit: applies at once; removing it restores the limit Skywave started with.
- log.level and log.format: apply from the next log line.
- admin.edit_config: applies to requests that arrive after the reload.
- admin.user and admin.password_hash: apply to requests that arrive after the reload.
  Removing the password hash disables the administrator.
- server.state_dir: state.json is read again, from the new directory if it changed, and applies to sign-ins after the reload; a state file that cannot be used rejects the reload.
  Skywave also reads the file again whenever another program replaces it, without a reload.
- server.cache_dir: applies when the first mount with a rewind on disk is configured; once the directory is in use, another one applies when Skywave next starts, which it logs.
- While Landlock restricts Skywave, a reload that needs a file or directory that it did not allow when Skywave started is rejected, and says to restart Skywave, as [Restricting Skywave with Landlock](security.md#restricting-skywave-with-landlock) describes.
- hls_rewind and hls_rewind_storage: a longer rewind grows with the segments cut from then on, since a segment that left a playlist never comes back to it, and a shorter one drops the oldest at once; storage changed to disk also moves the older segments out of memory, a few with each new segment, and storage changed to memory applies to the segments cut from then on.
- admin.require_two_step: applies to sign-ins after the reload; an administrator already signed in stays signed in.
- source_user and source_password_hash: apply to sources and requests that log in after the reload; a source already streaming stays connected, and can still update its metadata with the user name and password it connected with, as [Changing a source password](security.md#changing-a-source-password) describes.
- srt_passphrase_file: the file is read again, even when its name has not changed, and applies to SRT sources that connect after the reload; a file that cannot be used rejects the reload, and an SRT source already streaming stays connected.
- buffer_size: applies when the mount's stream next starts, when a source connects whose stream cannot continue the running one or after the mount has been without a stream; the running stream keeps its buffer, and Skywave logs that the new size is pending.
- hls, hls_segment, hls_window and hls_part: apply at once, except that a larger hls_window, like a longer rewind, is filled by the segments cut from then on; turning hls on starts cutting segments from the running stream, and turning it off drops those the mount has.
- relay_url and relay_password_file: a new relay starts, one whose address or password changed connects again, and removing relay_url stops the relay and ends its stream.
  The password file is read again, even when its name has not changed, and one that cannot be used rejects the reload.
- stream_name, stream_description, stream_genre, stream_url, stream_public and stream_bitrate: apply to listeners that connect after the reload, and to the public pages and statuses at once.
- public_page and public_songs: apply to requests that arrive after the reload.
- burst_size, icy_metaint, max_listener_duration, listener_allow_from, listener_deny_from, listener_users_file, listener_url_key_file and listener_webhook_url: apply to listeners that connect after the reload; connected listeners stay.
  Every users file and key file is read again, even when its name has not changed, and a file that cannot be used rejects the reload.
  A new key makes every link signed with the old one invalid.
- source_timeout, drift_warning_ppm, silence_warning, unpaced_source, unpaced_allowance and dejitter_buffer: apply to sources that connect after the reload.
- on_source_conflict: applies to the next source that connects while the mount has one.
- metadata_history: applies at once; a lower value drops the oldest entries.
- song_log: applies at once; a lower value drops the songs that ended too long ago, and 0s empties the log.
  Listeners that connect after it is turned off are no longer told their position.
- reconnect_grace: applies the next time the mount's source leaves.
- The [[event_webhook]] tables: apply to events after the reload, including the reload's own reload_applied event.
  A webhook whose three keys are unchanged keeps the events still waiting to be sent; the waiting events of a removed or changed webhook are dropped.
- fallback: a mount without a source switches its listeners to the new fallback at once, under the usual rules of [Fallbacks](mounts-and-fallback.md#fallbacks); when the fallback is removed, their stream ends and they are disconnected.
  If the mount is still waiting out its reconnect_grace for its source to return, a full reconnect_grace starts again first.
  Skywave logs the switch.
  A mount with a source keeps playing it and uses the new fallback once the source leaves.
- fallback_file and fallback_file_title: every file is read again, even when its name has not changed, and one that cannot be used rejects the reload.
  When the file's content or the title changed, they apply as a changed fallback does, and a mount that was playing its file starts the new one from its beginning; otherwise the file plays on.
- preroll_file, preroll_title, preroll_repeat_after, midroll_files, midroll_title, midroll_interval, postroll_file and postroll_title: every file is read again, as for fallback_file.
  The pre-roll's keys apply to listeners that connect afterwards, and the post-roll's to every listener who has not begun to hear it.
  The mid-rolls' apply to the next file that starts; one that plays goes on to its end.

A [[mount]] table added by the reload creates its mount, which starts playing its fallback or its fallback_file if it has one.
A [[mount]] table removed by the reload removes its mount, disconnecting the listeners of a fallback it played, unless a source is streaming to it: the mount then stays, with its source and listeners, until the source leaves.
Skywave logs that it was kept.
A relay is the exception: removing the table of a mount with a relay_url stops the relay, which ends the stream and removes the mount.
A kept mount keeps the settings of its removed table, including its source password and its listener access rules, so removing a table never opens a private mount to more listeners or sources than before.
It takes no new source, even with on_source_conflict set to "replace": a source that connects to it is refused and logged as [SW-SOURCE-MOUNT-REMOVED](troubleshooting.md#sw-source-mount-removed).
When its source leaves, the mount is removed at once and its listeners are disconnected, without waiting for its reconnect_grace or playing its fallback; Skywave logs that it was removed.
A source that connects to the path after that is treated under the current configuration, as for any other path.
Removing a table therefore does not end a stream or revoke access by itself: to cut off a mount's source at once, also disconnect it with skywave ctl kill-source or POST /api/v1/kill-source, which [Administration endpoints](admin.md#post-apiv1kill-source) describes.
Other mounts created on the fly take the new mount_defaults, and one whose path a [[mount]] table now lists becomes that listed mount, keeping its source and listeners and taking that table's settings.

## The server table

The [server] table holds network and connection settings.

Besides these keys, skywave serve closes a connection that takes longer than 30 seconds to write a response, or that stays idle for 30 seconds between requests.

### server.listen

Type: a list of strings.

Default: `["0.0.0.0:8000", "[::]:8000"]`

The TCP addresses skywave serve accepts plain connections on.
No address may appear twice, here or in a [[server.listener]] table, however it is written, and server.listen and the [[server.listener]] tables together must name at least one address; set server.listen to [] to listen only on the addresses of [[server.listener]] tables.

Each address is written as host:port, with a port between 1 and 65535.
The host part can be an IP address, a host name, or left out:

- "192.0.2.10:8000" listens on one IPv4 address, and "0.0.0.0:8000" on every IPv4 address of the machine.
- "[2001:db8::1]:8000" listens on one IPv6 address, and "[::]:8000" on every IPv6 address.
  IPv6 addresses are written in brackets.
- "stream.example.com:8000" listens on one of the addresses the name resolves to.
- ":8000", with the host left out, listens on every IPv4 and IPv6 address through a single socket.

An IPv4 address only ever accepts IPv4 connections and an IPv6 address only IPv6 ones, so "0.0.0.0:8000" and "[::]:8000" can be listed together, as the default does. ":8000" already covers both families, so it is refused together with "0.0.0.0" or "[::]" on the same port: the second address would fail to bind.

On a machine with IPv6 disabled, the default fails to bind "[::]:8000"; set server.listen to ["0.0.0.0:8000"] there.

### server.shutdown_timeout

Type: a duration string.

Default: `"10s"`

When skywave serve receives SIGINT or SIGTERM, it stops accepting connections, disconnects every source and listener at once, and waits up to this long for other open connections to finish before closing them.
Must be greater than zero.

### server.read_header_timeout

Type: a duration string.

Default: `"10s"`

How long a client may take to send a complete request head before skywave serve closes the connection.
On a TLS address, the TLS handshake must also finish within this time, before the request head's own time starts, and so must the PROXY header on an address that expects one.
Over HTTP/2 it bounds the TLS handshake and the PROXY header only: an HTTP/2 connection carries many requests, and one on which no request head is complete is closed once it has been idle for 30 seconds.
Must be at least 1s.

### server.request_body_timeout

Type: a duration string.

Default: `"10s"`

How long the body of a request to the JSON API, /admin or a mount's metadata endpoint may go without sending anything before Skywave stops reading it, answers 408 and closes the connection.
Whatever this is set to, such a body must arrive in full within 60 seconds of Skywave starting to read it.
Bodies sent by sources are bounded by mount.source_timeout instead.
Must be greater than zero.

### server.max_header_bytes

Type: an integer.

Default: `16384`

The largest request head skywave serve accepts, in bytes; a larger one is answered with status 431.
Over HTTP/1.1, up to 4096 bytes more may pass.
Must be between 1024 and 1048576.

### server.listener_write_timeout

Type: a duration string.

Default: `"10s"`

How long a listener may take to accept one write of stream data.
A listener that takes longer has stopped reading and is disconnected, so it cannot hold anything up.
Over HTTP/2 it also bounds how long a connection may accept no data at all while Skywave has some to send it: such a connection is closed, with every request it carries.
Must be greater than zero.

### server.listener_send_buffer

Type: an integer.

Default: `65536`

The size of the operating system's send buffer for each listener connection, in bytes.
It does not apply to HLS, or to listeners over HTTP/2.
A modest buffer keeps memory use per listener low; the operating system may round the value or cap it at its own limit.
0 keeps the operating system's default.
Otherwise it must be between 4096 and 16777216.

### server.max_listeners

Type: an integer.

Default: `10000`

The most listeners connected at once, across every mount.
A listener that would go over the limit is refused with status 503.
The same number limits the metadata event streams open at once, counted apart from listeners; see [Metadata](metadata.md).
At startup, Skywave warns if the open-file limit is too low for this many listeners; see [File descriptor limits](installation.md#file-descriptor-limits).
Must be between 1 and 1048576.

### server.max_listeners_per_address

Type: an integer.

Default: `32`

The most listeners one address may have connected at once, across every mount, counting each HLS session as one.
An IPv4 address counts on its own, and an IPv6 address together with the rest of its /64, since one host usually holds a whole /64.
A listener that would go over the limit is refused with status 503, and Skywave logs [SW-LISTENER-LIMIT](troubleshooting.md#sw-listener-limit).
The same number limits the metadata event streams one address may have open, counted apart from listeners.
Behind a proxy, the address is the client's, from the PROXY protocol or X-Forwarded-For when they are set up; otherwise every client of the proxy shares the proxy's address and its limit.
0 sets no such limit.
Must be between 0 and 1048576.

### server.max_connections_per_address

Type: an integer.

Default: `64`

The most connections one address may have open at once, of every kind: listeners, sources, administration requests and idle connections kept open between requests.
An IPv4 address counts on its own, and an IPv6 address together with the rest of its /64.
A connection over the limit is closed as soon as it is accepted, before anything is read from it, and Skywave logs [SW-CONNECTION-LIMIT](troubleshooting.md#sw-connection-limit), at most once a minute for each address.
The same number limits how many HLS segments kept on disk one address may be loading at once, which over HTTP/2 can be many on one connection; a request beyond it gets status 503, and [SW-HLS-FILE-LIMIT](troubleshooting.md#sw-hls-file-limit) is logged.
On an address with proxy_protocol, the address counted is the client's, from the PROXY header.
Connections from the addresses in server.trusted_proxies and server.proxy_protocol_from themselves are not counted, since each carries many clients.
0 sets no such limit.
Must be between 0 and 1048576.

### server.max_mounts

Type: an integer.

Default: `100`

The most mounts created on the fly that may exist at once.
A source that connects to a valid path with no [[mount]] table creates a mount there with the settings in [mount_defaults], and the mount is removed when that source disconnects and no source connects again within the mount's reconnect_grace.

Once this many such mounts exist, a source that would create another is refused with status 503.
Mounts listed in [[mount]] tables do not count.

Set it to 0 to allow only the listed mounts; a source for any other path is then refused with status 404.
Must be between 0 and 65536.

### server.public_url

Type: a string.

Default: `""`

The address listeners reach the server at, such as "https://radio.example.com", which Skywave puts before the path of cover art it stores to make the artwork_url field.
The web admin also registers security keys and passkeys for its host, and accepts them only from pages at its origin; see [Security keys and passkeys](web-admin.md#security-keys-and-passkeys).
Set it when sources reach Skywave at another address than listeners do, such as an internal one, so that players fetch the art from the right place.
Skywave's own pages load that art from the address they were opened at instead, unless server.public_url ends in a path.
Left empty, artwork_url is the path alone, such as /art/live/{hash}.jpg, which a web page resolves against its own address.
It must be an absolute http or https URL with a host and without a user name, query or fragment, at most 512 bytes; it may end in a path, such as "https://example.com/radio", when a proxy serves Skywave below one, and a slash at its end is dropped.
Keys need it to be https, or http with the host localhost, and a domain name rather than an IP address; otherwise the web admin offers no keys.
Changing its host makes every registered key stop working.
See [Metadata](metadata.md).

### server.art_max_bytes

Type: an integer.

Default: `1048576`

The most bytes one cover art image may take.
An update with a larger image is refused with status 413.
Must be between 1 and 8388608.
See [Cover art](metadata.md#cover-art).

### server.art_total_bytes

Type: an integer.

Default: `67108864`

The most bytes all stored cover art may take together, across every mount.
An update whose image would pass this total is made without the image.
Each mount's images may also take at most its metadata_history plus 2 times server.art_max_bytes.
Must be between server.art_max_bytes and 4294967296, or 2147483647 on a 32-bit system.
See [Cover art](metadata.md#cover-art).

### server.memory_limit

Type: an integer.

Default: `0`

A soft limit, in bytes, on the memory the Go runtime that runs Skywave may use, or 0 to keep the limit Skywave started with: the one the GOMEMLIMIT environment variable sets, or none.
Must be 0 or at least 67108864, 64 MiB, the memory one password check takes with the default costs.

Without a limit, the garbage collector lets the heap grow to about twice the memory in use before it collects, so Skywave usually holds about twice what it needs.
As Skywave nears the limit, the collector runs more often to stay below it, which keeps its memory, and short peaks such as every source logging in after a restart, smaller, at the cost of more processor time for collections.
It is a soft limit: Skywave never fails or refuses anything because of it, but set below what Skywave needs it makes the collector run almost constantly.
Setting it overrides GOMEMLIMIT.
The metric skywave_go_memory_limit_bytes reports the limit in force.
See [Limiting memory](installation.md#limiting-memory).

### server.state_dir

Type: a string.

Default: `""`

The directory where Skywave keeps what it must remember across restarts, in a file named state.json: for now, the web admin's TOTP setups and security keys, which [Authenticator apps](web-admin.md#authenticator-apps) describes.
A relative name is relative to the configuration file's directory.
Skywave makes the directory, with mode 0700, when it first stores something in it, such as a user's TOTP setup, or when it starts restricted by Landlock, which allows only directories that exist; reloading and skywave reset-two-step never make it.
Empty keeps no state, and the web admin then offers no TOTP and no keys.

state.json holds TOTP secrets, so Skywave writes it with mode 0600 and refuses to start, or to reload, when it can be read or written by other users than its owner, when it cannot be read, or when it is not valid.
It also refuses a directory that other users than its owner can write to, since they could replace the file with one of their own.
Windows has no such modes, so Skywave makes neither check there, and a file it writes gets the permissions that its directory passes on: let only the user Skywave runs as, and administrators, open that directory.
Skywave replaces the file whole on every change, by writing a new file next to it and renaming it, so a crash leaves either the old file or the new one.
While it reads, changes and writes the file, Skywave holds a lock on an empty file named .state.lock in the same directory, which it creates with mode 0600 and leaves in place, so that the server and skywave reset-two-step never undo each other's changes.
The operating system releases the lock when the process that holds it ends, so a crash never leaves it held.
Back it up with the configuration; without it, every user's TOTP is off, their recovery codes no longer work, and their keys are forgotten.
If it disappears while Skywave runs, Skywave logs [SW-STATE-MISSING](troubleshooting.md#sw-state-missing) the next time it reads it.

### server.cache_dir

Type: a string.

Default: `"/var/cache/skywave"`

The directory for the HLS segments of mounts whose hls_rewind is kept on disk, as [Where the rewind is kept](hls.md#where-the-rewind-is-kept) describes.
It is used only when there is such a mount, or when [mount_defaults] sets one for mounts created on the fly; Skywave then makes it, with mode 0700, if it does not exist, and does not start, or rejects the reload, when it cannot use it.
A relative name is relative to the configuration file's directory.
Skywave keeps the segments in the directory skywave-hls inside it, which it empties when it starts and stops, and keeps an empty lock file, .skywave-hls.lock, beside it.
It touches nothing else there.
Two running servers cannot share one cache_dir.
It must not be empty while a mount keeps its rewind on disk.

### server.proxy_protocol_from

Type: a list of strings.

Default: `[]`

The proxies allowed to connect to a listener that expects PROXY headers, as IP addresses such as "192.0.2.10" or CIDR ranges such as "192.0.2.0/24" or "2001:db8::/48".
A connection from any other address to such a listener is closed without reading anything and logged as [SW-PROXY-REFUSED](troubleshooting.md#sw-proxy-refused).
It must name at least one proxy when a [[server.listener]] table sets proxy_protocol, and has no effect otherwise.
See [Securing a server](security.md).

### server.metrics_from

Type: a list of strings.

Default: `["127.0.0.1", "::1"]`

The addresses that may read the Prometheus metrics at /metrics, as IP addresses such as "192.0.2.10" or CIDR ranges such as "192.0.2.0/24" or "2001:db8::/48".
A request that came through a proxy, as its X-Forwarded-For, Forwarded or X-Real-IP header shows, is refused unless the proxy is in server.trusted_proxies and names a client in X-Forwarded-For whose address is listed here, since the address it comes from is the proxy's, shared by everyone the proxy serves.
A proxy that adds none of these headers cannot be told from a client of its own machine: with the default, everyone who reaches such a proxy on the same machine may read the metrics, so make the proxy send X-Forwarded-For, list it in server.trusted_proxies, or keep it from forwarding /metrics.
A request from any other address is refused with status 403 and logged as [SW-METRICS-REFUSED](troubleshooting.md#sw-metrics-refused), and one through a proxy as described above as [SW-METRICS-PROXY-REFUSED](troubleshooting.md#sw-metrics-proxy-refused).
An empty list refuses everyone.
See [Monitoring](monitoring.md#get-metrics).

### server.trusted_proxies

Type: a list of strings.

Default: `[]`

The HTTP reverse proxies whose X-Forwarded-For header Skywave believes, as IP addresses such as "192.0.2.10" or CIDR ranges such as "192.0.2.0/24" or "2001:db8::/48".
When a request comes from one of them, Skywave reads the addresses in its X-Forwarded-For headers from the last to the first, skips those that are also listed here, and takes the first address that is not as the client's address, with port 0.
It then uses that address wherever it uses a connection's address: in logs, listener lists, server.max_listeners_per_address and the password backoff.
The proxy's own connections are not counted against server.max_connections_per_address, since Skywave cannot know their clients when it accepts them.

A request from any other address keeps its own address, whatever header it sends.
Other forwarding headers, such as Forwarded and X-Real-IP, are ignored.
See [X-Forwarded-For](security.md#x-forwarded-for).

### server.trusted_origins

Type: a list of strings.

Default: `[]`

The web origins, such as "https://panel.example.com", whose pages may make a browser send Skywave requests that change something.
Each must be a scheme, a host and, when it is not the scheme's default, a port, exactly as browsers send them in the Origin header, with no path.

Skywave refuses with status 403 any request that a browser sends for a page of another origin than its own or one listed here:

- when its method is not GET, HEAD or OPTIONS;
- for the /admin/ actions that change something although they use GET: /admin.cgi, /admin/metadata, /admin/killclient, /admin/killsource and /admin/moveclients.

A browser sends credentials it has cached with such requests, so otherwise any page could make an administrator's browser act for it.
Encoders, scripts and skywave ctl are not browsers and are not affected.

An origin here with the same host as server.public_url, such as "https://radio.example.com:8443" for a TLS listener on port 8443, also lets the web admin's security keys and passkeys work at that origin; see [Security keys and passkeys](web-admin.md#security-keys-and-passkeys).
Origins of other hosts, and http origins other than localhost, are not used for keys.
See [Securing a server](security.md).

### server.allow_private_destinations

Type: a boolean.

Default: `false`

Whether relays and event webhooks may connect to addresses of this machine and of private networks: loopback addresses such as 127.0.0.1 and ::1, the private IPv4 ranges 10.0.0.0/8, 172.16.0.0/12 and 192.168.0.0/16, link-local addresses such as 169.254.169.254 and fe80::/10, unique local IPv6 addresses in fc00::/7, multicast addresses, and unspecified ones such as 0.0.0.0 and ::.
An IPv4 address written in IPv6, such as ::ffff:127.0.0.1, counts as the IPv4 address.
By default they may not, so that a relay_url or an [[event_webhook]] url cannot be used to reach services that only this machine or its network can reach.

Skywave checks the address of every connection it is about to open, after the host name was resolved, so a redirect to such an address and a host name that resolves to one, even only on a later lookup, are refused too.
A refusal is logged as [SW-DESTINATION-REFUSED](troubleshooting.md#sw-destination-refused), and no request is sent.
Set it to true to relay from a server on your own network, or to send events to a service on this machine.
It does not apply to listener_webhook_url.

The web admin cannot change it; set it in the file, and reload.
See [Securing a server](security.md#connections-to-private-addresses).

## The server listener tables

A [[server.listener]] table adds one address to listen on with options of its own, next to the plain addresses of server.listen.
Write one table per address; the file may have none.
For example, this listens for plain connections on port 8000 and for connections through a proxy that sends PROXY headers on port 8001 of the loopback address:

```toml
[server]
listen = ["0.0.0.0:8000"]
proxy_protocol_from = ["127.0.0.1"]

[[server.listener]]
address = "127.0.0.1:8001"
proxy_protocol = true

[mount_defaults]
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"
```

A problem in a table is reported with the table's position in the file, counting from 1, as server.listener[2].address.

### server.listener.address

Type: a string.

Default: none; this key is required.

The TCP address to accept connections on, written as for server.listen.
No address may appear twice, here or in server.listen.

### server.listener.proxy_protocol

Type: a boolean.

Default: `false`

Whether every connection to this address starts with a PROXY protocol header, version 1 or 2, in which a proxy gives the address of the client it is passing on.
Skywave then uses the client's address, instead of the proxy's, wherever it uses a connection's address: in logs, listener lists, per-address limits, server.max_connections_per_address included, and the password backoff.
A connection must come from an address in server.proxy_protocol_from and send its header within server.read_header_timeout; otherwise it is closed and logged as [SW-PROXY-REFUSED](troubleshooting.md#sw-proxy-refused) or [SW-PROXY-HEADER-INVALID](troubleshooting.md#sw-proxy-header-invalid).
Skywave never guesses whether a header is there, so only a proxy that sends one on every connection may use this address.
See [Securing a server](security.md).

### server.listener.tls

Type: a boolean.

Default: `false`

Whether this address accepts TLS connections, with the certificates of the [[tls.certificate]] tables, instead of plain ones.
At least one [[tls.certificate]] table is needed when any table sets it.
TLS connections use TLS 1.2 or later, with only AEAD cipher suites over TLS 1.2, and HTTP/1.1, unless http2 is set as well; without it, clients that offer HTTP/2 are answered with HTTP/1.1.
With proxy_protocol as well, the PROXY header comes first, then the TLS connection.
See [Securing a server](security.md).

### server.listener.shoutcast_mount

Type: a string.

Default: `""`

When set, this address takes Shoutcast sources instead of HTTP: each connection is a source that logs in with a password line, and the stream follows.
Sources that give no stream ID stream to this mount path, as do those that give stream ID 1 when no mount has the shoutcast_id 1.
Those that give another stream to the [[mount]] whose shoutcast_id it is, and are refused when there is none.
The path must follow the rules for mount.path, and may name a listed mount or one that sources create on the fly.
Shoutcast encoders connect to one more than the port they are given, so give them this address's port minus one.
It cannot be combined with tls, so sources send their password and stream unprotected, which skywave check says in a note unless the address is on loopback.
A reload that changes it applies to new connections; connected sources keep streaming.
Empty, the default, makes the address an HTTP address.
See [Shoutcast sources](sources.md#shoutcast-sources).

### server.listener.http2

Type: a boolean.

Default: `false`

Whether this TLS address also offers HTTP/2, to clients that ask for it while the TLS connection is set up; others keep HTTP/1.1.
It needs tls on the same table.
Sources, listeners, HLS, metadata and the API all work over HTTP/2.
One connection may have 100 requests under way at once.
On HTTP/2, a PUT from a source always carries its stream as a framed body, and a SOURCE request does too.

A listener on an HTTP/2 connection costs more than one on HTTP/1.1, because Go's HTTP/2 server keeps state of its own for each connection: in Skywave's load test, about 33 KB of Go heap and 28 KB of goroutine stack per listener, against about 11 KB and 3 KB over TLS with HTTP/1.1, and about one memory allocation for each chunk of audio sent.
Leave it off on an address that serves many listeners, unless its clients need HTTP/2.
See [Securing a server](security.md).

### server.listener.http3

Type: a boolean.

Default: `false`

Whether this TLS address also accepts HTTP/3, which runs over QUIC on UDP: Skywave binds the UDP port with the same address and port number as the TCP one, so a firewall must let UDP through to that port as well.
It needs tls on the same table, and cannot be combined with proxy_protocol, since a proxy that sends PROXY headers passes on TCP only; no [[server.srt]] table may name the same address.
Clients learn that the address offers HTTP/3 from an Alt-Svc header on every answer it sends over TLS and TCP, a listener's stream included, which they may remember for a day; browsers then try HTTP/3 for their next requests, and go back to TCP on their own when UDP does not get through.
QUIC always uses TLS 1.3, with the certificates of the [[tls.certificate]] tables, and Skywave does not accept 0-RTT data, which could be replayed.
Sources, listeners, HLS, metadata and the API all work over HTTP/3.
One connection may have 100 requests under way at once, and is closed after at most 30 seconds without receiving anything from its client.
Skywave asks a client it has heard nothing from for 15 seconds to answer, so a listener that waits through a silence, such as a long reconnect_grace, stays connected.
HTTP/3 connections count against server.max_connections_per_address, as TCP connections do; they share the address's UDP socket, so they take no file descriptor each.
The system's limit on UDP receive buffers can be too low for heavy HTTP/3 traffic, which Skywave logs as [SW-HTTP3-UDP-BUFFER-SMALL](troubleshooting.md#sw-http3-udp-buffer-small).

A listener on an HTTP/3 connection costs more than one over HTTP/2, because the QUIC implementation keeps state of its own for each connection and encrypts each packet on its own: in Skywave's load test, about 45 to 50 KB of Go heap, about 30 KB of goroutine stack and six goroutines per listener, and about eight memory allocations for each chunk of audio sent.
Leave it off on an address that serves many listeners, unless its clients gain from HTTP/3.
See [Securing a server](security.md).

## The server SRT tables

A [[server.srt]] table adds one UDP address that takes sources streaming over SRT (Secure Reliable Transport), which resends lost packets and encrypts the stream.
Write one table per address; the file may have none.
An SRT address takes only sources: listeners connect to the HTTP addresses as usual.
For example, this takes SRT sources on UDP port 9000 of every IPv4 address, for the mount /live:

```toml
[server]
listen = ["0.0.0.0:8000"]

[[server.srt]]
address = "0.0.0.0:9000"

[mount_defaults]
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"

[[mount]]
path = "/live"
srt_passphrase_file = "/etc/skywave/live.srt"
```

Only [[mount]] tables that set srt_passphrase_file take SRT sources.
[SRT sources](sources.md#srt-sources) describes how an SRT source names its mount and what it may send.
A problem in a table is reported with the table's position in the file, counting from 1, as server.srt[2].address.

### server.srt.address

Type: a string.

Default: none; this key is required.

The UDP address to take SRT sources on, written as for server.listen.
No address may appear in two [[server.srt]] tables; it may share its port number with a TCP address of server.listen or a [[server.listener]] table, since SRT uses UDP.
A firewall in front of Skywave must let UDP through to this port.

### server.srt.latency

Type: a duration string.

Default: `"120ms"`

How long SRT holds each packet that arrives at this address before passing it on, so that packets lost on the way can be sent again in time.
Raise it for sources on links that lose packets or have a long round-trip time; it adds the same delay to the stream.
A source that asks for a longer latency than this gets the latency it asks for.
Must be between 20ms and 8s.

## The tls table

The [[tls.certificate]] tables name the certificates that the addresses with server.listener.tls present.
Write one table per certificate.
A client that asks for a host name, as browsers and players do, gets the first certificate that names it, directly or through a wildcard such as *.example.com, which covers one label; a client that asks for none, or for a name no certificate names, gets the first certificate.

Skywave loads every certificate when it starts and when it reloads its configuration, and refuses to start, or rejects the reload, if one cannot be loaded.
It also checks the files every minute and loads a certificate again when either of its files has changed, so a renewed certificate is used without a reload; if the new files cannot be loaded, the old certificate stays and Skywave logs [SW-TLS-RELOAD-FAILED](troubleshooting.md#sw-tls-reload-failed).
Connections keep the certificate they started with.

For example, with certificates kept in /etc/skywave:

```toml
[server]
listen = []

[[server.listener]]
address = "0.0.0.0:8443"
tls = true

[[tls.certificate]]
certificate_file = "/etc/skywave/stream.example.com.crt"
key_file = "/etc/skywave/stream.example.com.key"

[mount_defaults]
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"
```

### tls.certificate.certificate_file

Type: a string.

Default: none; this key is required.

The PEM file holding the certificate, followed by any intermediate certificates that clients need to trust it, as in the fullchain.pem file that certbot writes.
A relative name is relative to the directory of the configuration file.

### tls.certificate.key_file

Type: a string.

Default: none; this key is required.

The PEM file holding the certificate's private key.
It must belong to the certificate in certificate_file.
A relative name is relative to the directory of the configuration file.
Keep it readable only by the user Skywave runs as.

## The log table

The [log] table controls what skywave serve logs and how.
Problems in the configuration that stop Skywave from starting are always logged in the text format, because the file has not been read yet; those of a rejected reload use the format in force.
[Logs](monitoring.md#logs) describes both formats.

### log.level

Type: a string.

Default: `"info"`

The least severe level written: one of "debug", "info", "warn" or "error".
Lines below this level are left out.

### log.format

Type: a string.

Default: `"text"`

The log format: "text" for readable lines, or "json" for one JSON object per line.

## The admin table

The [admin] table holds the user name and password of the administrator, who may use the [JSON API](admin.md#the-json-api), the other [administration endpoints](admin.md) and [the web admin](web-admin.md).
Without admin.password_hash, those endpoints accept no administrator: requests that need one are refused with status 403, while requests about a single mount still accept that mount's source user name and password.

### admin.user

Type: a string.

Default: `"admin"`

The administrator's user name.
It may not contain a colon or a line break and is at most 128 bytes.

### admin.password_hash

Type: a string.

Default: `""`

The argon2id hash of the administrator's password, in the PHC string format that skywave hash-password prints.
Empty turns administrator access off.
See [Securing a server](security.md).

### admin.require_two_step

Type: a boolean.

Default: `false`

Whether the administrator must use a second step in the web admin: TOTP, a security key or a passkey.
When true, an administrator who signs in with the password and has none yet is shown only the pages that set one up, and cannot turn off or remove the last one.
It needs server.state_dir.
It does not affect the JSON API, skywave ctl or the Icecast-compatible endpoints, which take the password alone; see [Securing a server](security.md).

### admin.edit_config

Type: a boolean.

Default: `false`

Whether the administrator can change this configuration file on the Configuration pages of the web admin, which save it and reload.
When false, those pages show the settings without letting anyone change them.
Skywave must be able to write to the directory of the file; [Changing the configuration](web-admin.md#changing-the-configuration) describes the pages, [Running as a systemd service](installation.md#running-as-a-systemd-service) how to allow that under systemd, and [Securing a server](security.md) what it means for security.
Under Landlock, Skywave writes only in the directory that holds the name given with -config: when that name is a link to a file in another directory, the pages cannot save, and Skywave logs [SW-LANDLOCK-CONFIG-LINK](troubleshooting.md#sw-landlock-config-link) at start.

## The mount_defaults table

A mount is a path that one source streams to and listeners play from.
The [mount_defaults] table holds the settings that every mount uses unless a [[mount]] table for its path says otherwise.
A mount does not need a [[mount]] table: a source can connect to any valid path, and Skywave creates a mount there with these settings, as long as server.max_mounts allows it.
[Connecting sources](sources.md) describes how sources connect to a mount, and [Mounts and listeners](mounts-and-fallback.md) how listeners play it.

### mount_defaults.source_user

Type: a string.

Default: `"source"`

The user name a source must give.
It may not contain a colon or a line break and is at most 128 bytes.

### mount_defaults.source_password_hash

Type: a string.

Default: none; this key is required.

The argon2id hash of the password a source must give, in the PHC string format that skywave hash-password prints.
The password itself is never stored in the file.
See [Securing a server](security.md).

### mount_defaults.source_timeout

Type: a duration string.

Default: `"10s"`

How long a connected source may send nothing before skywave serve disconnects it.
Must be greater than zero.

### mount_defaults.buffer_size

Type: an integer.

Default: `1048576`

How many bytes of the most recent stream data the mount keeps in memory.
A listener that falls further behind than this is disconnected.
Must be between 65536 and 67108864.

The mount keeps the stream as the frames or Ogg pages its source sends, and holds at most buffer_size / 64 of them.
Frames and pages of 64 bytes or more therefore fill buffer_size: MP3 and AAC frames are about 100 bytes at 32 kbit/s, and an Ogg page carrying one 20 ms Opus packet is about 150 bytes at 32 kbit/s.
A stream of smaller pages, such as one 10 ms Opus packet per page at 24 kbit/s, or of silence that an encoder sends as tiny frames, keeps fewer bytes than buffer_size.
Besides the stream data, the mount uses 8 bytes of memory for each frame or page it can hold, buffer_size / 8 in all, and about 96 more for each one it does hold.
A listener is sent at most 1024 frames or pages in one write, so that a stream of tiny ones, or a format Skywave does not split into frames whose source sends a few bytes at a time, does not make each listener hold a long list of them.

### mount_defaults.burst_size

Type: an integer.

Default: `65536`

How many bytes of recent stream data a new listener receives at once when it connects, so that its player can start quickly.
Must be between 0 and buffer_size.
See [The mount's buffer](mounts-and-fallback.md#the-mounts-buffer).

### mount_defaults.max_listeners

Type: an integer.

Default: `0`

The most listeners connected to the mount at once.
A listener that would go over the limit is refused with status 503.
0 sets no limit for the mount, so only server.max_listeners applies.
Must be between 0 and 1048576.

### mount_defaults.max_listener_duration

Type: a duration string such as "2h".

Default: `"0s"`

How long one listener may stay connected to the mount, after which Skywave disconnects it.
An HLS listener's session ends then, and its player gets status 403 until it starts a new one.
A time that a webhook gives a listener, in an Icecast-Auth-Timelimit header, replaces it.
Nothing keeps a listener from connecting again.
0s sets no limit.
Must be 0s or between 1s and 8760h0m0s.

### mount_defaults.on_source_conflict

Type: a string.

Default: `"reject"`

What happens when a source connects while the mount already has one. "reject" refuses the new source with status 403 and keeps the current one. "replace" disconnects the current source and lets the new one take over.
See [When a second source connects](mounts-and-fallback.md#when-a-second-source-connects).

### mount_defaults.reconnect_grace

Type: a duration string such as "10s".

Default: `"3s"`

How long the mount's listeners stay connected after its source disconnects, waiting for a source to connect again.
They receive nothing in that time, unless the mount has a fallback whose stream they can play, which they receive at once instead; fallback_started is sent only once this time has passed.

A source that connects within this time with a stream that can continue the old one continues it for the same listeners.
Otherwise, once the time has passed, the mount's stream ends, unless its listeners receive its fallback, and a mount created on the fly is removed.
0 ends the stream as soon as the source disconnects, or sends fallback_started at once.

Must be between 0s and 1h0m0s.
See [When a source disconnects](mounts-and-fallback.md#when-a-source-disconnects).

### mount_defaults.icy_metaint

Type: an integer.

Default: `16000`

How many bytes of stream data a listener that asks for ICY metadata receives between two metadata blocks; the response's icy-metaint header gives the value.
Must be between 1024 and 65536.
See [Metadata](metadata.md).

### mount_defaults.metadata_history

Type: an integer.

Default: `10`

How many of the mount's latest metadata changes GET /{mount}/metadata-history lists.
0 keeps none.
Must be between 0 and 100.
See [Metadata](metadata.md).

### mount_defaults.song_log

Type: a duration string such as "6h".

Default: `"6h0m0s"`

How far back GET /{mount}/song-log lists the songs the mount played: a song is dropped once it ended this long ago.
0s turns the log off and empties it; otherwise it must be between 1m and 24h.
The log also holds at most 1000 songs and 1 MiB of metadata, and drops the oldest first.
It needs no credentials to read, so anyone the mount's address lists allow can see what it played in that time.
See [Metadata](metadata.md#get-mountsong-log).

### mount_defaults.drift_warning_ppm

Type: an integer.

Default: `500`

How far a source's clock may drift from real time, in parts per million, before Skywave logs [SW-SOURCE-DRIFT](troubleshooting.md#sw-source-drift).
Skywave estimates the drift over the last five minutes of the source's audio; 500 ppm is 1.8 seconds per hour.
Must be between 1 and 1000000.
See [Source clock drift](monitoring.md#source-clock-drift).

### mount_defaults.silence_warning

Type: a duration string such as "10s".

Default: `"30s"`

How long a source may send digital silence, audio whose every sample is zero, before Skywave logs [SW-SOURCE-SILENCE](troubleshooting.md#sw-source-silence), usually because the program feeding the encoder stopped playing while the encoder kept running.
The time is counted in the source's audio, not on the clock, so a source that sends nothing at all is handled by source_timeout instead.
Skywave tells silence from the encoded frames without decoding them, for MP3, AAC in ADTS and FLAC, native or in Ogg; other formats are not checked.
Quiet audio that is not exactly zero, such as a noise floor, never counts as silence.
"0s" turns the warning off.
Otherwise it must be between 1s and 24h0m0s.
See [Dead air from a source](monitoring.md#dead-air-from-a-source).

### mount_defaults.unpaced_source

Type: a string.

Default: `"throttle"`

What happens when a source sends audio more than unpaced_allowance ahead of real time, as a source does when it pushes a file without real-time pacing. "throttle" reads from the source at real-time pace from then on, so that the connection slows the sender down. "refuse" disconnects the source.
SRT cannot slow a sender down, so an SRT source that goes on sending faster is disconnected with "throttle" too, once 2 MiB of its audio are waiting.
Either way Skywave logs [SW-SOURCE-UNPACED](troubleshooting.md#sw-source-unpaced).
Streams Skywave passes through without framing are not checked.
See [Sending at real-time pace](sources.md#sending-at-real-time-pace).

### mount_defaults.unpaced_allowance

Type: a duration string such as "10s".

Default: `"10s"`

How far ahead of real time a source may send audio before unpaced_source applies: the audio it has sent less the time since its first audio arrived, leaving out the slow gain of a clock that runs up to 1000 parts per million fast.
It covers an encoder that sends its buffer at once when it connects, and one catching up after a stall on its network.
Must be between 1s and 1h0m0s.
See [Sending at real-time pace](sources.md#sending-at-real-time-pace).

### mount_defaults.dejitter_buffer

Type: a duration string such as "2s".

Default: `"0s"`

How much of a source's audio the mount holds back before its listeners receive it, to smooth out a source whose audio arrives unevenly, for example over a congested or wireless link. "0s" turns the buffer off.
Otherwise it must be between 100ms and 10s, and listeners hear the source that much later.

With a buffer, the mount waits until it holds dejitter_buffer of the source's audio, then releases it frame by frame at the pace of the audio, adjusting that pace by at most 1% so that it follows the source's own clock and the buffer stays near its depth.
When the source sends nothing for longer than the buffer holds, the buffer runs empty and Skywave logs [SW-SOURCE-UNDERRUN](troubleshooting.md#sw-source-underrun); listeners then wait until it holds dejitter_buffer again.

When a source ends its stream, its listeners still receive what the buffer holds, at the same pace, before the stream ends.
When another source takes over the mount, an administrator disconnects the source, or Skywave shuts down, what the buffer holds is dropped.

A source that sends audio far ahead of real time is read more slowly once its buffer holds twice dejitter_buffer plus 10 seconds.
Streams Skywave passes through without splitting them into frames are not buffered; an INFO line says so when such a source connects.
See [Connecting sources](sources.md).

The buffer also holds at most 16384 frames, pages and title changes, or 16 MiB of them.
A source whose data carries no audio time, which does not count toward the buffer's depth, cannot fill memory: once the buffer holds that much, it starts releasing whatever its depth, and Skywave stops reading from the source until it holds less.

### mount_defaults.hls

Type: a boolean.

Default: `true`

Whether the mount's stream is also served over HLS, at /{mount}/hls.m3u8, when its format can be: MP3, AAC, Opus in Ogg, native FLAC and FLAC in Ogg.
With false, the playlist is answered with status 404 and no segments are kept.
See [HLS](hls.md).

### mount_defaults.hls_segment

Type: a duration string such as "4s".

Default: `"4s"`

The longest an HLS segment may be, between 1s and 30s.
Segments hold whole frames and end before the frame that would make them longer, except that an MP3 or AAC segment takes one frame more when that frame would otherwise be left alone in a segment, as [How segments are made](hls.md#how-segments-are-made) describes; the playlist's target duration is this length rounded up to whole seconds, or more while the playlist still lists a longer segment.
Shorter segments let players start sooner and stay closer to the live stream, at the cost of more requests.
A change on reload applies at once, also to the segment being cut.
See [How segments are made](hls.md#how-segments-are-made).

### mount_defaults.hls_window

Type: an integer.

Default: `10`

How many of the newest HLS segments a playlist lists, between 3 and 60.
It lists more while these last less than three times its target duration, which RFC 8216 asks of a live playlist, as [How segments are made](hls.md#how-segments-are-made) describes.
Skywave keeps as many again, plus one, or more when segments differ in length, so that every segment a player was given can still be fetched; together with hls_segment and the stream's bit rate, this sets how much memory the mount's segments take.
Players usually start three segments from the end of the playlist.
See [HLS](hls.md).

### mount_defaults.hls_part

Type: a duration string such as "1s".

Default: `"1s"`

The longest a low-latency HLS partial segment may be: 0s, which turns low-latency HLS off, or between 200ms and hls_segment.
Skywave cuts each segment into parts of whole frames no longer than this; a single frame that is longer is a part of its own.
Players that support low-latency HLS can fetch each part as soon as it is cut, to play about three parts behind the source instead of about three segments.
The parts of the last six target durations of segments are kept in memory besides the segments, so a mount's HLS memory grows by about a third with the default settings.
Players that do not support low-latency HLS ignore the parts and play whole segments as before.
A change on reload applies from the next segment: the parts already kept are dropped, and the segment being cut has none.
See [Low-latency HLS](hls.md#low-latency-hls).

### mount_defaults.hls_rewind

Type: a duration string such as "1h".

Default: `"0s"`

How far back the mount's second HLS playlist, /{mount}/hls-rewind.m3u8, reaches, so that listeners can go back in the stream: 0s for no such playlist, or between 1m and 3h.
Skywave keeps about twice this much of the stream, on disk or in memory as hls_rewind_storage says: about 115 MB for an hour at 128 kbit/s.
With it, and while public_songs is true and song_log is not 0s, the mount's public page also offers to play earlier songs from their start, as [Playing an earlier song](public-pages.md#playing-an-earlier-song) describes.
It has no effect while hls is false.
See [Rewind](hls.md#rewind).

### mount_defaults.hls_rewind_storage

Type: a string.

Default: `"disk"`

Where the segments that only the rewind needs are kept: "disk", in server.cache_dir, or "memory".
It has no effect while hls_rewind is 0s.
See [Rewind](hls.md#rewind).

### mount_defaults.listener_allow_from

Type: a list of strings.

Default: `[]`

The addresses listeners may play the mount from, as IP addresses such as "192.0.2.10" or CIDR ranges such as "192.0.2.0/24" or "2001:db8::/48".
A range of link-local addresses, such as "fe80::/10", matches them on every network interface.
When it is empty, every address that listener_deny_from does not name may.
A listener from any other address is refused with status 403 and logged as [SW-LISTENER-ADDRESS-REFUSED](troubleshooting.md#sw-listener-address-refused).
The mount's public page, its metadata and its entry in /status-json.xsl are hidden from such an address too.
See [Who may listen](mounts-and-fallback.md#who-may-listen).

### mount_defaults.listener_deny_from

Type: a list of strings.

Default: `[]`

The addresses listeners may not play the mount from, written as in listener_allow_from.
It wins over listener_allow_from, so it can take a few addresses out of an allowed range.
A listener from a denied address is refused with status 403 and logged as [SW-LISTENER-ADDRESS-REFUSED](troubleshooting.md#sw-listener-address-refused).
See [Who may listen](mounts-and-fallback.md#who-may-listen).

### mount_defaults.listener_users_file

Type: a string.

Default: `""`

The file of accounts that listeners may log in with to play the mount; empty turns such logins off.
When none of listener_users_file, listener_url_key_file and listener_webhook_url is set, any listener the address lists allow may play the mount.
When one or more are set, a listener must be accepted by one of them, whichever it is.
A relative name is relative to the directory of the configuration file.
Each line holds a user name, a colon and the argon2id hash of that user's password, as skywave hash-password prints it, for example:

```text
alice:$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE
```

Empty lines and lines starting with # are skipped.
A user name may not be empty, contain a colon or be longer than 128 bytes, and may appear only once.
Skywave reads the file at start and on every reload, at most 16 MiB of it; a file that cannot be read or has a problem stops Skywave from starting, or rejects the reload, with the line number of the problem.
Mounts that inherit the setting share one reading of the file.
See [Mounts and listeners](mounts-and-fallback.md) and [Securing a server](security.md).

### mount_defaults.listener_url_key_file

Type: a string.

Default: `""`

The file holding the secret key that signs links to the mount, or empty to accept no signed links.
When it is set, a listener may play the mount with a link that skywave sign-url made with the same key and that has not expired.
When listener_users_file and listener_webhook_url are empty, a listener without such a link is refused with status 403.

A relative name is relative to the directory of the configuration file.
The file must hold a key made by skywave generate-key, as [Who may listen](mounts-and-fallback.md#who-may-listen) describes: SKYWAVE-KEY-V1- followed by 43 characters.
Any other content is refused, since a key that someone made up could be guessed by whoever has one signed link.
Skywave reads the file at start and on every reload; a file that cannot be read or holds anything else stops Skywave from starting, or rejects the reload.

Keep the file readable only by Skywave and whoever makes links.
See [Mounts and listeners](mounts-and-fallback.md).

### mount_defaults.listener_webhook_url

Type: a string.

Default: `""`

A URL that Skywave asks, with an HTTP POST in the form that Icecast's URL authentication uses, whether each listener may play the mount, and tells when an admitted listener leaves; empty turns it off.
It must be an absolute http or https URL with a host, and may not contain a user name or a fragment; it may carry a token in its query, and Skywave never logs it.
See [Who may listen](mounts-and-fallback.md#who-may-listen) for the requests and answers.

### mount_defaults.public_page

Type: a boolean.

Default: `true`

Whether the mount is listed on the station index at / while it is on air, and has a page with a player at /{mount}/listen.
With false, the mount is left off the index and out of /status-json.xsl, and its page is answered with status 404; its stream plays as before.
A mount that sets listener_users_file, listener_url_key_file or listener_webhook_url has no public page, and is left out of /status-json.xsl, whatever this key says.
See [Public pages](public-pages.md).

### mount_defaults.public_songs

Type: a boolean.

Default: `true`

Whether the mount's public page at /{mount}/listen lists the songs of its song log, with when each started and how long it lasted.
With false, or with song_log at 0s, the page has no such list.
This key changes the page only: GET /{mount}/song-log gives the songs to anyone the mount's address lists allow whatever it says, unless song_log is 0s.
See [Public pages](public-pages.md).

## The mount table

A [[mount]] table gives one mount settings of its own.
Only mount.path, which names the mount, is required.
The sections below describe the keys that only a [[mount]] table has.
It may also set any key of [mount_defaults], under the same name without the mount_defaults prefix, for that mount alone:

- for sources: source_user, source_password_hash, source_timeout, on_source_conflict, reconnect_grace, drift_warning_ppm, silence_warning, unpaced_source, unpaced_allowance and dejitter_buffer;
- for the stream: buffer_size, burst_size, icy_metaint, metadata_history and song_log;
- for HLS: hls, hls_segment, hls_window, hls_part, hls_rewind and hls_rewind_storage;
- for listeners: max_listeners, max_listener_duration, listener_allow_from, listener_deny_from, listener_users_file, listener_url_key_file and listener_webhook_url;
- for the public pages: public_page and public_songs.

Each key it leaves out takes the value from [mount_defaults].
Write one [[mount]] table per mount that needs different settings; the file may have none.
A listed mount exists for as long as Skywave runs, whether or not a source is connected, and does not count against server.max_mounts.
Existing does not mean it accepts listeners at all times: while it has neither a source, a fallback with a stream nor a fallback_file it can play, it answers them with status 404, as [Playing a file while there is no source](mounts-and-fallback.md#playing-a-file-while-there-is-no-source) describes.

For example, this gives /backup its own password and a larger buffer, and keeps every other setting from [mount_defaults]:

```toml
[mount_defaults]
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"

[[mount]]
path = "/backup"
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"
buffer_size = 4194304
```

The hashes in this example are of the password "change-me"; make your own with skywave hash-password.

A problem in a mount is reported with the mount's position in the file, counting from 1, so the second mount's buffer size is called mount[2].buffer_size.
For example:

```text
skywave.toml:9:1: mount[2].buffer_size must be between 65536 and 67108864 bytes, but it is 1024.
```

A value that a mount inherits is checked once, on [mount_defaults].
The exceptions are burst_size and hls_part: when a mount sets its own buffer_size, the burst_size it inherits must fit it, and when it sets its own hls_segment, the hls_part it inherits must not be longer.

### mount.path

Type: a string.

Default: none; this key is required.

The path that sources stream to, for example "/live".
The same rules apply to the path of a mount created on the fly, and a source that connects to a path that breaks them is answered with status 404.

A path must start with a slash followed by a name, and may contain only letters, digits, slashes, dots, underscores, tildes and hyphens, at most 256 bytes in all.
These are not allowed:

- empty segments, and segments that are "." or "..";
- a first segment of admin, admin.cgi, api, art, health, hls, metrics or status-json.xsl, which are kept for Skywave's own pages;
- a later segment of metadata, metadata-history, song-log, manage, hls.m3u8, hls-rewind.m3u8 or listen, which are kept for pages that belong to a mount, so /live/metadata cannot be a mount, while /metadata can.

Names are compared with their case, so /Admin is a valid mount path.
Two mounts may not have the same path.

### mount.fallback

Type: a string.

Default: `""`

The path of another mount, whose stream this mount plays while it has no source, for example "/autodj".
Its listeners move to the fallback's stream as soon as the mount's source disconnects, and back to the mount's own stream when a source that connects again sends its first audio, in both directions between two frames, so that they hear no gap; fallback_started and fallback_ended are sent only for a fallback still playing once the mount's reconnect_grace has passed.

The fallback's stream plays only when it matches the format and parameters of the stream the mount's source played last, which [What a fallback's stream must match](mounts-and-fallback.md#what-a-fallbacks-stream-must-match) lists; Skywave compares them when the mount switches, since the configuration does not say what format sources will send.

The fallback may be a listed mount or a path that sources create on the fly, and it may have a fallback of its own.
It must follow the rules for mount.path and must not be the mount's own path, and fallbacks between listed mounts must not form a cycle, such as /a falling back to /b while /b falls back to /a.

Empty means no fallback.
Only [[mount]] tables have this key; [mount_defaults] does not.
See [Fallbacks](mounts-and-fallback.md#fallbacks).

### mount.fallback_file

Type: a string.

Default: `""`

An audio file that this mount plays in a loop while it has no source, for example "back-soon.mp3" with a spoken message.
A name that is not an absolute path is relative to the directory of the configuration file.

The file starts from its beginning each time the mount turns to it.
With mount.fallback set too, the fallback mount comes first, and the file plays only while that mount has no stream this mount can play, or waits through its own reconnect_grace for a source.

The file must be MP3, AAC in ADTS, Opus or FLAC in an Ogg file with a single logical stream, or native FLAC, which Skywave tells from its content and not from its name.
It may take up to 32 MiB and must hold at least one second of audio.
An Ogg file must have a page of audio that does not start in the middle of a packet, as every file an encoder writes has.
Skywave does not convert it, so it plays only when it matches the format and parameters of the stream the mount's source played last, as a fallback mount's stream must.
When a source connects whose stream the file cannot continue, Skywave warns at once with [SW-FALLBACK-FILE-MISMATCH](troubleshooting.md#sw-fallback-file-mismatch).
[Playing a file while there is no source](mounts-and-fallback.md#playing-a-file-while-there-is-no-source) gives commands that make a matching file.

Skywave reads the whole file into memory when it starts and on each reload, and does not read it again in between, so a changed file takes effect on the next reload.
Each file adds its size to the memory Skywave needs; mounts that name the same file share one copy.
A file that cannot be used stops Skywave from starting, rejects a reload and is reported by skywave check.

Empty means no file.
Only [[mount]] tables have this key; [mount_defaults] does not.

### mount.fallback_file_title

Type: a string.

Default: `""`

The title listeners receive while the mount plays its fallback_file, for example "We'll be right back".
It may be at most 512 bytes of text on one line, and needs mount.fallback_file to be set.

Empty means the title in the comment header of an Ogg file, and no title for other formats: Skywave does not read ID3 tags, or the comments of a native FLAC file.
Only [[mount]] tables have this key; [mount_defaults] does not.

### mount.preroll_file

Type: a string.

Default: `""`

An audio file that each listener hears on connecting, before the stream, for example "welcome.mp3".
HLS listeners do not hear it.
A name that is not an absolute path is relative to the directory of the configuration file.

The file has the formats, the limits and the checks of mount.fallback_file, and is kept in memory in the same way.
It plays only before a stream that it matches; when a source connects whose stream it does not match, Skywave warns with [SW-ROLL-MISMATCH](troubleshooting.md#sw-roll-mismatch), and listeners receive the stream alone.
[Pre-rolls](rolls.md#pre-rolls) describes what listeners receive, and how to make a matching file.

Empty means no file.
Only [[mount]] tables have this key; [mount_defaults] does not.

### mount.preroll_title

Type: a string.

Default: `""`

The title listeners receive while the preroll_file plays, for example "Welcome".
It may be at most 512 bytes of text on one line, and needs mount.preroll_file to be set.

Empty means the title in the comment header of an Ogg file, and for other files the title of the stream.
Only [[mount]] tables have this key; [mount_defaults] does not.

### mount.preroll_repeat_after

Type: a duration string such as "10m".

Default: `"10m0s"`

How long a listener who heard the whole preroll_file must have been away from the mount to hear it again, so that a player that reconnects goes on with the stream.
A listener is known by its address and the User-Agent header of its player.
0s plays the file on every connection.
Must be between 0s and 24h0m0s.
Only [[mount]] tables have this key; [mount_defaults] does not.
See [Who hears the file again](rolls.md#who-hears-the-file-again).

### mount.midroll_files

Type: a list of strings.

Default: `[]`

The audio files that take the place of the source's stream for every listener, one at a time and in this order, starting over after the last, for example ["first.mp3", "second.mp3"].
One plays when an administrator or the mount's source user asks for it, and every midroll_interval.
A name that is not an absolute path is relative to the directory of the configuration file.
At most 100 files may be listed.

The files have the formats, the limits and the checks of mount.preroll_file, SW-ROLL-MISMATCH included, and all are kept in memory.
[Mid-rolls](rolls.md#mid-rolls) describes when they play and who hears them.

Empty means no files.
Only [[mount]] tables have this key; [mount_defaults] does not.

### mount.midroll_title

Type: a string.

Default: `""`

The title listeners receive while one of the midroll_files plays, for example "Advertisement".
It may be at most 512 bytes of text on one line, and needs mount.midroll_files to be set.

Empty means the title in the comment header of an Ogg file, and for other files the title of the stream.
Only [[mount]] tables have this key; [mount_defaults] does not.

### mount.midroll_interval

Type: a duration string such as "30m".

Default: `"0s"`

How much of the source's audio plays before the next of the midroll_files starts on its own, counted from when the source connected or the last file ended.
0s starts none on its own.
Otherwise it must be between 1m0s and 24h0m0s, and needs mount.midroll_files to be set.
Only [[mount]] tables have this key; [mount_defaults] does not.

### mount.postroll_file

Type: a string.

Default: `""`

An audio file that each listener hears after the stream, before Skywave disconnects it, for example "goodbye.mp3": when the stream ends with nothing to follow it, and when the listener's time is up.
HLS listeners do not hear it.
A name that is not an absolute path is relative to the directory of the configuration file.

The file has the formats, the limits and the checks of mount.preroll_file, SW-ROLL-MISMATCH included.
[Post-rolls](rolls.md#post-rolls) describes when listeners hear it.

Empty means no file.
Only [[mount]] tables have this key; [mount_defaults] does not.

### mount.postroll_title

Type: a string.

Default: `""`

The title listeners receive while the postroll_file plays, for example "Goodbye".
It may be at most 512 bytes of text on one line, and needs mount.postroll_file to be set.

Empty means the title in the comment header of an Ogg file, and for other files the last title of the stream.
Only [[mount]] tables have this key; [mount_defaults] does not.

### mount.shoutcast_id

Type: an integer.

Default: `0`

The stream ID that Shoutcast sources give at the end of their password line, as password:#2, to stream to this mount, from 1 to 65535.
No two mounts may have the same one.
0, the default, means none.
Only [[mount]] tables have this key; [mount_defaults] does not.
See [Shoutcast sources](sources.md#shoutcast-sources).
A mount with a relay_url may not have one.

### mount.relay_url

Type: a string.

Default: `""`

The http or https URL of a stream on another server, such as an Icecast, Shoutcast or Skywave mount, that Skywave relays to this mount.
Skywave connects to it at start, keeps the stream playing on this mount, and reconnects whenever it ends, as [Connecting sources](sources.md) describes.
A mount with a relay_url takes no other sources.
It must be an absolute URL with a host and without a fragment.
It may hold a user name, as https://relay@example.com/live, but not a password: put the password in the file relay_password_file names.
The empty string, the default, means the mount has no relay.
Only [[mount]] tables have this key; [mount_defaults] does not.

### mount.relay_password_file

Type: a string.

Default: `""`

The path of a file holding the password Skywave sends, with the user name of relay_url, to the server it relays from.
The file holds the password alone, on one line; a line break at its end is ignored.
A relative path is relative to the directory of the configuration file.
Skywave reads the file at start and at every reload; a file that cannot be read stops Skywave from starting, or rejects the reload.
It may be set only when relay_url has a user name.
Only [[mount]] tables have this key; [mount_defaults] does not.

### mount.srt_passphrase_file

Type: a string.

Default: `""`

The path of a file holding the passphrase that SRT sources must encrypt their stream with to stream to this mount.
A mount without one takes no SRT source, and since mounts created on the fly have none, only listed mounts take SRT sources.
SRT sources are refused unless they encrypt their stream, and the passphrase is what lets them in: an SRT source does not give the mount's source user name and password.
The file holds the passphrase alone, on one line, 10 to 79 bytes long without control characters; a line break at its end is ignored.
Use a random one of 20 characters or more: a shorter one is accepted, but skywave check says so in a note.
Since SRT derives its key from the passphrase itself, the file holds it in plain text, not as a hash: make it readable only by the user Skywave runs as.
A relative path is relative to the directory of the configuration file.
Skywave reads the file at start and at every reload; a file that cannot be read or holds no valid passphrase stops Skywave from starting, or rejects the reload.
A mount with a relay_url may not have one.
Only [[mount]] tables have this key; [mount_defaults] does not.
See [Connecting sources](sources.md) and [Securing a server](security.md).

### mount.stream_name

Type: a string.

Default: `""`

The station's name that listeners receive in the icy-name header, in place of the one the source declares.
The empty string, the default, keeps the source's.
It may be at most 512 bytes of UTF-8 without control characters.
Only [[mount]] tables have this key; [mount_defaults] does not.
See [Mounts and listeners](mounts-and-fallback.md).

### mount.stream_description

Type: a string.

Default: `""`

The description of the station that listeners receive in the icy-description header, in place of the one the source declares.
The empty string, the default, keeps the source's.
It may be at most 512 bytes of UTF-8 without control characters.
Only [[mount]] tables have this key; [mount_defaults] does not.

### mount.stream_genre

Type: a string.

Default: `""`

The station's genres that listeners receive in the icy-genre header, in place of those the source declares.
The empty string, the default, keeps the source's.
It may be at most 512 bytes of UTF-8 without control characters.
Only [[mount]] tables have this key; [mount_defaults] does not.

### mount.stream_url

Type: a string.

Default: `""`

The station's website that listeners receive in the icy-url header, in place of the one the source declares.
It must be an absolute http or https URL of at most 512 bytes.
The empty string, the default, keeps the source's.
Only [[mount]] tables have this key; [mount_defaults] does not.

### mount.stream_public

Type: a string.

Default: `""`

Whether listeners are told, in the icy-pub header, that the station asks to be listed in directories: "yes" sends icy-pub: 1 and "no" sends icy-pub: 0, whatever the source declares.
The empty string, the default, keeps what the source declares.
Skywave lists no station in any directory itself.
Only [[mount]] tables have this key; [mount_defaults] does not.

### mount.stream_bitrate

Type: an integer.

Default: `0`

The stream's bitrate in kbit/s that listeners receive in the icy-br and ice-audio-info headers, in place of the one the source declares, from 1 to 100000.
0, the default, keeps the source's.
Skywave does not measure the bitrate, so without this setting or a declared one, listeners are told none.
Only [[mount]] tables have this key; [mount_defaults] does not.

## The event_webhook tables

An [[event_webhook]] table names a URL that Skywave tells about events, such as a source connecting or a reload being rejected, with an HTTP POST request for each.
Write one table per URL; the file may have none.
[Event webhooks](monitoring.md#event-webhooks) lists the events and what each one holds.

Each request's body is the event as a JSON object, with the Content-Type application/json, as [Event webhooks](monitoring.md#event-webhooks) describes.
For example, this sends the events of a source's stream ending or a mount switching to its fallback to a ntfy topic, whose server turns each into a notification:

```toml
[mount_defaults]
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"

[[event_webhook]]
url = "https://ntfy.example.com/skywave"
events = ["source_ended", "fallback_started"]
headers = { Template = "yes", Title = "Skywave", Message = "{{.mount}}: {{.message}}" }
```

A problem in a table is reported with the table's position in the file, counting from 1, as event_webhook[2].url.

### event_webhook.url

Type: a string.

Default: none; this key is required.

The URL that receives a POST request for each event.
It must be an absolute http or https URL with a host, and may not contain a user name or a fragment; it may carry a token in its path or query, and Skywave never logs it.
Redirects are not followed.

### event_webhook.events

Type: a list of strings.

Default: `[]`

The names of the events sent to this URL, or an empty list to send every event.
The names are source_connected, source_ended, source_drift, source_unpaced, source_silent, source_silence_ended, fallback_started, fallback_ended, reload_applied, reload_rejected, relay_failed and relay_recovered; any other name is a problem.

### event_webhook.headers

Type: a table of strings.

Default: `{}`

Headers added to every request, such as an Authorization header that the receiver requires.
Each key must be a valid HTTP header name, no two may differ only in the case of their letters, and no value may contain a line break or a NUL byte.
Host, Content-Length, Transfer-Encoding, Connection, Trailer and Upgrade may not be set; Content-Type and User-Agent, which Skywave otherwise sets, may be.
Skywave never logs the values.

## Examples

[minimal.toml](examples/minimal.toml) is a minimal working configuration.
[mount.toml](examples/mount.toml) adds one mount.
