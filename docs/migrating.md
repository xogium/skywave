<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Moving from Icecast

Skywave speaks Icecast's protocols, so sources, players and most administration tools that work with Icecast work with Skywave unchanged; [Connecting sources](sources.md) and [Administration endpoints](admin.md) describe what it accepts.
Its configuration is different: a TOML file instead of icecast.xml.
skywave import-icecast writes that file for you from an icecast.xml, and tells you what it could not carry over.
It also reads the icecast.xml of an RSAS server, which has the same layout with a few elements of its own; the sections below say what becomes of them.

## Converting icecast.xml

Run skywave import-icecast as the user Skywave runs as, skywave under [the systemd unit](installation.md#running-as-a-systemd-service), and never as root.
icecast.xml can come from elsewhere, so its parser should hold no more rights than reading it needs.

The user skywave usually cannot read /etc/icecast2/icecast.xml, which Icecast's packages keep for root and Icecast's group.
Have root read it with cat, and nothing else, and give it to the command on standard input by naming the file -:

```sh
sudo cat /etc/icecast2/icecast.xml | sudo -u skywave -- skywave import-icecast -output /etc/skywave/skywave.toml -
```

With -output, the command writes the configuration to that new file, in /etc/skywave, which belongs to the user skywave, so root writes nothing there.
A file the user skywave can read is named in place of -:

```sh
sudo -u skywave -- skywave import-icecast -output /etc/skywave/skywave.toml /home/me/icecast.xml
```

Everything that needs your attention goes to standard error, one line each, starting with the file name, or standard input, and the line of icecast.xml it concerns.
A last line sums up how many warnings there were.
The same notes are written as comments in the configuration, above the table each one belongs to, so the file records what was left out.

Without -output, the configuration goes to standard output instead, to look at before writing anything:

```sh
sudo cat /etc/icecast2/icecast.xml | sudo -u skywave -- skywave import-icecast - | less
```

It refuses to overwrite a file that exists.
It runs only as the user that the file's directory belongs to, and otherwise writes nothing and says which user to run it as: someone else who could change the directory could otherwise put a link there that leads the command to write to another file.
The file is created with mode 0600, readable only by the user who ran the command, which is the user Skywave runs as when it is run as [Running as a systemd service](installation.md#running-as-a-systemd-service) describes.
With -output, a relay's password is written to a file of its own beside the configuration, also of mode 0600, which the relay's [[mount]] table names in relay_password_file.
Its name starts with the configuration's name without its extension, then -relay and the mount's path, as skywave-relay-news.password for the mount /news, with a number added when another mount already has that name; the command refuses to overwrite such a file too, and writes nothing at all when one exists.
On Windows, which has no file modes, both files get the permissions that their directory passes on, so write them to a directory that other users cannot open.
To standard output, relay passwords are left out, each with a warning.

The command exits with status 0 when Skywave accepts the result as it is, 1 when it could not convert the file or when Skywave would refuse the result, and 2 when its command line is wrong.
Even with status 1, a result that was converted is written; the warnings without a line number say what Skywave refuses in it, such as a listen-socket using ssl without a certificate.
Check the result before using it, as the same user:

```sh
sudo -u skywave -- skywave check -config /etc/skywave/skywave.toml
```

The file icecast.xml may be at most 1 MiB, in UTF-8, with at most 20,000 elements nested at most 32 deep.

## Passwords

icecast.xml holds its passwords in plain text, and Skywave keeps only argon2id hashes of them.
The command hashes the source, administrator and mount passwords it finds into the configuration, and warns about each one, labelled Plain-text password, since icecast.xml still holds them: change them, or keep icecast.xml where no one else can read it.
Relay passwords stay readable, since Skywave must send them, so they go to files of their own as the previous section describes.
The configuration itself holds no password in plain text.

## What carries over

From the global settings:

- the listen-socket addresses: a plain one becomes an address of server.listen; one with ssl, or with RSAS's tls, set to 1 becomes a [[server.listener]] table with tls;
- paths.ssl-certificate becomes a [[tls.certificate]] table when a listen-socket uses TLS: it reads both the certificate and the key from that file, as Icecast does, or the key from paths.ssl-private-key when RSAS's file names one;
- RSAS's base-url becomes server.public_url when it is an absolute http or https URL without a user name, query or fragment, and is reported otherwise;
- a listen-socket's shoutcast-mount becomes a [[server.listener]] table on the port above it, where Icecast takes Shoutcast sources, with shoutcast_mount set; a listen-socket with shoutcast-compat becomes one on its own port, for the global shoutcast-mount or /stream;
- a listen-socket without a bind-address listens on every IPv4 and every IPv6 address, as in Icecast;
- limits.clients becomes server.max_listeners, and limits.header-timeout server.read_header_timeout;
- limits.source-timeout, queue-size and burst-size become source_timeout, buffer_size and burst_size in [mount_defaults], and burst-on-connect set to 0 a burst_size of 0 when there is no burst-size, which otherwise wins;
- authentication.source-password becomes the hash of [mount_defaults], and admin-user and admin-password the [admin] table;
- logging.loglevel becomes log.level: 4 is debug, 3 info, 2 warn and 1 error.

From each mount:

- mount-name becomes the path of a [[mount]] table;
- username and password become source_user and source_password_hash;
- max-listeners, max-listener-duration, queue-size, burst-size and mp3-metadata-interval become max_listeners, max_listener_duration, buffer_size, burst_size and icy_metaint;
- fallback-mount becomes fallback, with a warning when it may be an audio file, as [Fallbacks to a file](#fallbacks-to-a-file) describes;
- intro, or RSAS's preroll, becomes preroll_file, and RSAS's postroll becomes postroll_file, each in the directory that webroot names;
- stream-name, stream-description, stream-url, genre and bitrate become stream_name, stream_description, stream_url, stream_genre and stream_bitrate;
- public set to 1 or 0, or no-yp set to 1, becomes stream_public;
- hidden set to 1 becomes public_page = false, which takes the mount off the [public pages](public-pages.md) and out of /status-json.xsl;
- URL authentication becomes listener_webhook_url, the listener_add URL, which Skywave asks in the same form; see [Who may listen](mounts-and-fallback.md#who-may-listen).

Each relay becomes a [[mount]] table at its local-mount, or at its mount when it has none, with relay_url made from its server, port, mount and username; what follows a question mark in the mount is the URL's query.
RSAS's other ways to name the stream are read too: a `<url>`, http or https, becomes relay_url as it is, with a password in it kept in a file as above, and a `<master>` may hold the server, port and mount.
When a relay has more than one of these, the url counts first, then the master, and the command warns about the rest; a relay without a local-mount takes the path of its url.
By default, Skywave does not connect to addresses of its own machine or of private networks, so a relay from one of them, such as 127.0.0.1 or 192.168.1.5, gets no stream until [server.allow_private_destinations](configuration.md#serverallow_private_destinations) is true.
The command warns about a relay whose server is such an address or localhost; it does not look up other names, so check those that lead to your own network.

A value outside what Skywave allows is brought within it, with a warning: a queue-size under 64 KiB becomes 65536, for example.
A setting that is either 1 or 0, such as ssl or hidden, and holds anything else, such as true, is taken as 0, with a warning.

Skywave needs a mount's burst_size to be at most its buffer_size.
When a burst-size, global or a mount's own, is larger than the buffer the mount ends up with, the command fixes it and warns: a buffer_size that came from a queue-size is kept and burst_size is cut to it, while Skywave's default buffer_size of 1 MiB is raised to the burst instead.

## The default mount

Icecast applies a `<mount type="default">` block only to mounts without a block of their own, which keep the global settings.
Skywave applies [mount_defaults] to every mount, listed or created by a source.
So the default mount's settings go to [mount_defaults], and each [[mount]] table whose block leaves one of them out sets the global value again: a listed mount keeps the global source password, for example, while mounts sources create take the default mount's.
So does a relay whose local-mount has no block.
Settings that Skywave has only in [[mount]] tables, such as stream_name and fallback, are left out of the default mount, with a warning.

## Listener accounts

A mount with htpasswd authentication gets listener_users_file, naming a file listeners- followed by its path, as listeners-club.users for /club, with a number added when another mount already has that name, which the command does not write: Skywave cannot read Icecast's password file, so its accounts do not carry over.
Write that file before starting Skywave, one line per account, as the [configuration reference](configuration.md#mount_defaultslistener_users_file) describes; until it exists, skywave serve refuses to start, so the mount is never left open by mistake.

## Limits for each address

Besides server.max_listeners, Skywave limits what a single address may open: server.max_listeners_per_address, 32 by default, and server.max_connections_per_address, 64 by default.
The command leaves both at their defaults, and warns when `<clients>` is above the first.

When listeners come through a reverse proxy, such as nginx or HAProxy, list the proxy's addresses in [server.trusted_proxies](configuration.md#servertrusted_proxies), and make it send X-Forwarded-For; [nginx in front of listeners](security.md#nginx-in-front-of-listeners) gives an example.
Otherwise all of them count as the proxy's address, and the 33rd is refused with status 503 and logged as [SW-LISTENER-LIMIT](troubleshooting.md#sw-listener-limit).
When many listeners share an address for another reason, such as an office or a mobile network, raise both limits.

## Files played around the stream

The command does not read the audio files that intro, preroll and postroll name, so it warns about each: Skywave needs them when it starts, with the format, the sample rate and the channels of the stream, and refuses Ogg Vorbis.
[Files that match the stream](rolls.md#files-that-match-the-stream) says how to make one.

Unlike in Icecast, a listener who heard the whole file and comes back within 10 minutes does not hear it again; set preroll_repeat_after to "0s" to play it on every connection.
Listeners hear a post-roll also when the stream ends, and not only when their time is up.

## Fallbacks to a file

In Icecast and RSAS, a fallback-mount can name an audio file under webroot, which RSAS plays in a loop when the file also has a mount block.
Skywave has no webroot, and plays such a file only when a mount's [fallback_file](configuration.md#mountfallback_file) names it; a fallback is always another mount.
The configuration alone does not tell the two apart for certain, so the command leaves the fallback as it is and warns when its name ends as an audio file's does, such as .mp3 or .opus, or when its block gives channels or samplerate.
The warning gives the fallback_file line to add to the mount that has the fallback; without it, listeners are disconnected when the mount's source leaves.
Once the mount has it, its fallback and the [[mount]] table made for the file can go.
The file must match the stream, as [Playing a file while there is no source](mounts-and-fallback.md#playing-a-file-while-there-is-no-source) describes.

## What does not carry over

Each of these gets a warning and a comment, since Skywave has no equivalent:

- the YP directories of `<directory>`, the hostname, location and admin contact, the server-id, fileserve and the http-headers;
- the master-server settings and relay-user and relay-password, which let other servers relay every mount; list each mount to relay in a [[mount]] table with relay_url instead;
- limits.sources and client-timeout;
- the paths other than ssl-certificate and ssl-private-key, except for the audio files under webroot, including aliases and the allow-ip and deny-ip files, whose addresses can go in listener_allow_from and listener_deny_from;
- the log files, since Skywave writes its log to standard error, as [Logs](monitoring.md#logs) describes;
- the security section: run Skywave as an unprivileged user from the start;
- from mounts: dump-file, fallback-when-full, charset, type, subtype, RSAS's channels and samplerate, http-headers, on-connect and on-disconnect, and fallback-override set to 0, since Skywave always moves listeners back when the source returns;
- from relays: on-demand, since Skywave relays at all times, and relay-shoutcast-metadata set to 0;
- from URL authentication: mount_add, mount_remove, stream_auth, headers, header_prefix, username and password, a timelimit_header other than icecast-auth-timelimit, an auth_header other than icecast-auth-user: 1, and a listener_remove URL other than listener_add's, since Skywave tells the listener_add URL when a listener leaves;
- authentication of another type than htpasswd and url, which leaves the mount open to every listener, with a warning that says so;
- RSAS's real-ip-header: Skywave takes a client's address only from X-Forwarded-For, and only from the proxies listed in server.trusted_proxies, so list your proxy's addresses there, and make it send X-Forwarded-For if it sends another header;
- RSAS's hls block: Skywave's own HLS is set per mount, or in [mount_defaults], with hls, hls_segment, hls_window and hls_part, as [How segments are made](hls.md#how-segments-are-made) describes;
- RSAS's midroll-webhook and default-midroll-title, and a preroll or postroll that is a URL: Skywave plays files of its own, as [Mid-rolls](rolls.md#mid-rolls) describes, and asks no server for them;
- RSAS's emulation block, which has no equivalent.

An element that Icecast's documentation does not describe is reported too, so that a typing mistake in icecast.xml does not go unnoticed.
