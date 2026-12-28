<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Troubleshooting

Every warning and error that Skywave logs carries a message ID in its id field.
If you have such an ID, search this page for it: each has a section that says what it means and what to do.
If you only know what goes wrong, start from the symptoms below, which lead to the IDs to look for in the log.

## A source cannot connect

What the source reports usually tells the cause:

- Nothing answers, or the connection is refused: Skywave is not running, a firewall is in the way, or the host or port is wrong.
  When Skywave did not start, its last log lines say why: [SW-CONFIG-INVALID](#sw-config-invalid), [SW-CONFIG-UNREADABLE](#sw-config-unreadable), [SW-LANDLOCK-FAILED](#sw-landlock-failed), [SW-LISTEN-FAILED](#sw-listen-failed), [SW-ROOT-REFUSED](#sw-root-refused) or [SW-SERVE-FAILED](#sw-serve-failed).
- Status 401: the user name or password is wrong, logged as [SW-SOURCE-AUTH-FAILED](#sw-source-auth-failed).
  Sources use the source password, not the administrator's.
- Status 429: too many wrong passwords came from that address, and Skywave refuses it for a while, logged as [SW-AUTH-BACKOFF](#sw-auth-backoff) when the wait starts.
- Status 403: the mount has a source already, logged as [SW-SOURCE-BUSY](#sw-source-busy), is fed by a relay, [SW-SOURCE-RELAY-MOUNT](#sw-source-relay-mount), or is being removed, [SW-SOURCE-MOUNT-REMOVED](#sw-source-mount-removed).
- Status 404: the path has no [[mount]] table, and server.max_mounts is 0, so sources cannot make mounts.
  This is not logged as a warning.
- Status 503: too many mounts exist, logged as [SW-MOUNT-LIMIT](#sw-mount-limit).
- Status 415: Skywave does not take the content type the source declares, logged as [SW-SOURCE-TYPE-REFUSED](#sw-source-type-refused).

A Shoutcast encoder needs an address of its own, which [Shoutcast sources](sources.md#shoutcast-sources) describes; its refusals are logged as [SW-SHOUTCAST-LOGIN-INVALID](#sw-shoutcast-login-invalid), [SW-SHOUTCAST-STREAM-UNKNOWN](#sw-shoutcast-stream-unknown) and [SW-SHOUTCAST-HEADERS-INVALID](#sw-shoutcast-headers-invalid).
Those of SRT sources are [SW-SRT-STREAMID-INVALID](#sw-srt-streamid-invalid), [SW-SRT-MOUNT-REFUSED](#sw-srt-mount-refused), [SW-SRT-UNENCRYPTED](#sw-srt-unencrypted) and [SW-SRT-FORMAT-UNKNOWN](#sw-srt-format-unknown).

## A source connects, then drops

The line that says that the source left gives the reason:

- [SW-SOURCE-TIMEOUT](#sw-source-timeout): it stopped sending.
- [SW-SOURCE-CONNECTION-LOST](#sw-source-connection-lost): the connection broke.
- [SW-SOURCE-NO-FRAMES](#sw-source-no-frames): what it sends is not the format it declares.
- [SW-SOURCE-STREAM-REFUSED](#sw-source-stream-refused): its Ogg stream cannot be followed.
- [SW-SOURCE-UNPACED](#sw-source-unpaced): it sends faster than real time.
- [SW-SRT-BUFFER-FULL](#sw-srt-buffer-full): over SRT, it sends faster than the timestamps of its packets say.
- [SW-SRT-UNPACED](#sw-srt-unpaced): over SRT, it sends faster than real time.

For a relay, look for [SW-RELAY-CONNECT-FAILED](#sw-relay-connect-failed) and [SW-RELAY-FAILED](#sw-relay-failed).

## A listener cannot play a mount

- Status 404: no mount has that path, or the mount has no stream at the moment.
  Check that the source is connected, for example with skywave ctl mounts, and that the path is the same, with the same capitals.
  A fallback that cannot take over is logged as [SW-FALLBACK-REFUSED](#sw-fallback-refused).
- Status 401: the mount needs a user name and password, or the ones sent are wrong, logged as [SW-LISTENER-AUTH-FAILED](#sw-listener-auth-failed) or [SW-LISTENER-WEBHOOK-REFUSED](#sw-listener-webhook-refused).
- Status 403: the address may not play the mount, [SW-LISTENER-ADDRESS-REFUSED](#sw-listener-address-refused), or the signed link is missing, wrong or expired, [SW-LISTENER-URL-REFUSED](#sw-listener-url-refused).
- Status 429: too many wrong passwords came from that address, [SW-AUTH-BACKOFF](#sw-auth-backoff).
- Status 503: a listener limit is reached, [SW-LISTENER-LIMIT](#sw-listener-limit), or the mount's webhook could not be asked, [SW-LISTENER-WEBHOOK-FAILED](#sw-listener-webhook-failed).
- The connection closes at once: a connection limit is reached, [SW-CONNECTION-LIMIT](#sw-connection-limit), or something is wrong with the certificate, [SW-TLS-HANDSHAKE-FAILED](#sw-tls-handshake-failed).
- On an address with http3, players and browsers that cannot reach its UDP port, such as behind a firewall that lets only TCP through, fall back to HTTP/1.1 or HTTP/2 on their own, sometimes after a short wait.
  If Skywave itself stopped taking HTTP/3, the log says so with [SW-HTTP3-ACCEPT-FAILED](#sw-http3-accept-failed).

## Listeners hear silence, gaps or noise

- Silence while the source is connected: the source sends digital silence, which Skywave recognizes in MP3, AAC and FLAC and logs as [SW-SOURCE-SILENCE](#sw-source-silence).
  Check the audio input of the source program.
- Gaps: the source sends its audio late or unevenly, logged as [SW-SOURCE-UNDERRUN](#sw-source-underrun) on a mount with a de-jitter buffer.
  [Smoothing uneven arrivals](sources.md#smoothing-uneven-arrivals) describes how that buffer smooths uneven arrivals.
- About one second of sound, then a jump, again and again, on a web page that plays an MP3 mount with hls.js: turn its low latency off, as [MP3 with hls.js](hls.md#mp3-with-hlsjs) describes.
- Noise or clicks: the stream holds data that is not audio, logged as [SW-SOURCE-RESYNC](#sw-source-resync), or Skywave does not know the format and passes it on as it is, logged as [SW-SOURCE-PASSTHROUGH](#sw-source-passthrough).
- The sound drifts behind or ahead over hours: the source's clock runs fast or slow, logged as [SW-SOURCE-DRIFT](#sw-source-drift).

## Listeners are cut off

- One listener at a time: its connection is too slow for the stream, logged as [SW-LISTENER-LAGGED](#sw-listener-lagged) or [SW-LISTENER-STALLED](#sw-listener-stalled).
- All at once, when the source leaves: the mount has no fallback that can continue the stream.
  [Fallbacks](mounts-and-fallback.md#fallbacks) describes fallbacks; a refused one is logged as [SW-FALLBACK-REFUSED](#sw-fallback-refused) and an audio file that does not match as [SW-FALLBACK-FILE-MISMATCH](#sw-fallback-file-mismatch).
- All at once, when a source connects: the new source sends another format than the one before, logged as [SW-SOURCE-INCOMPATIBLE](#sw-source-incompatible).
- All at once, while a source that sends FLAC files one after another stays connected: the next file has another format, logged as [SW-SOURCE-NEW-STREAM](#sw-source-new-stream).

## Titles do not change

- The source or the tool that sends titles is refused: [SW-METADATA-AUTH-FAILED](#sw-metadata-auth-failed) for a wrong password, and [SW-METADATA-REFUSED](#sw-metadata-refused) for anything else.
- The update is accepted, but players show the title late or not at all: [Metadata](metadata.md) describes how titles reach each kind of player.

## Signing in to the web admin fails

- The user name or password is wrong: [SW-ADMIN-AUTH-FAILED](#sw-admin-auth-failed).
- No administrator is set up: [SW-ADMIN-DISABLED](#sw-admin-disabled).
- A code is not accepted: [SW-WEB-TOTP-FAILED](#sw-web-totp-failed), and after five in a row [SW-WEB-TOTP-LOCKED](#sw-web-totp-locked).
- A security key or passkey is not accepted: [SW-WEB-KEY-FAILED](#sw-web-key-failed).
- The page after the password says that security keys cannot be used now: [SW-WEB-KEYS-UNUSABLE](#sw-web-keys-unusable).
- The state file cannot be used: [SW-STATE-FAILED](#sw-state-failed).

[Setting the administrator's password](web-admin.md#setting-the-administrators-password) describes how to replace a lost password, and [Getting back in](web-admin.md#getting-back-in) how to get back in after losing the authenticator app or a key.

## Lines left out of the log

Some lines can be caused by anyone, once per request or connection, so skywave serve writes at most 5 of each such ID a minute for each address, counting an IPv6 address together with the rest of its /64.
The first line written after some were left out carries a suppressed field giving how many.
Lines from other addresses are written as usual, so one client sending many requests cannot hide another's.
Skywave remembers at most 4096 pairs of an ID and an address for this.
Beyond them, a new address is counted with its wider network, an IPv4 /24 or an IPv6 /48, and once 4096 of those are remembered too, with an IPv4 /16 or an IPv6 /32, so that a client with many addresses is counted with its own network and leaves the counts of others alone.
Beyond 4096 of those as well, new addresses share a single count for each ID until a minute has passed for some of those Skywave remembers.

The IDs limited this way are:

- [SW-PROXY-REFUSED](#sw-proxy-refused) and [SW-PROXY-HEADER-INVALID](#sw-proxy-header-invalid);
- [SW-METRICS-REFUSED](#sw-metrics-refused), [SW-METRICS-PROXY-REFUSED](#sw-metrics-proxy-refused), [SW-ADMIN-AUTH-FAILED](#sw-admin-auth-failed), [SW-ADMIN-DISABLED](#sw-admin-disabled) and [SW-CROSS-SITE-REFUSED](#sw-cross-site-refused);
- [SW-HTTP-SERVER](#sw-http-server), whose lines name no address in a field of their own and share a single count;
- [SW-SOURCE-AUTH-FAILED](#sw-source-auth-failed), [SW-METADATA-AUTH-FAILED](#sw-metadata-auth-failed) and [SW-METADATA-REFUSED](#sw-metadata-refused);
- [SW-LISTENER-LIMIT](#sw-listener-limit), [SW-LISTENER-ADDRESS-REFUSED](#sw-listener-address-refused), [SW-LISTENER-URL-REFUSED](#sw-listener-url-refused) and [SW-LISTENER-AUTH-FAILED](#sw-listener-auth-failed);
- [SW-LISTENER-WEBHOOK-FAILED](#sw-listener-webhook-failed) and [SW-LISTENER-WEBHOOK-REFUSED](#sw-listener-webhook-refused);
- [SW-HLS-SESSION-STARTED](#sw-hls-session-started);
- [SW-SHOUTCAST-LOGIN-INVALID](#sw-shoutcast-login-invalid), [SW-SHOUTCAST-STREAM-UNKNOWN](#sw-shoutcast-stream-unknown) and [SW-SHOUTCAST-HEADERS-INVALID](#sw-shoutcast-headers-invalid);
- [SW-SRT-STREAMID-INVALID](#sw-srt-streamid-invalid), [SW-SRT-MOUNT-REFUSED](#sw-srt-mount-refused) and [SW-SRT-UNENCRYPTED](#sw-srt-unencrypted);
- [SW-SRT-LISTEN-FAILED](#sw-srt-listen-failed), whose lines name no client and share a single count.

## SW-AUTH-BACKOFF

Level: warning.

Too many logins with a wrong user name, password or SRT passphrase came from one address, or from one IPv6 /64 or /48 network, so Skywave refuses every login from it for a while without checking it: those of sources, metadata updates, listeners, administration requests and the web admin.
They are answered with status 429, or for SRT sources with the rejection reason for a wrong passphrase.
The addresses field names the address or network, failures the number of failures counted, and delay how long the refusal lasts.
The delay starts at 2 seconds and doubles with each further failure, up to 5 minutes.
This is logged once when each delay starts; the refusals during it are not logged.

If the addresses belong to one of your sources, or to anyone else who should get in, the password they send is wrong: correct it, then wait for the delay to end or restart Skywave, which forgets every backoff.
If they do not, someone is guessing passwords; [Repeated failed logins](security.md#repeated-failed-logins) describes what the backoff can and cannot stop.

## SW-CONFIG-INVALID

Level: error.

The configuration file has a problem, so skywave serve did not start.
One line is logged per problem; its problem field gives the file, line, column and a description.

The same ID is used, with an error field instead of a problem field, when the configuration was valid but what it describes could not be set up: a TLS certificate or key named in a [[tls.certificate]] table could not be read or did not match, or the mounts could not be set up.
skywave check reads the certificate files too and reports these problems, unless given -no-files; run it as the user Skywave runs as, the owner of the configuration's directory, so that it also shows that this user can read them.
Any other cause should not happen with a file that passes the check; if it does, report it as a bug.

Fix each problem listed, then confirm with skywave check before starting again.
The [configuration reference](configuration.md) describes every key.

## SW-CONFIG-UNREADABLE

Level: error.

The configuration file could not be opened or read, for example because the path is wrong, the file does not exist, the service user cannot read it, or it is larger than 1 MiB.
The error field gives the reason from the operating system.

Check the path given with -config, which defaults to skywave.toml in the current directory, and the file's permissions.

## SW-LANDLOCK-BLOCKED

Level: warning.

The kernel offers Landlock, but a system call filter refused its system calls, so Skywave runs without Landlock, as on a kernel without it.
The filter is usually a service manager's or a container runtime's: an older systemd whose @system-service set leaves out the Landlock calls, or the seccomp profile of a container.

Allow landlock_create_ruleset, landlock_add_rule and landlock_restrict_self in that filter.
The unit Skywave ships allows them with a SystemCallFilter= line of its own; a unit or drop-in of your own that sets SystemCallFilter= needs the same line.
The other commands run without Landlock under such a filter too, without saying so.

## SW-LANDLOCK-CONFIG-LINK

Level: warning.

admin.edit_config is true, but the configuration file that skywave serve was given is a link to a file in another directory, and Landlock lets Skywave write only in the directory that holds the name it was given.
The web admin therefore cannot save changes; it reports an error when it tries.
The config field names the link and the target field the file it leads to.
Give skywave serve the file's own path with -config, for example in a drop-in of the service, so that the directory Skywave writes in is the file's own.
skywave set-admin-password refuses such a link for the same reason, and says so.

## SW-LANDLOCK-FAILED

Level: error.

The kernel offers Landlock, but refused the rules that skywave serve gave it to restrict itself, so Skywave did not start; the error field says why.
A kernel without Landlock does not cause it: Skywave then runs unrestricted and logs that it does.
It should not happen; if it does, report it as a bug with the error and the kernel version.
Until it is fixed, skywave serve -no-landlock starts Skywave without Landlock, as [Restricting Skywave with Landlock](security.md#restricting-skywave-with-landlock) describes.

## SW-LISTEN-FAILED

Level: error.

Skywave could not bind one of the addresses in server.listen, a [[server.listener]] table or a [[server.srt]] table, so it did not start.
The address field names the address and the error field gives the reason.

The usual causes are another process already using the port, an IP address that does not belong to this machine, IPv6 being disabled when server.listen contains an IPv6 address such as the default "[::]:8000", or a port below 1024 without the privilege to bind it.
Listing ":8000" together with "0.0.0.0:8000" or "[::]:8000" also fails, because ":8000" already covers both address families.
On Linux, ss -ltnp lists which process holds a TCP port and ss -lunp a UDP port, as SRT addresses use; on macOS, use lsof -nP -i :8000 with the port in question, and on FreeBSD sockstat -l.

## SW-ROOT-REFUSED

Level: error.

A skywave command was run as root, so it did nothing; skywave serve, for one, did not start.
Skywave never runs as root, whatever the command and whoever owns the configuration: none of its commands needs root's rights, and root could be led by a link or a configuration that the user skywave controls to read or change any file.

Run the command as the user skywave, with sudo -u skywave in front of it, such as sudo -u skywave -- skywave check -config /etc/skywave/skywave.toml, and the server under the systemd unit.
To listen on a port below 1024, give skywave serve the CAP_NET_BIND_SERVICE capability, as [Running as a systemd service](installation.md#running-as-a-systemd-service) describes, or listen on a higher port behind a reverse proxy.

## SW-SERVE-FAILED

Level: error.

Skywave did not start, and exited with status 1, because it could not use server.cache_dir, where mounts keep their hls_rewind.
The error field gives the reason, such as a directory Skywave may not write to, or one that another Skywave is using.
Errors accepting connections never cause this: they are logged as [SW-ACCEPT-FAILED](#sw-accept-failed) and retried.

Make the directory writable for the user Skywave runs as, stop the other server or give it a directory of its own, or set hls_rewind_storage to "memory", then start Skywave again.

## SW-ACCEPT-FAILED

Level: error.

Skywave could not accept a new connection on the listening address in the address field, and keeps retrying, after a delay that grows from 5 milliseconds to 1 second.
It keeps serving the connections it already has, and every other address.
The error field gives the latest error and the failures field how many there have been in a row.
A run of errors is logged when it starts and at most once a minute while it lasts; [SW-ACCEPT-RECOVERED](#sw-accept-recovered) follows when accepting works again.

An error mentioning too many open files means the process ran out of file descriptors: raise the open-file limit as [File descriptor limits](installation.md#file-descriptor-limits) describes, or lower server.max_listeners.
An error about buffer space or memory means the system is short of kernel memory.
Other errors can come from network interfaces being removed or reconfigured underneath the server.

## SW-ACCEPT-RECOVERED

Level: info.

Skywave accepts connections again on the listening address in the address field, after the errors that [SW-ACCEPT-FAILED](#sw-accept-failed) reported.
The failures field gives how many attempts failed in a row.

Nothing needs doing, but look into the cause [SW-ACCEPT-FAILED](#sw-accept-failed) gave if it happens again.

## SW-SHUTDOWN-TIMEOUT

Level: warning.

During shutdown, some connections were still open when server.shutdown_timeout ran out, and Skywave closed them.
This is expected when clients keep connections open, and does no harm beyond cutting those clients off.

If clean shutdowns matter more than shutdown speed, raise server.shutdown_timeout.

The same ID with the message that some streaming connections were abandoned means a source connection, a listener's stream or another request did not stop within server.shutdown_timeout, although Skywave ends them as soon as shutdown begins.
Skywave exits regardless.
This should not happen; if it repeats, report it as a bug with the log.

## SW-RELOAD-REJECTED

Level: error.

Skywave was asked to reload its configuration but did not apply it, because of the problem given in the problem field: the file could not be read, has an invalid value, names a file or directory that cannot be used, or that Landlock did not let Skywave reach when it started, or adds an address for HTTP, Shoutcast or SRT that cannot be bound.
Each problem of the file is logged on its own line.
Nothing in the new file was applied, and Skywave keeps running with the configuration it had.

Fix the problem, check the file with skywave check, and reload again.
A problem that says Skywave cannot reach a file until it is restarted needs a restart instead, as [Restricting Skywave with Landlock](security.md#restricting-skywave-with-landlock) describes.
[Reloading the configuration](configuration.md#reloading-the-configuration) describes reloading.

## SW-SYSTEMD-NOTIFY-FAILED

Level: warning.

Skywave runs under a service manager that asked to be told when it is ready, reloading and stopping, through the socket named in the NOTIFY_SOCKET environment variable, and the message could not be sent; the notification field says which message, and the error field why.
Skywave keeps running, but the service manager may misjudge its state: under the systemd unit's service type, notify, a missed ready message makes systemctl start wait and then fail, and a missed message after a reload leaves systemctl reload waiting under the notify-reload type.
The unit Skywave ships allows the Unix sockets this needs; a unit changed to restrict RestrictAddressFamilies to AF_INET and AF_INET6 prevents it.
[Installing Skywave](installation.md) describes the unit.

## SW-SYSTEMD-SOCKET-INVALID

Level: warning.

At startup, the NOTIFY_SOCKET environment variable named something other than the path of a Unix socket or an abstract socket name starting with @, so Skywave cannot tell the service manager when it is ready, reloading and stopping, and sends it nothing; the error field gives the value.
Skywave keeps running.
Under the systemd unit's service type, notify, systemctl start then waits and fails.

systemd sets a path for the services it starts, so the variable was most likely set by something else, such as a wrapper script or a container runtime; remove it from the service's environment.

## SW-SYSTEMD-WATCHDOG-INVALID

Level: warning.

At startup, the WATCHDOG_USEC environment variable, which systemd sets from WatchdogSec, did not hold a positive number of microseconds, so Skywave runs without its service watchdog; the error field gives the value.
If systemd did set it, systemd restarts Skywave once the interval passes, since Skywave never tells it that it is healthy.

Remove the variable from the service's environment if something other than systemd set it, or set WatchdogSec to a positive duration, or to 0 to turn the watchdog off.
[The service watchdog](installation.md#the-service-watchdog) describes the watchdog.

## SW-WATCHDOG-STUCK

Level: error.

The service watchdog found part of Skywave stuck, so Skywave no longer tells systemd that it is healthy.
The check field names what is stuck: accept loops, connection limits, mounts, password checks, listeners or web admin.
For accept loops, the error field names the listening address whose accept loop has spent half the watchdog interval or longer handing one connection on; for the others, a lock that Skywave takes while serving has been held for half the interval or longer.
The stuck_for field says how long the round of checks had been waiting when the line was logged.
Connections that need what is stuck hang meanwhile.

If it stays stuck for the rest of the interval, systemd ends Skywave with SIGABRT, which writes the stack of every goroutine to the journal, and starts it again; [SW-WATCHDOG-RECOVERED](#sw-watchdog-recovered) follows instead if it comes unstuck in time.
This should not happen: report it as a bug with the log, including the goroutine stacks that follow it in the journal.
[The service watchdog](installation.md#the-service-watchdog) describes the watchdog.

## SW-WATCHDOG-RECOVERED

Level: warning.

The part of Skywave that [SW-WATCHDOG-STUCK](#sw-watchdog-stuck) reported stuck works again, before systemd restarted Skywave, and Skywave tells systemd that it is healthy again.
The stuck_for field says how long the watchdog's checks were held up.

Skywave carries on without a restart; a stall long enough to be logged still points to a bug, so report it with the log if it repeats.

## SW-WATCHDOG-PING-FAILED

Level: warning.

The service watchdog could not tell systemd that Skywave is healthy, because the message could not be sent to the socket named in NOTIFY_SOCKET; the error field says why.
It is logged once until a message gets through again.
If none gets through for the watchdog interval, systemd restarts Skywave.

Check that the service may use Unix sockets: the unit Skywave ships allows them, and a unit changed to restrict RestrictAddressFamilies to AF_INET and AF_INET6 prevents it.
[Installing Skywave](installation.md) describes the unit.

## SW-HTTP-PANIC

Level: error.

A request handler, the code sending a stream to a listener, the code serving a Shoutcast or SRT source, the code reading a new connection's PROXY header or completing its TLS handshake, or a relay hit a programming error (a panic).
Skywave closed that connection and kept serving everyone else; a relay tries again after its usual wait.
The fields give what is known of the client, such as its address, the request method and path or the mount, for an SRT source only the address it connected to, or for a relay its mount and relay_url, then the panic value and a stack trace.

This is a bug in Skywave.
Please report it with the log line.

## SW-HTTP-SERVER

Level: warning.

Go's HTTP server reported a problem with a connection it was serving.
The message text comes from Go's HTTP server.

An occasional line is normal; many of them point at clients or a proxy sending requests the server cannot read.
Errors accepting connections are logged as [SW-ACCEPT-FAILED](#sw-accept-failed) instead.

## SW-HTTP3-LISTEN-FAILED

Level: error.

Skywave bound the UDP socket of an address with http3 but could not start accepting HTTP/3 connections on it.
The address field names the address and the error field gives the reason.
TCP connections to the address are not affected, and clients that do not get HTTP/3 use HTTP/1.1 or HTTP/2 instead.

This points at a bug in Skywave; please report it with the log line.
A restart, or a reload that turns http3 off on the address and another that turns it on again, tries again.

## SW-HTTP3-UDP-BUFFER-SMALL

Level: warning.

The UDP socket of an address with http3 has a smaller receive buffer than the 7 MiB that the QUIC implementation asks the system for, because the system allows less.
The address field names the address, bytes the size the system reports and wanted the size asked for.
Under heavy HTTP/3 traffic, packets that arrive while the buffer is full are dropped and sent again, which slows those connections down.

On Linux, raise the limit with the sysctl net.core.rmem_max, for example to 7340032, and keep it in a file under /etc/sysctl.d, then restart Skywave.
With few HTTP/3 clients the warning can be left alone.

## SW-HTTP3-ACCEPT-FAILED

Level: error.

Skywave stopped accepting HTTP/3 connections on an address after an error, while its TCP connections go on.
The address field names the address and the error field gives the reason.
HTTP/3 connections already open stay open, and clients use HTTP/1.1 or HTTP/2 for new connections.

Restart Skywave, or reload once with http3 off on the address and once with it on, to accept HTTP/3 again.

## SW-HTTP3-HANDSHAKE-LIMIT

Level: warning.

An HTTP/3 connection was refused because 1024 clients had already started a handshake on the address without finishing it.
The address field names the listening address and remote the client refused.
It is logged at most once a minute, however many connections are refused; the http3_handshakes reason of skywave_connection_refusals_total counts them all.

Clients refused use HTTP/1.1 or HTTP/2 instead if they can, connections already open are not affected, and HTTP/3 connections are accepted again as soon as handshakes finish or time out, which server.read_header_timeout sets.
As clients must have shown by then that their address is real, this takes many addresses at once: an attack, or very many listeners who connect again in the same moment on a server too busy to answer them.
[Securing a server](security.md) describes these limits.

## SW-HTTP3-CONNECTION-ENDED

Level: debug.

An HTTP/3 connection ended with an error rather than being closed by either side, for example because the client went silent for longer than the 30-second idle timeout or a network path between them broke.
The address field names the listening address, remote the client, and error the reason.

Clients on mobile networks cause these all the time, which is why they are logged only at debug level.
Many of them for one client that cannot play a stream usually mean that something between the client and Skywave drops UDP packets.

## SW-HTTP3-STOP-FAILED

Level: warning.

When a reload turned http3 off on an address, or while shutting down, Skywave could not stop accepting HTTP/3 connections on it cleanly.
The address field names the address and the error field gives the reason.
Skywave carries on: the socket is closed once its last connection ends, or when Skywave stops.

## SW-HTTP3-CLOSE-FAILED

Level: warning.

The UDP socket of an address with http3 could not be closed, after its last HTTP/3 connection ended or while Skywave was shutting down.
The address field names the address and the error field gives the reason.
The socket may keep its UDP port until Skywave stops; a reload that turns http3 on there again can then fail with [SW-RELOAD-REJECTED](#sw-reload-rejected).

## SW-HTTP3-SHUTDOWN-FAILED

Level: warning.

While shutting down, Skywave could not close its open HTTP/3 connections cleanly.
The error field gives the reason.
The connections end anyway when Skywave closes the UDP sockets just after; clients see them drop rather than close.

## SW-SOURCE-AUTH-FAILED

Level: warning.

A source was refused with status 401, a Shoutcast source with a line starting with "invalid password", or an Ultravox source with Deny, because it sent no user name and password, a wrong user name or password, or because its password could not be checked within 10 seconds while the server was busy checking others.
An SRT source is refused with this ID, and the SRT rejection reason for a wrong passphrase, when it encrypted its stream with a passphrase other than the one in its mount's srt_passphrase_file.
The mount and remote fields name the mount and the source's address.
The password and the passphrase are never logged.

Check that the source uses the mount's source_user and the password that source_password_hash was made from, or for an SRT source the passphrase in srt_passphrase_file and a key length the encoder supports.
A few of these from unknown addresses usually mean someone is guessing passwords; see [Repeated failed logins](security.md#repeated-failed-logins).
After 3 failures from one address, Skywave stops checking its passwords for a while and logs [SW-AUTH-BACKOFF](#sw-auth-backoff) instead.

## SW-SHOUTCAST-LOGIN-INVALID

Level: warning.

A connection to an address with a shoutcast_mount did not send a login line Skywave could read within server.read_header_timeout: the line was missing, longer than 1024 bytes, empty, held control characters, or ended in a stream ID outside 1 to 65535.
Skywave answered "invalid login" and closed the connection.
The remote and address fields name the client and the Shoutcast address, and the error field says what was wrong; the line itself is never logged, since it holds a password.

Check that the encoder is set to the Shoutcast protocol and to the right port: an HTTP client or an Icecast source that connects to a Shoutcast address is refused this way or with a wrong password.

The same ID is logged for an Ultravox source whose first messages are malformed, are not the cipher request and the login, give a version newer than 2.1, a stream ID outside 1 to 2147483647, or a user ID or password that cannot be deciphered, or that do not arrive within server.read_header_timeout.

## SW-SHOUTCAST-STREAM-UNKNOWN

Level: warning.

A Shoutcast source gave a stream ID, as password:#N or in its Ultravox login, that no [[mount]] table's shoutcast_id names, so it was refused with the line "invalid password: no mount has this stream ID", or for Ultravox with Stream ID Error.
The stream_id field gives the ID.
The same ID is logged when the address's shoutcast_mount cannot be used, because it is not a listed mount and server.max_mounts is 0.

Set shoutcast_id on the mount the source should stream to, or remove the stream ID from the encoder's password.

## SW-SHOUTCAST-HEADERS-INVALID

Level: warning.

A Shoutcast source logged in with the right password, but the header lines that follow were larger than server.max_header_bytes, more than 100 lines, held control characters, or did not end with an empty line within server.read_header_timeout.
For an Ultravox source, its configuration messages were malformed, more than 100, or did not end with the message saying it is ready within server.read_header_timeout.
Skywave closed the connection without attaching the source.
The error field says which.

## SW-SRT-LISTEN-FAILED

Level: error.

The UDP socket of an SRT address failed while Skywave was running, which disconnects the sources that were streaming through it.
The address field names the address and the error field gives the operating system's reason.
Skywave binds the address again by itself, at most once a second, and the sources can then connect again.

On Windows, a single UDP packet larger than SRT allows makes the socket fail, and anyone who can reach the port can send one; the error field then says that a message was larger than the internal message buffer.
If that happens again and again, let only the addresses of your sources reach the port, with the Windows firewall or the network's.
Otherwise, the error field usually points at the network interface or the system's limits.

The line is written at most 5 times a minute for all addresses together, as [Lines left out of the log](#lines-left-out-of-the-log) describes.

## SW-SRT-REBIND-FAILED

Level: error.

The socket of an SRT address failed, as [SW-SRT-LISTEN-FAILED](#sw-srt-listen-failed) describes, and the address could not be bound again, so no source can connect to it.
The address field names the address and the error field gives the operating system's reason.
Skywave tries again every second, and writes a line at level info once the address takes sources again.

Check that no other program has taken the UDP port and that the address still belongs to the machine.

## SW-SRT-STREAMID-INVALID

Level: warning.

An SRT source was refused because its stream ID could not be used.
The stream ID must name the mount, as a mount path such as /live or in the form #!::r=/live,m=publish, as [Connecting sources](sources.md) describes.
The source is refused when the stream ID is empty or longer than 512 bytes, uses the #! form without the r key or with an empty one, gives a key twice or a part without an equals sign, asks for a mode other than publish, for example request, which players use to receive a stream, or a type other than stream.
The stream_id field gives what the source sent, with the value of every key Skywave does not read replaced by hidden, and the error field what was wrong.

Set the stream ID in the encoder, for ffmpeg with streamid= in the srt:// URL.
Players cannot receive streams over SRT from Skywave: they connect to the HTTP addresses.

## SW-SRT-MOUNT-REFUSED

Level: warning.

An SRT source named a mount in its stream ID that takes no SRT source: either no [[mount]] table lists the path, or its table does not set srt_passphrase_file.
Skywave does not create mounts on the fly for SRT sources.
The mount field gives the path, and stream_id what the source sent, with the value of every key Skywave does not read replaced by hidden.

Add srt_passphrase_file to the mount's [[mount]] table, or add a table for the path, and reload; or correct the stream ID in the encoder.

## SW-SRT-UNENCRYPTED

Level: warning.

An SRT source asked for a mount that takes SRT sources without encrypting its stream, so it was refused with the SRT rejection reason for a missing passphrase.
Skywave requires encryption, because the passphrase is what lets an SRT source in.

Set the passphrase from the mount's srt_passphrase_file in the encoder, for ffmpeg with passphrase= in the srt:// URL.

## SW-SRT-UNPACED

Level: warning.

An SRT source was disconnected because it sent audio faster than real time for so long that more of it was waiting than Skywave holds in memory.
SRT gives a receiver no way to slow a sender down, so a mount whose unpaced_source is "throttle" cannot either.
The limit field says how many bytes may wait.
[SW-SOURCE-UNPACED](#sw-source-unpaced) came earlier for the same source, when it first went further ahead than unpaced_allowance.

Make the source send at real-time pace: with ffmpeg, add -re before the input.
Raising unpaced_allowance does not help unless the source gets ahead once and then keeps to real time.

## SW-SRT-ACCEPT-FAILED

Level: warning.

An SRT source gave the right passphrase, but its connection could not be set up, usually because the source gave up or sent the same request twice while Skywave answered.
It is also refused, with SRT's rejection reason for a rogue peer, when it announces packets of fewer than 76 bytes, too small to hold SRT's headers and some data.
The error field gives the reason.

The source normally tries again.
If this repeats, check the network between the source and Skywave.
If the error field names the packet size, correct the MTU or MSS setting in the encoder, normally 1500; an encoder without such a setting is faulty.

## SW-SRT-BUFFER-FULL

Level: warning.

An SRT source was disconnected because more than 25600 of its packets were waiting in its receive buffer.
SRT keeps each packet until the time its timestamp gives, plus the latency, so packets pile up when the source sends them faster than their timestamps advance, or with timestamps far in the future.
Skywave stops there, since the packets would otherwise take ever more memory.
The packets field says how many were waiting, and limit how many may.

The encoder's SRT timestamps are wrong, so update the encoder or use another one.
If they are right, the source asks for a very long latency for the packets it sends: lower the latency in the encoder, or send more audio in each packet.

## SW-SRT-FORMAT-UNKNOWN

Level: warning.

An SRT source connected, but Skywave did not recognize the start of its stream within the first 64 KiB, or the stream ended or fell silent for the mount's source_timeout before it could tell, so the source was disconnected before it was attached to its mount.
SRT sources declare no content type, so Skywave recognizes the format from the stream itself: an Ogg stream must start with its first page and a native FLAC stream with its fLaC marker, while an MP3 stream, or an AAC stream in ADTS framing, must show three frames in a row.
The error field says what happened.

Make the encoder send one of these formats without a container around it: for ffmpeg, -f mp3, -f adts, -f ogg or -f flac, not the MPEG-TS that ffmpeg uses for srt:// by default.

## SW-SOURCE-TYPE-REFUSED

Level: warning.

A source was refused with status 415, or a Shoutcast source with the line "content type refused", because the Content-Type it declared is not one listeners may receive: Skywave accepts only audio and video types, application/ogg, application/x-ogg and application/octet-stream, as [The stream's content type](sources.md#the-streams-content-type) describes.
The content_type field gives what the source sent.

Set the source's content type to the stream's real format, such as audio/mpeg for MP3 or audio/ogg for Ogg.
A source that declares a web page, image or script type is either misconfigured or trying to serve something other than audio to listeners.

## SW-SOURCE-BUSY

Level: warning.

A source was refused with status 403 because its mount already has a connected source and the mount's on_source_conflict is "reject".
A Shoutcast source is refused with the line "stream in use" instead, and an Ultravox source with "NAK:Stream In Use".
An SRT source refused this way is disconnected once its format has been recognized.
The source that was already connected keeps streaming.

This happens when two sources are configured for the same mount, or when a source reconnects before Skywave has noticed that its previous connection is gone; the old connection is dropped after source_timeout at the latest, and the source can then connect.
If a reconnecting source should take its mount back at once, set the mount's on_source_conflict to "replace"; [When a second source connects](mounts-and-fallback.md#when-a-second-source-connects) explains what that changes.

## SW-SOURCE-RELAY-MOUNT

Level: warning.

A source was refused with status 403, or a Shoutcast source with the line "mount relays another server and takes no sources", because its mount has a relay_url, which makes the relay the mount's only source.

Stream the source to another mount, or remove the mount's relay_url if it should take sources again.

## SW-SOURCE-MOUNT-REMOVED

Level: warning.

A source was refused with status 403, or a Shoutcast source with the line "mount was removed and takes no new source", because a reload removed its mount's [[mount]] table while another source was streaming to it, or while this source's password was being checked.
An SRT source refused this way is disconnected once its format has been recognized.
Such a mount keeps its old settings and its current source until that source leaves, and takes no other source in the meantime, even with on_source_conflict set to "replace".
A mount removed with no source is gone at once, and a source whose password was still being checked when it went is refused rather than left streaming to a mount no listener can reach.
The same refusal meets a source whose password was still being checked when a reload changed which password its path asks for: by giving the path a [[mount]] table with another source_user or source_password_hash, or, for a mount created on the fly that ended meanwhile, by changing those in [mount_defaults].
Such a source only has to connect again, with the password the path now asks for.

If the mount should stay, add its [[mount]] table back and reload: the mount becomes listed again and takes sources under that table's settings.
If the source should move to another path, point it at the new path.
Once the current source leaves, the path is treated under the current configuration.

## SW-RELAY-CONNECT-FAILED

Level: warning.

A relay could not get a stream from the server it relays from: the connection, the TLS handshake or the answer's head took more than 10 seconds, the connection failed, the server answered with a status other than 200, such as 401 for a wrong password or 404 for a mount without a source, it redirected more than 5 times, it declared a content type listeners may not receive, or it answered with a stream that ended before any audio arrived.
The mount and relay_url fields name the relay, the error field says what failed, and attempts counts the failures in a row, including the end of a stream that had been playing; a stream that plays for a minute starts the count again.
Skywave tries again after a wait that grows from 1 second to 1 minute, as [Connecting sources](sources.md) describes, and logs every failure while attempts is at most 3, then at most one a minute.

Check that relay_url points at a stream that is playing, and that the user name and the password in relay_password_file are right.
For an https URL, the server's certificate must be valid for its host name and signed by an authority the system trusts.

## SW-RELAY-FAILED

Level: error.

A relay has had no stream from the server it relays from for 30 seconds.
It keeps trying, and the relay_failed event is sent; the down field says how long it has been without a stream.
The [SW-RELAY-CONNECT-FAILED](#sw-relay-connect-failed) lines before it say why.
When a stream plays again, Skywave logs that the relay receives a stream again and sends the relay_recovered event.

## SW-RELAY-ART-FAILED

Level: warning.

The metadata of a relayed stream names cover art on the upstream's host, and Skywave could not store it: the request failed or took more than 10 seconds, the upstream answered with a status other than 200 or redirected the image to another host, or the image was not a JPEG, PNG or WebP image or would pass server.art_max_bytes, server.art_total_bytes or the mount's share of them.
The mount's artwork_url keeps the upstream's URL, and Skywave does not try that URL again during the same stream, unless another image has failed since.
The art_url field gives the image's URL without its query, and the error field says what failed.

Check that the image's address works, and raise server.art_max_bytes if the upstream's images are larger; [Cover art](metadata.md#cover-art) describes the limits.

## SW-RELAY-FIELDS-LEFT-OUT

Level: warning.

A relayed stream names a song with extended fields that Skywave cannot use, so the mount has the song's title without them.
The error field says why: the json value in the stream's metadata is not a JSON object, or it holds more than 32 fields, not counting the song, a field name that is not usable, or a list or object as a value.
All the fields of that json value are left out then.
When the json value alone holds 32 fields and the artwork URL comes beside them, only the artwork URL is left out.
The line is logged once for each connection to the upstream, even if later titles have the same problem.

Correct the fields where the upstream gets its metadata; [Extended fields](metadata.md#extended-fields) lists the rules.

## SW-DESTINATION-REFUSED

Level: warning.

A relay, the cover art of a relayed stream, or an event webhook would have connected to an address of this machine or of a private network, and Skywave refused it, since server.allow_private_destinations is false; nothing was sent.
The error field gives the address, after the host name was resolved, and what kind it is, such as loopback, private, link-local, unique local, multicast or unspecified.
For a relay, the mount and relay_url fields name it, and the line is logged as [SW-RELAY-CONNECT-FAILED](#sw-relay-connect-failed) would be: Skywave keeps trying, and the relay_failed event follows after 30 seconds.
For cover art, the art_url field names the image, and artwork_url keeps the upstream's URL.
For an event webhook, the webhook, event and mount fields say which, and the event is given up at once, without trying again.

If the address is that of a server you mean to reach on your own network or on this machine, set server.allow_private_destinations to true in the configuration file and reload.
Otherwise, the upstream, a redirect from it, or the host name's DNS points somewhere it should not: check relay_url or the webhook's url, and what its host name resolves to.

## SW-MOUNT-LIMIT

Level: warning.

A source connected to a path with no [[mount]] table, and was refused with status 503 because server.max_mounts mounts created on the fly already exist.
A Shoutcast source is refused with the line "server cannot create more mounts" instead, and an Ultravox source with "NAK:Stream In Use".
The mounts that exist keep streaming.

If this many mounts are expected, raise server.max_mounts.
If not, sources with the default password are creating mounts at paths you did not intend; check their paths in the log, and consider giving the mounts you use [[mount]] tables and a different mount_defaults.source_password_hash, as [Mounts and listeners](mounts-and-fallback.md) describes.

## SW-SOURCE-ATTACH-FAILED

Level: error.

A source that logged in with the right credentials could not be attached to its mount for a reason Skywave does not expect, so it was refused.
An Icecast source was answered with status 500, a Shoutcast source with "source could not be attached", and an Ultravox source with a refusal of its stream; an SRT connection was closed.
The error field gives the reason.

This is a bug in Skywave.
Please report it with the log line.

## SW-ULTRAVOX-KEY-FAILED

Level: error.

An Ultravox source asked for the key that enciphers its login, but Skywave could not make one, so the connection was closed before the login.
This should not happen: when the system's random source fails, Skywave exits with the message "crypto/rand: failed to read random data" instead.
Report the line as a bug.

## SW-SOURCE-TIMEOUT

Level: warning.

A connected source sent no data for longer than the mount's source_timeout, so Skywave closed its connection.
The timeout field gives the limit, and the bytes and duration fields how much the source sent and for how long.

Check that the source is still running and that the network between it and Skywave is not dropping traffic.
If the source sends in bursts with longer pauses, raise the mount's source_timeout.

When Skywave runs on macOS and the source on the same machine, this also happens to a source that ended normally, ffmpeg for example.
macOS sometimes does not tell Skywave that the source closed its connection, so Skywave notices only after source_timeout, and the mount's fallback starts that much later.
A shorter source_timeout shortens the wait.
When bytes is 0 and the source connects through an HTTP proxy such as nginx, the proxy is probably not passing the stream on; connect the source to Skywave itself, as [nginx in front of listeners](security.md#nginx-in-front-of-listeners) explains.

## SW-SOURCE-CONNECTION-LOST

Level: warning.

The connection to a source failed while it was streaming, for example because it was reset or a network error occurred.
The error field gives the reason, and the bytes and duration fields how much the source sent and for how long.

ffmpeg streaming with SOURCE, that is with -legacy_icecast 1, resets the connection whenever it finishes, so a stream it ended on purpose is logged this way.
Otherwise, check the source and the network between it and Skywave.

## SW-SOURCE-PASSTHROUGH

Level: warning.

A source connected with a Content-Type whose format Skywave cannot split into frames, given in the content_type field, so its stream is passed through as it arrives.
Listeners still receive the stream, but each may start in the middle of a frame, which most players handle by skipping ahead to the next one.
A format whose stream begins with a header that players need, such as WebM or Matroska, is different: only listeners connected from the source's start can play it, and the others hear nothing.

If the source actually sends MPEG audio, AAC, Ogg or FLAC, set its content type to one [Formats](formats.md) lists, for example audio/mpeg, audio/ogg or audio/flac; with ffmpeg, use -content_type.
If it sends a format with such a header, have it send one of the formats listed there instead.
Otherwise nothing needs to be done.

## SW-SOURCE-RESYNC

Level: warning.

A source's MPEG audio, AAC, Ogg or FLAC stream contained data that was not part of a frame or page, so Skywave dropped it and continued at the next whole frames or pages.
The times field counts how often this happened since the last such warning, which is logged at most once a minute, and dropped_bytes gives the bytes dropped since the source connected.
Listeners receive only the whole frames, never the dropped data.
For MPEG audio and AAC, a frame that lost bytes is dropped too, as is a frame directly followed by data that is not a frame, since the two cannot be told apart, so dropped_bytes may include a whole frame for each place the stream was damaged.

Occasional warnings point to corruption between the source and Skywave, or to an encoder that inserts other data into its stream.
If they are frequent, check the source's network link and its encoder settings, and check that the stream contains only one format.

## SW-SOURCE-NO-FRAMES

Level: warning.

A source that declared MPEG audio, AAC, Ogg or FLAC, given in the content_type field, sent 65536 bytes in a row without a whole frame or page of that format, so Skywave disconnected it.
The line has a limit field in that case.

The same line, with a skipped_limit field instead, means the source sent 16777216 bytes of data that Skywave drops, such as ID3v2 tags or FLAC metadata blocks other than STREAMINFO, without a single whole frame between them.
Its mount would otherwise stay live while listeners receive no audio.

The source's Content-Type does not match what it sends.
Set the content type to the format the encoder produces; with ffmpeg, -content_type sets it, and the -f option sets what is actually sent.
A format Skywave does not split into frames needs a content type of its own, which Skywave then passes through.

## SW-SOURCE-DRIFT

Level: warning.

A source's clock has drifted from real time by more than the mount's drift_warning_ppm over the last five minutes of its audio.
The message says whether it sends audio faster or slower than real time and by about how many seconds per hour; drift_ppm gives the estimate, drift_warning_ppm the limit, and jitter how unevenly the audio arrives.
[Monitoring](monitoring.md) describes the measurement.

A few hundred ppm usually means the encoder's sound card or the computer's clock runs fast or slow.
Listeners' players absorb small drifts; a large one makes a listener's buffer slowly fill up or run dry, causing pauses.
If the encoder can lock its output to a clock synchronised with NTP, or resample to a reference clock, enable that.
A drift of thousands of ppm often means the source is sending a file at the wrong pace or with a wrong sample rate in its headers.
Raise drift_warning_ppm if the drift is known and harmless.

## SW-SOURCE-SILENCE

Level: warning.

A source has sent nothing but digital silence, audio whose every sample is zero, for longer than its mount's silence_warning.
The silence field gives the length of the silence so far, counted in the source's audio, and silence_warning the limit.
When the source sends audio again, an INFO line says how long the silence lasted.
[Dead air from a source](monitoring.md#dead-air-from-a-source) describes how Skywave tells silence without decoding.

The encoder is still running and connected, but what feeds it has stopped: a playout program that reached the end of its playlist, crashed or is paused, a sound device that was unplugged or muted in software, or a Liquidsoap script whose sources all failed and that fell back to blank audio.
Check the program that feeds the encoder, and its audio routing, rather than the network or the encoder's settings.
If a mount carries silence on purpose, such as a test stream, set its silence_warning to "0s" to turn the warning off, or raise it above the longest pause expected.

## SW-SOURCE-UNPACED

Level: warning.

A source sent audio faster than real time, more than its mount's unpaced_allowance ahead of the time since its first audio arrived.
The slow gain of a clock that runs up to 1000 parts per million fast is left out of it, so an encoder with such a clock is not the cause.
The speed field says how many times faster than real time it has sent audio on average, and unpaced_allowance the limit.
With the mount's unpaced_source set to "throttle", the default, the source stays connected and Skywave reads from it at real-time pace from then on, so the sender slows down; this is logged once per connection.
With "refuse", the source was disconnected.

This usually means a file is being sent without real-time pacing: with ffmpeg, add -re before the input.
A speed close to 1 means the source sends at the right pace but began far ahead, for example an encoder with a buffer larger than the allowance; raise unpaced_allowance to cover it.
When [SW-SOURCE-DRIFT](#sw-source-drift) came earlier for the same source with a drift_ppm above 1000, the source sends slightly too fast all the time, for example with a wrong sample rate in its headers, and has gained the allowance bit by bit; a larger allowance only puts this off.
[Connecting sources](sources.md) describes the check.

## SW-SOURCE-UNDERRUN

Level: warning.

The mount's de-jitter buffer ran empty: its source sent no audio for longer than the buffer's depth, given in the dejitter_buffer field, covers.
The underruns field counts how often this has happened during the source's connection.
The source stays connected; its listeners hear silence or a gap until the buffer holds dejitter_buffer of audio again, and then hear the audio that arrived late, so the stream continues without losing any.

An occasional underrun means the link from the source had a stall longer than the buffer; raising the mount's dejitter_buffer, up to 10s, covers longer stalls at the cost of more delay.
Frequent underruns mean the source cannot keep up with real time at all, for example because its upload bandwidth is below the stream's bitrate; check the source's speed in GET /api/v1/mount, described in [Administration endpoints](admin.md#get-apiv1mount).
The [configuration reference](configuration.md) describes the buffer.

## SW-SOURCE-STREAM-REFUSED

Level: warning.

Skywave disconnected a source because it cannot follow the structure of the source's Ogg or FLAC stream; the reason field says what was wrong.
[Formats](formats.md) lists what Skywave needs: every logical stream must use a codec it recognises, the stream must begin with the first page of each logical stream, an Ogg FLAC stream must say how many header packets it has, one link may hold up to 16 logical streams, the header pages of one link of the stream may take up to 262144 bytes, so may one packet of audio, and the stream may send up to 1048576 bytes before its first page where a listener could start playing.
The setup data a native FLAC stream sends before its first frame, its marker and STREAMINFO, has the same limit.

If the reason names an unknown codec, the stream carries something other than Opus, Vorbis, FLAC or Speex audio, for example video; send audio only.
If the header pages are too large, the comment header probably holds a large embedded picture; remove it or make it smaller in the encoder's settings.
A stream that did not begin with its first pages usually comes from a source that started sending in the middle of a stream; restart it so that it sends from the beginning.

## SW-SOURCE-INCOMPATIBLE

Level: warning.

A source took a mount over, as on_source_conflict = "replace" allows, or connected to a mount whose listeners were waiting within its reconnect_grace, but its stream cannot continue the one the mount's listeners were playing, so those listeners received the end of the old stream and were disconnected.
New listeners receive the new stream.
The differences field names each parameter that differs, with the value the listeners' players were set up for and the new one, for example "sample rate 48000 instead of 44100".
[What a fallback's stream must match](mounts-and-fallback.md#what-a-fallbacks-stream-must-match) lists what must match for each format.

Configure the encoders that feed the mount with the same format, sample rate and channel layout, so that a source that reconnects or takes over continues the stream instead of disconnecting the listeners.

## SW-SOURCE-NEW-STREAM

Level: warning.

A source went on with another native FLAC stream on the same connection, as when it sends files one after another, and that stream has another format than the one before it, so the mount's listeners received the end of the first stream and were disconnected.
The source stays connected, and listeners who connect again receive the new stream.
The differences field names each parameter that differs, as for [SW-SOURCE-INCOMPATIBLE](#sw-source-incompatible).
[Native FLAC](formats.md#native-flac) says which streams listeners play on through.

Convert the files to one sample rate, number of channels and bits per sample before the source sends them, or have the source encode one continuous stream.

## SW-FALLBACK-FILE-MISMATCH

Level: warning.

A source is streaming to a mount whose fallback_file cannot continue its stream, or a reload gave such a file to a mount with a source.
Nothing is wrong yet, but when the source disconnects, the mount will not play the file.
The fallback_file field names the file without its directory, and the differences field names each parameter that differs with the source's value and the file's, for example "sample rate 48000 instead of 44100".

Make the file again with the source's format and parameters and reload the configuration, or change the source's encoder to match the file.
[Playing a file while there is no source](mounts-and-fallback.md#playing-a-file-while-there-is-no-source) gives a command for each format.

## SW-ROLL-MISMATCH

Level: warning.

A source is streaming to a mount whose preroll_file or postroll_file, or one of whose midroll_files, does not match its stream, or a reload gave such a file to a mount with a source.
Listeners do not hear the file; they receive the stream alone.
The preroll_file, midroll_file or postroll_file field names the file without its directory, and the differences field names each parameter that differs with the source's value and the file's, for example "sample rate 48000 instead of 44100".

Make the file again with the source's format and parameters and reload the configuration, or change the source's encoder to match the file.
[Files that match the stream](rolls.md#files-that-match-the-stream) says what must match.

## SW-FALLBACK-REFUSED

Level: warning.

A mount without a source did not play its fallback.
The mount field names the mount, the fallback field its fallback, and fallback_content_type the Content-Type of the fallback's stream.
When it is the mount's fallback_file that did not play, the fallback_file field names it, without its directory, in place of fallback.

The cause is one of these:

- the fallback's stream cannot continue the stream the mount's last source played, and the differences field names each parameter that differs with the mount's value and the fallback's, for example "sample rate 48000 instead of 44100";
- it is a stream Skywave does not switch a mount to, such as Ogg Vorbis, Ogg Speex or an Ogg stream with more than one logical stream, and the reason field says which.

Once reconnect_grace has passed without a source, the mount's listeners are disconnected and new ones are answered with status 404, until its fallback plays a stream that qualifies or a source connects.
A mount that also has a fallback_file it can play plays that instead when its fallback is refused.
The line is logged once for each stream of the fallback that is refused, and once for a file each time the mount turns to it.

Make the fallback's source send the same format with the same parameters as the mount's own source; for Ogg, send Opus or FLAC in a single logical stream.
For a file, make it again with the parameters of the mount's source, as for [SW-FALLBACK-FILE-MISMATCH](#sw-fallback-file-mismatch).
[What a fallback's stream must match](mounts-and-fallback.md#what-a-fallbacks-stream-must-match) lists what must match for each format.

## SW-FLAC-LARGER-BLOCKS

Level: warning.

A mount's Ogg FLAC stream goes on, in a new link of the chain, with larger blocks than the link before had.
The mount field names the mount, block_size gives the new link's largest block in samples, and previous_block_size that of the link before.
It happens when a source, a fallback or a roll whose encoder uses larger blocks takes the place of another, or when one source starts such a link itself.
The line is logged at most once a minute for each mount.

The stream is correct, and Skywave sends it whole: each link has headers of its own, which give its largest block.
The silence that some listeners then hear comes from their player.
ffmpeg, as of version 9.1, and players that use its decoder, such as mpv 0.42, keep the limit of the first link they played and refuse every larger block, with the message "blocksize 4096 > 1024" in ffmpeg's own output.
They stay connected and silent until they connect again, or until a link with blocks small enough comes back.
Skywave does not disconnect them, since that would disconnect the listeners whose players follow.

To avoid it, make everything that plays on the mount use the same block size: its sources, its fallback, its fallback_file and its rolls.
ffmpeg sets the block size with -frame_size 4096, and the flac command with --blocksize=4096.
A preroll_file with smaller blocks than the stream has the same effect on those players, without this line.

## SW-METADATA-AUTH-FAILED

Level: warning.

A request to /admin/metadata, /admin.cgi or POST /{mount}/metadata was refused with status 401 because it sent no user name and password, a wrong user name or password, or because its password could not be checked within 10 seconds while the server was busy checking others.
The remote and path fields name the client's address and the request, and mount names the mount when the request was checked against its source credentials.
The password is never logged.

Check that the source or tool uses the mount's source_user and the password that source_password_hash was made from, the same credentials it streams with.
A source that was connected when a reload changed them may keep using its earlier ones, but only from its own address and until it disconnects, as [Changing a source password](security.md#changing-a-source-password) describes.
Many of these from unknown addresses usually mean someone is guessing passwords; see [Repeated failed logins](security.md#repeated-failed-logins).
After 3 failures from one address, Skywave stops checking its passwords for a while and logs [SW-AUTH-BACKOFF](#sw-auth-backoff) instead.

## SW-METADATA-REFUSED

Level: warning.

A request to /admin/metadata, /admin.cgi or POST /{mount}/metadata, or the web admin's metadata form, was refused for a reason other than its credentials.
The status field gives the status sent and the reason field the reason, which is also in the response body.
The reasons are:

- a missing mount, mode or song parameter, a mode other than updinfo, or an unsupported charset;
- on /admin.cgi, a missing pass parameter (401), a sid that is not a number from 1 to 65535, or no mount for the stream ID or the address (404);
- a json parameter or body Skywave cannot read, or a field name it cannot use;
- too many fields or fields too large (413);
- an update without a song, artist or title;
- a body that is neither form-encoded nor multipart (415);
- no mount at the path (404), or a mount without a source (409);
- a body that sent nothing for server.request_body_timeout or took more than a minute in all (408).

A 409 is usually harmless: a source sent a title just before or after its stream, while no source was connected.
For the others, check the request the tool sends against [Administration endpoints](admin.md); the mount parameter must be the mount's path with its leading slash.

## SW-METADATA-ART-LEFT-OUT

Level: warning.

A metadata update set the song and its other fields, but Skywave left out its image, the cover art or the artwork_url, so listeners see the title without it.
The reason field gives the reason, which is also in the answer to the request.
The reasons are:

- a url or artwork_url that is not an absolute http or https URL, or is longer than 1024 bytes;
- cover art larger than server.art_max_bytes, that is empty, or that is not a JPEG, PNG or WebP image;
- cover art in a form-encoded body, which cannot carry it: send a multipart/form-data body with the image in a part named art;
- an update that already has 32 fields, which leaves no room for artwork_url;
- cover art that would take the stored art past server.art_total_bytes, or past the mount's share of it.

The last means the stored cover art is at its limit even after dropping the images nothing refers to, and the reason says which limit.
Across every mount, raise server.art_total_bytes, or lower metadata_history so that fewer images stay referred to.
For one mount's share, metadata_history plus 2 times server.art_max_bytes, the mount is sending new images faster than its history lets them go, or the images are larger than they need to be.

## SW-ADMIN-AUTH-FAILED

Level: warning.

A request to the JSON API or to an Icecast-compatible endpoint under /admin/, a sign-in to the web admin, or a change to the configuration there, was refused with status 401 because it sent no user name and password, a wrong user name or password, or because its password could not be checked within 10 seconds while the server was busy checking others.
The remote and path fields name the client's address and the endpoint, and mount names the mount when the request was checked against a mount's source credentials.
The password is never logged.

Check that the client sends the administrator's user name and password, or for an endpoint about one mount, that mount's source user name and password; [Credentials](admin.md#credentials) describes which endpoint accepts which.
A browser or tool usually sends one request without credentials first and logs this once before it asks for them.
Many of these from unknown addresses usually mean someone is guessing passwords; see [Repeated failed logins](security.md#repeated-failed-logins).
After 3 failures from one address, Skywave stops checking its passwords for a while and logs [SW-AUTH-BACKOFF](#sw-auth-backoff) instead.

## SW-ADMIN-DISABLED

Level: warning.

A request to an endpoint that needs the administrator, or a sign-in to the web admin with an empty mount field, was refused with status 403 because the configuration sets no admin.password_hash, so no administrator exists.
The remote and path fields name the client's address and the endpoint.

To use the endpoint, make a hash with skywave hash-password, set it as password_hash in an [admin] table, as the [configuration reference](configuration.md#adminpassword_hash) describes, and reload; skywave set-admin-password does both steps in the file for you.
If no one should administer the server, the refusal is expected.

## SW-CONFIG-SAVE-FAILED

Level: warning.

A change to the configuration made in the web admin could not be saved or applied, for a reason other than problems in the configuration, so the configuration file is as it was before.
The config field names the file, and error says what failed, such as a directory that Skywave may not write to or a full disk.
[Running as a systemd service](installation.md#running-as-a-systemd-service) describes how to let the service write to the configuration's directory.

## SW-CONFIG-NOT-RESTORED

Level: error.

Skywave saved a change made in the web admin, could not use the new configuration, and then could not put the old file back, so the file may hold a configuration that Skywave does not accept.
The config field names the file, and error says why it could not be put back.
Skywave goes on with the configuration it had, but may not start again with the file as it is.

Run skywave check on the file, correct what it reports, and reload.

## SW-WEB-PAGE-FAILED

Level: error.

A page of the web admin could not be built, so the request was answered with status 500 and a short sentence instead.
The page field names the page, path the request's path, and error says what failed.
This means a fault in Skywave rather than in its configuration; report it with the log line.
If the message is about a QR code, the Authenticator app page was shown without it: type the key it shows into the app instead.

## SW-WEB-SESSION-FAILED

Level: error.

A sign-in to the web admin had the right credentials, but no session could be opened, so the sign-in failed with status 500.
The remote field names the client's address and error says what failed.
This should not happen: when the system's random source fails, Skywave exits with the message "crypto/rand: failed to read random data" instead.
Report the line as a bug.

## SW-WEB-TOTP-SECRET-FAILED

Level: error.

The Authenticator app page could not show a new TOTP secret, so it was answered with status 500.
The user's session ended while the page was being made, and the error field is `<nil>`.
The remote field names the client's address.

Sign in again and open the page again.

## SW-WEB-TOTP-FAILED

Level: warning.

A code given to the web admin, on the code page after a password, on a form of the Authenticator app page or while adding a key, was neither the code the user's authenticator app shows now nor an unused recovery code, so it was refused.
The user and remote fields name the account and the client's address, and the message says when the code was given.
A code that was right a minute ago is refused as well, as is one already used to sign in, so a user who types slowly may see this once.
Check that the clock of the device that runs the app and the server's clock are right: codes are accepted only within 30 seconds of their time.
Many of these from one address, or for one account, are someone trying codes; they count toward [SW-AUTH-BACKOFF](#sw-auth-backoff) and [SW-WEB-TOTP-LOCKED](#sw-web-totp-locked).

## SW-WEB-TOTP-LOCKED

Level: warning.

Five wrong codes or keys in a row were given for one account of the web admin, so codes and keys for it are refused for the time in the for field: 15 minutes the first time, twice as long each further time, up to 24 hours, until a right code or key, or until 24 hours pass with no wrong code and no lock.
Only someone who knows the account's password can reach the code page, so if the user did not make these mistakes, the password is known to someone else: change it, with a new admin.password_hash or source_password_hash and a reload.
A passkey of the account with a valid signature that is still refused, as when its counter went backwards, counts too, and needs no password; if that is the cause, the passkey's owner can still sign in once the lock ends.
A passkey answer with a wrong signature or from another origin does not count toward the lock, only toward the backoff per address.
The lock is kept in memory, so restarting Skywave lifts it.

## SW-WEB-KEY-FAILED

Level: warning.

A security key or passkey given to the web admin was not accepted: when signing in, as the second step or as a passkey, or when it was being added.
The error field says why, such as an answer from another origin, a signature that does not match the key, a passkey that did not check its owner, a key registered as a second step used as a passkey, a signature counter that went backwards, or an attestation of another format than none when a key was being added; the user and remote fields name the account, when the key named one, and the client's address.
A passkey that no account has was removed from Skywave, or adding it was never finished, but the device or password manager still offers it, possibly beside one of the same name that works: use the other one, and delete this one from the device.
An origin that does not match usually means server.public_url is not the address the browser opened the web admin at: set it to that address, including https and any port, and reload.
A counter that went backwards means the key may have been copied: remove it on the Security keys page, and add it again only if you are sure it was not.
Keys that are not accepted when signing in count toward [SW-AUTH-BACKOFF](#sw-auth-backoff) and [SW-WEB-TOTP-LOCKED](#sw-web-totp-locked).

## SW-WEB-KEYS-KEPT

Level: warning.

A reload changed the password of the administrator, or of the source user the mount field names, and that account has security keys or passkeys in the web admin, which the new password does not remove.
A passkey signs in without any password, so someone who knew the old password and added one can still sign in.
The passkeys and security_keys fields give the number of each; security keys only follow the password, so they are of no use without the new one.

If the password changed because someone else may have known it, or the account passes to someone else, remove the keys you do not know.
The administrator does so on the Security keys page of the web admin.
A source user's keys are removed all at once, by turning that user's second step off on the mount's page, or with skywave reset-two-step, as [Getting back in](web-admin.md#getting-back-in) describes.
Otherwise nothing needs doing: the line appears once, with the reload that changed the password.
A password changed while Skywave is stopped is not noticed.

## SW-WEB-KEYS-UNUSABLE

Level: warning.

Someone gave the right password on the web admin's sign-in page, but the account's only second step is a security key or passkey, and keys cannot be used, because server.public_url is not set, or is not an https address, or http on localhost, with a domain name.
Skywave does not take the password alone instead, so the user cannot sign in.
The user field names the account, with a mount field for a source user, and the remote field the client's address.

Set server.public_url back to the address the keys were added at, and reload.
If that address is gone for good, turn the account's second step off with skywave reset-two-step, as [Getting back in](web-admin.md#getting-back-in) describes.

## SW-WEB-KEY-START-FAILED

Level: error.

The web admin could not start adding a security key or passkey, or signing in with one, so the request was answered with status 500 before the browser asked for the key.
The error field says what failed: the WebAuthn library refused to begin, for example because the account's stored keys could not be used.
The remote and path fields name the client's address and the request.
Report the line as a bug.

## SW-STATE-FAILED

Level: error.

The web admin needed the state file, state.json in server.state_dir, to check or change a TOTP setup or a security key, but could not read or write it, so the request failed with status 500.
The error field says why: the file is not valid, can be read by other users than its owner, or the directory is not writable, for example.
Skywave reads the file again whenever another program replaces it, so an edit by hand or a command run as another user can cause this while Skywave runs.
The error can also say that the lock on .state.lock in the same directory could not be taken, or that another process held it for more than 10 seconds: a stuck skywave reset-two-step, or a lock file Skywave cannot open, such as one owned by another user.
Fix the file, or restore it from a backup, as the user Skywave runs as, for example with sudo -u skywave, so that it keeps mode 0600 and that owner.
Do not change it as root: the directory belongs to that user, who could have put a link to another file in its place, and root would then change that file.
skywave reset-two-step cannot repair the file, since it needs a valid one to change.

## SW-STATE-MISSING

Level: warning.

The state file, state.json in server.state_dir, held at least one TOTP setup or security key when Skywave last read or wrote it, and it is now gone.
Skywave takes a missing file as one without second steps, so until it is restored, the administrator and the source users whose second step it held sign in with their password alone.
The path field names the file.
It is logged once, when Skywave next reads the file, usually at the next sign-in or configuration reload.

If nobody removed it on purpose, restore it from a backup as the user Skywave runs as, for example with sudo -u skywave, so that it keeps mode 0600 and that owner, and find out what removed it: whoever can delete it can turn off every second step.
If it was removed on purpose, the users can set TOTP and keys up again.

## SW-LISTENER-LAGGED

Level: warning.

A listener had not yet received stream data that the mount no longer keeps, so Skywave disconnected it rather than skip part of the stream.
The mount, remote and user_agent fields name the mount and the listener.

Occasional lines are normal for listeners on poor connections.
Many of them, across many listeners, mean the server's own network link cannot carry the stream to every listener; check the server's outgoing bandwidth.
If listeners need to ride out longer slowdowns, raise the mount's buffer_size.

## SW-LISTENER-STALLED

Level: warning.

A write to a listener did not complete within server.listener_write_timeout, so Skywave disconnected it.
This means the listener stopped reading, for example because its player was paused without closing the connection, or its network went away without the connection being closed.

This is usually harmless.
If it affects listeners that are still playing, raise server.listener_write_timeout.

## SW-LISTENER-SETUP-FAILED

Level: error.

A listener's connection could not be taken over from the HTTP server to send it the stream, so it was closed.
The error field gives the reason.

This is a bug in Skywave.
Please report it with the log line.

## SW-LISTENER-ADDRESS-REFUSED

Level: warning.

A listener was refused with status 403 because its address is not in the listener_allow_from setting of the mount named in the mount field, or is in its listener_deny_from setting.
The remote field gives the listener's address.

If this listener should be able to play the mount, add its address or range to listener_allow_from, or remove it from listener_deny_from, and reload.
[Who may listen](mounts-and-fallback.md#who-may-listen) describes the lists.

## SW-HLS-CACHE-FAILED

Level: warning.

A segment of the mount in the mount field could not be kept on disk for its hls_rewind.
The error field gives the reason, such as a full disk, or that the disk is too slow to keep up.
The stream goes on and no listener is cut off, but the rewind playlist only reaches back to the segments kept after this one.
This is logged once, until segments are kept again, which Skywave also logs.

Free some space where server.cache_dir is, or lower hls_rewind and reload.
[Where the rewind is kept](hls.md#where-the-rewind-is-kept) says how much space a rewind takes.
With a slow disk, choose another server.cache_dir and restart Skywave, or set hls_rewind_storage to "memory" and reload.

## SW-HLS-CACHE-NOT-REMOVED

Level: warning.

When Skywave stopped, it could not remove all the HLS segments it kept in the directory skywave-hls in server.cache_dir.
The error field gives the reason.

Nothing needs doing: Skywave removes them when it next starts, if a mount still keeps its rewind on disk.
Otherwise, remove the directory skywave-hls by hand.

## SW-HLS-CACHE-READ-FAILED

Level: warning.

A listener went back to a segment of the mount in the mount field that is kept on disk, but its file could not be read, so the listener got status 404 and probably skipped it.
The segment field gives its number and the error field the reason.
This is logged at most once a minute for each mount.

Check the disk that holds server.cache_dir, and that no other program changes the files in it.

## SW-HLS-FILE-LIMIT

Level: warning.

A request for an HLS segment that hls_rewind keeps on disk got status 503, because too many such segments were being sent already, each of which takes a file descriptor.
The limit field names the limit: server.max_connections_per_address when the client in the remote field was already loading that many, or open-file limit when Skywave's connections and segment files together took all that its open-file limit leaves room for.
The files field gives the limit's value.
Each address is logged at most once a minute, and the open-file limit at most once a minute.

A player loads a few segments at once, so this is usually a limit doing its job.
If the address is that of a proxy, list it in server.trusted_proxies, so that its requests are not held to the limit of one address.
For the open-file limit, raise it as [File descriptor limits](installation.md#file-descriptor-limits) describes.

## SW-HLS-SESSION-STARTED

Level: info.

An HLS player made its first playlist request on the mount in the mount field, passed the mount's access rules and limits, and was given a session, counted as one listener until it ends, as [Sessions and access](hls.md#sessions-and-access) describes.
The listener field gives the listener's ID, which the listener lists and the kick command use.

Nothing needs doing.

## SW-LISTENER-AUTH-FAILED

Level: warning.

A listener was refused with status 401 because the user name or password it sent does not match an account in the listener_users_file of the mount named in the mount field, because its password could not be checked within 10 seconds, or because the file holds no accounts.
If the mount also has a listener_webhook_url, the webhook is asked next, and may still admit the listener.
The user field gives the user name it sent, and remote its address.
The password is never logged.

If the listener should be able to play the mount, check its user name and password, and that the users file holds the account with a hash of that password; reload after changing the file.
Many of these from one address are someone guessing passwords, which the backoff described in [Repeated failed logins](security.md#repeated-failed-logins) slows down, logged as [SW-AUTH-BACKOFF](#sw-auth-backoff).

## SW-LISTENER-URL-REFUSED

Level: warning.

A listener was refused with status 403 because the signed link it used for the mount named in the mount field has expired, or its signature is wrong, as the message says.
The remote field gives the listener's address.
A link signed for another mount, changed by hand, or made with another key than the mount's listener_url_key_file has a wrong signature.

Make a new link with skywave sign-url and the mount's key file, as [Who may listen](mounts-and-fallback.md#who-may-listen) describes.
After the key file changes, every older link is refused this way.

## SW-LISTENER-WEBHOOK-REFUSED

Level: info.

The listener_webhook_url of the mount named in the mount field answered without icecast-auth-user: 1, so the listener was refused with status 401.
The message field gives the answer's Icecast-Auth-Message, if any, and the remote, client and user fields describe the listener.

Usually this is the webhook doing its job.
Skywave looks only at the answer's headers, not at its status, and follows no redirect, so a wrong address or a webhook that answers with an error page is logged this way too.
If the listener should be admitted, look at the webhook service's own records for why it refused.

## SW-LISTENER-WEBHOOK-FAILED

Level: warning.

The listener_webhook_url of the mount named in the mount field could not be used.
Either it could not be asked about a new listener, which was then refused with status 503, because it could not be reached, did not answer in time, or the 32 webhook requests Skywave sends at once were all under way for 2 seconds, or the 4 it sends at once for one address, or the 8 for one IPv6 /48, were; or it could not be told that a listener left; or it gave an icecast-auth-timelimit that is not a positive number of seconds, which was ignored.
The message says which.
Where there is an error field, it gives the reason without the URL, and for a time limit that cannot be used, timelimit gives its value.

Check that the webhook service is running and reachable from Skywave, and answers within 5 seconds.
A timeout or a refused connection in the error field points at the service or the network between them.
An error saying that the webhook requests allowed at once were all under way means the webhook answers too slowly for the listeners arriving, or that many listener requests arrived at once, possibly from an attack.
A refusal because the listener's address already had 4 webhook requests under way, or its IPv6 /48 network 8, names that limit in the message: one client, or one network, is sending listener requests faster than the webhook answers them.

## SW-LISTENER-LIMIT

Level: warning.

A listener was refused with status 503 because a listener limit was reached.
The limit field names the limit: server.max_listeners for the whole server, server.max_listeners_per_address for the listener's address, or mount.max_listeners for the max_listeners setting of the mount named in the mount field.

If the server has the bandwidth and memory for more listeners, raise the limit named.
For server.max_listeners_per_address, many real listeners can share one address behind a large NAT, such as an office or a mobile network; raise it if they are refused.
Otherwise this is the limit doing its job.

## SW-CROSS-SITE-REFUSED

Level: warning.

A request was refused with status 403 because a browser sent it for a page of another site, and it could change something: its method is not GET, HEAD or OPTIONS, or it is /admin.cgi or one of the /admin/ actions that use GET.
Over plain HTTP, such an action is also refused when a browser loaded it as a page or an image, even from its own address bar; the origin field is then empty.
The origin field gives the site of the page, and sec_fetch_site what the browser said about it.
[Requests from other sites](security.md#requests-from-other-sites) explains why.

If the page is one of yours, such as a web panel on another domain that sends metadata, add its origin, for example "https://panel.example.com", to server.trusted_origins and reload.
To act on a mount from a browser over plain HTTP, use the web admin, whose actions use POST, or send the request with skywave ctl or a script instead.
Otherwise a page you visited tried to use your logged-in browser against Skywave; nothing was changed.

## SW-METRICS-PROXY-REFUSED

Level: warning.

A request for /metrics was refused with status 403 because it came through a proxy, as its X-Forwarded-For, Forwarded or X-Real-IP header shows, whose client Skywave cannot tell: the proxy, at the address in the remote field, is not in server.trusted_proxies, or it is but named no client in X-Forwarded-For.
Its address is the proxy's, shared by everyone the proxy serves, so it does not count as an address of server.metrics_from.

List the proxy in server.trusted_proxies and have it send X-Forwarded-For with the client's address, or let Prometheus reach Skywave without going through the proxy.
[server.metrics_from](configuration.md#servermetrics_from) describes the rule.

## SW-METRICS-REFUSED

Level: warning.

A request for /metrics was refused with status 403 because its address, in the remote field, is not in server.metrics_from.

If that address runs your Prometheus, add it to server.metrics_from and reload.
[Monitoring](monitoring.md#get-metrics) describes the metrics.

## SW-EVENT-DROPPED

Level: warning.

The event webhook numbered in the webhook field, counting the [[event_webhook]] tables in the file from 1, fell so far behind that its queue of 256 events was full, so its oldest events were dropped.
The dropped field gives how many.
Events are sent one at a time, so a webhook that answers slowly, or keeps failing and being retried, falls behind when events come quickly.

Look for [SW-EVENT-WEBHOOK-RETRYING](#sw-event-webhook-retrying) and [SW-EVENT-WEBHOOK-FAILED](#sw-event-webhook-failed) lines for the same webhook.
If there are none, make the service answer faster, or narrow the webhook's events key to the events it needs.

## SW-EVENT-WEBHOOK-FAILED

Level: warning.

An event could not be sent to the event webhook numbered in the webhook field, counting the [[event_webhook]] tables in the file from 1, so it was given up: every request for it failed until 10 minutes after it happened, or the service refused it with a status that trying again would not change.
The attempts field says how many requests were made.
The event and mount fields say which event, and the error field gives the reason without the URL: the status the service answered with, or why it could not be reached.

Check that the service is running and reachable from Skywave, answers within 5 seconds with a status from 200 to 299, and accepts the headers the webhook sends, such as its Authorization header.
A status of 301, 302, 307 or 308 means the URL redirects, which Skywave does not follow: use the URL it redirects to.
A status from 400 to 499 means the service does not accept the request, often because its address or its Authorization header is wrong.

## SW-EVENT-WEBHOOK-RETRYING

Level: warning.

The event webhook numbered in the webhook field, counting the [[event_webhook]] tables in the file from 1, failed three times in a row, so its events are late.
Skywave tries each event again until 10 minutes after it happened, and logs an information line when the webhook accepts events again.
The event and mount fields say which event is waiting, and the error field gives the reason without the URL.

Check that the service is running and reachable from Skywave.
If it was only restarting, there is nothing to do.
If it stays away for longer, events are given up, as [SW-EVENT-WEBHOOK-FAILED](#sw-event-webhook-failed) describes.

## SW-PROXY-REFUSED

Level: warning.

A connection reached an address whose [[server.listener]] table sets proxy_protocol, but came from an address that server.proxy_protocol_from does not list, so it was closed before anything was read.
The address field names the listener's address and remote the connection's.

If remote is your proxy, add its address to server.proxy_protocol_from and reload.
If it is not, something other than your proxy can reach that address; limit who can reach it with a firewall, or listen on an address only the proxy can reach.

## SW-TLS-HANDSHAKE-FAILED

Level: debug.

A client connected to a TLS address but its TLS handshake failed, or did not finish within server.read_header_timeout, so the connection was closed.
The address field names the listening address, remote the client, and error the reason, such as an unsupported TLS version, a certificate the client rejected, plain HTTP sent to the TLS address, or a timeout.
Each one is also counted in the skywave_tls_handshake_failures_total metric, described in [Monitoring](monitoring.md#get-metrics).

A server reachable from the internet sees these from scanners and broken clients all the time, which is why they are logged only at debug level.
When the counter climbs while real players fail to connect, set log.level to debug to see the errors: a certificate that does not name the host name players use, or one that has expired, is the usual cause.

## SW-PROXY-HEADER-INVALID

Level: warning.

A connection to an address whose [[server.listener]] table sets proxy_protocol did not start with a valid PROXY header within server.read_header_timeout, so it was closed.
The error field says what was wrong, for example that the connection did not start with a PROXY header at all, or that a field was malformed.

If the error says there was no header, the proxy is not sending one: turn on the PROXY protocol, version 1 or 2, for this backend in the proxy's settings, or remove proxy_protocol from the table.
If many connections are affected, a client may be reaching the address directly instead of through the proxy.

## SW-TLS-RELOAD-FAILED

Level: warning.

The files of a certificate named in a [[tls.certificate]] table changed, but the new files could not be loaded, so the certificate loaded before is still presented.
The certificate_file and key_file fields name the files, and error says what failed.
Skywave checks the files every minute and logs this once for each change; it loads them as soon as a later check finds them valid.

A renewal that writes the certificate and the key one after the other can cause this for a moment between the two writes; it is followed within a minute by a line saying the certificate was reloaded.
If it is not, check that both files exist, that Skywave's user can read them, and that the key belongs to the certificate.

## SW-TLS-CERTIFICATE-EXPIRING

Level: warning.

A certificate named in a [[tls.certificate]] table expires in less than 14 days, or in less than a sixth of its lifetime when that is shorter, as with a certificate valid for a few days.
Programs that renew certificates do so earlier than that, so the renewal has probably stopped working, or the renewed files are not copied to where Skywave reads them.
The certificate_file field names the file, names the host names it is for, and expires when it expires.
It is logged once when Skywave first notices, and again after a start or a reload.

Look at the log of the program that renews the certificate, such as certbot, and at its hook that copies the files, which [TLS certificates under systemd](installation.md#tls-certificates-under-systemd) describes.
Skywave loads the renewed files within a minute, without a reload.

## SW-TLS-CERTIFICATE-EXPIRED

Level: error.

A certificate named in a [[tls.certificate]] table has expired.
Skywave still presents it, but nearly all players and browsers refuse to connect to the host names in the names field.
The fields are those of [SW-TLS-CERTIFICATE-EXPIRING](#sw-tls-certificate-expiring), and so is what to do.

## SW-CONNECTION-LIMIT

Level: warning.

A connection was closed as soon as it was accepted, before anything but its PROXY header, where it has one, was read from it, because a connection limit was reached.
The limit field names the limit: server.max_connections_per_address when the address in the remote field already had that many connections open, or open-file limit when Skywave already held as many connections as its open-file limit leaves room for.
The connections field gives the limit's value.
Each address is logged at most once a minute, and the open-file limit at most once a minute, however many connections are refused.

For server.max_connections_per_address, many real clients can share one address behind a large NAT; raise the limit if they are refused.
If the address is that of a proxy, list it in server.trusted_proxies or server.proxy_protocol_from, whichever the proxy uses, so that its connections are not counted.
For the open-file limit, raise it as [File descriptor limits](installation.md#file-descriptor-limits) describes, or lower server.max_listeners.
Otherwise this is the limit doing its job.

## SW-FILE-LIMIT-LOW

Level: warning.

At startup or after a reload, the process's open-file limit was lower than server.max_listeners and Skywave's other connections need, so connections beyond the limit will be refused when the server is busy, as [SW-CONNECTION-LIMIT](#sw-connection-limit) describes.
The limit and needed fields give both numbers.
If the line has an error field instead, the limit could not be read at all.

Raise the open-file limit to at least the needed value, as [File descriptor limits](installation.md#file-descriptor-limits) describes, or lower server.max_listeners.
