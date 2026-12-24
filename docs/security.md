<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Securing a server

This page is for those who run a Skywave server: how it keeps passwords, how to set up HTTPS and proxies, and the limits that protect it.
To report a vulnerability in Skywave itself, see [Reporting a vulnerability](https://github.com/xogium/skywave/blob/main/.github/SECURITY.md).

## Password hashing

Skywave stores passwords only as argon2id hashes, never as plain text.
skywave config makes the hashes of a new configuration from the passwords typed into it, or from random ones, as [Creating a configuration](configuration.md#creating-a-configuration) describes.
The hash-password subcommand makes a hash: it reads the password from the first line of standard input and prints the hash on standard output.

skywave set-admin-password hashes the administrator's password and writes it into an existing configuration file, as [Setting the administrator's password](web-admin.md#setting-the-administrators-password) describes.

The hash is a single line in the PHC string format, for example:

```text
$argon2id$v=19$m=65536,t=3,p=4$<salt>$<hash>
```

Here m is the memory cost in KiB, t the number of passes and p the number of lanes.
By default skywave hash-password uses 64 MiB, 3 passes and 4 lanes, the second recommended setting of RFC 9106, with a new random salt every time, so hashing the same password twice gives two different strings that both verify it.

Every check of a password against a hash uses the costs written in that hash, 64 MiB of memory for a fraction of a second with the defaults.
Hashes made with different costs can be mixed in one configuration.

### Making a hash without showing the password

When standard input is a terminal, the password is visible as you type it, and the command asks for it a second time and prints nothing when the two differ.
To keep it off the screen and out of your shell history, read it into a variable without echo, then pass it on standard input.
In bash or zsh:

```sh
read -rs pw
printf '%s\n' "$pw" | skywave hash-password
unset pw
```

Never pass the password as a command-line argument: other users on the machine can see process arguments.
skywave hash-password refuses arguments for that reason.

The password may be at most 1024 bytes.
A trailing line ending, either a newline or a carriage return followed by a newline, is not part of the password.

### Choosing the costs

Three flags change the costs of a new hash:

- -memory sets the memory cost in MiB, from 1 to 1024.
  It must also be at least 8 KiB per lane.
- -time sets the number of passes, from 1 to 64.
- -threads sets the number of lanes, from 1 to 255.

skywave hash-password refuses values outside these bounds with a message naming the flag, and exits with status 2.
For example, with the password in pw as shown above, this makes a hash that costs 128 MiB and 4 passes:

```sh
printf '%s\n' "$pw" | skywave hash-password -memory 128 -time 4
```

Raising the costs is rarely worth it.
Every source connection and every metadata update checks the password against its hash, unless the same login succeeded in the last 15 minutes, and Skywave runs at most two checks against a hash at a time.
Higher costs make each check take longer and use more memory, so every connection takes longer to be accepted, and a flood of password guesses keeps both checks busy for longer, so real sources wait longer and are refused sooner once they have waited 10 seconds.
With -memory 1024, two checks at once need 2 GiB of memory.
When a check ends, Skywave collects its memory before the next login waiting starts its own check, which reuses that memory, and when the last check running ends, Skywave also returns the memory to the operating system.
So a check raises the memory Skywave uses only while it runs, and many logins at once, such as after a restart, take about as much memory as the checks that run at the same time.

The main protection is a long random source password, not a high cost.
A password of 20 or more random characters, such as one made by a password manager, cannot be guessed at any rate a network allows, whatever the costs.

## Source passwords

Every mount checks its source password against the argon2id hash in mount_defaults.source_password_hash, or in its own [[mount]] table if that sets one; the [configuration reference](configuration.md#mount_defaultssource_password_hash) describes the key.
Checking a password costs the memory and time written in its hash, 64 MiB with the defaults, so Skywave checks at most two passwords at a time, and a source that waits longer than 10 seconds for its turn is refused.
Every refusal is logged as [SW-SOURCE-AUTH-FAILED](troubleshooting.md#sw-source-auth-failed), without the password, except while the address is backed off.
Shoutcast sources, which send their password on a line of its own or, with Ultravox, in a login message instead of in an Authorization header, are checked the same way, against the mount their stream ID or address selects, and count toward the same backoff; [Shoutcast sources](sources.md#shoutcast-sources) describes their login.
Neither login protects the password on the network, Ultravox's cipher included, as [Passwords on the network](sources.md#passwords-on-the-network) explains, so skywave check names in a note the Shoutcast addresses that are not on loopback.

The same user name and password authorize metadata updates for the mount through /admin/metadata and POST /{mount}/metadata, which [Administration endpoints](admin.md) and [Metadata](metadata.md#post-mountmetadata) describe, as do the administrator's.
Refusals there are logged as [SW-METADATA-AUTH-FAILED](troubleshooting.md#sw-metadata-auth-failed), and are checked under the same limit of two at a time.

### Changing a source password

A reload that changes source_user or source_password_hash does not disconnect a source that is streaming, and that source can keep updating its mount's metadata with the user name and password it connected with, through /admin/metadata, /admin.cgi and POST /{mount}/metadata.
Skywave accepts them only:

- for the mount the source streams to;
- from the source's own address, or for IPv6 from its /64 network;
- until the source disconnects, however many reloads change them meanwhile.

They allow nothing else: every other request, and every new source connection, needs the new password.
So after a change, give each source its new password and restart it when it suits: one that loses its connection first is refused until it has the new password, and its attempts count as failed logins, which back off every source at the same address, as [Repeated failed logins](#repeated-failed-logins) describes.

When a password has leaked, also disconnect the mount's source after the reload, with [POST /api/v1/kill-source](admin.md#post-apiv1kill-source) or from the web admin, so that the old password stops working at once.
Whoever knew the password may also have added a passkey to the web admin, which signs in without any password and keeps working after the change, when the account had no second step.
So look at the mount's source user too, and turn their second step off on the mount's page in the web admin unless every key is known, as [Getting back in](web-admin.md#getting-back-in) describes; that removes the keys and ends that user's sessions.
After a leak of the administrator's password, sign in once Skywave has reloaded the new one, and remove every key you do not know on the Security keys page.
The reload that changes the password of an account with keys logs [SW-WEB-KEYS-KEPT](troubleshooting.md#sw-web-keys-kept), which gives their number.
Behind a proxy that does not pass the client's address on, every client has the proxy's address, so there the old password updates the metadata from anywhere until the source disconnects.

SRT sources are not covered, since they connect with a passphrase: their metadata updates need the mount's present source password.

## SRT sources

SRT sources do not give the mount's source user name and password.
A mount takes them only when its [[mount]] table sets srt_passphrase_file, and an SRT source is let in only when it encrypts its stream with that passphrase; one that does not encrypt is refused.
SRT derives the stream's key from the passphrase, so Skywave needs the passphrase itself, not a hash of it: the file holds it in plain text, and should be readable only by root and the user Skywave runs as.
Use a long random passphrase, of 20 characters or more and up to SRT's limit of 79 bytes, made only for this mount.
skywave check says in a note which mounts have a shorter one.

The passphrase never crosses the network, and the audio is encrypted with AES, so with a long random passphrase SRT hides both from anyone watching the network.
Checking a passphrase is cheap, but a wrong one still counts toward the backoff described under "Repeated failed logins", shared with every other login, and a backed-off address is refused without checking its passphrase.
Skywave answers an SRT connection request only after the caller has proved that it receives packets at the address it claims, as SRT's handshake requires, so a forged source address cannot back off someone else.

On Windows, let only the addresses of your sources reach the SRT port where you can: one UDP packet larger than SRT allows, which needs no passphrase, disconnects the sources of that address, as [SW-SRT-LISTEN-FAILED](troubleshooting.md#sw-srt-listen-failed) explains.
Mounts created on the fly never take SRT sources.
Every refusal is logged, except while the address is backed off, and the passphrase never is.

### What SRT's encryption does not do

SRT's encryption is weaker than TLS in three ways, which come from the protocol and the cipher mode Skywave's SRT library uses, not from a setting:

- A short or common passphrase can be guessed.
  Whoever records the start of a connection can try passphrases against the recording on their own computers, where no backoff slows them down, and SRT's derivation of a key from a passphrase, PBKDF2 with 2048 rounds of SHA-1, is quick to compute.
  Only the length and randomness of the passphrase protect against this.
- Changes to the audio are not detected.
  The audio is encrypted with AES in counter mode, without a code that proves who sent it, so whoever can change packets on their way can alter the audio without knowing the passphrase.
- Recordings do not stay secret once the passphrase leaks.
  Whoever has the passphrase can decrypt every connection made with it that they recorded, however long ago.

When these matter, use an HTTP source on [an address with TLS](#tls), or carry SRT through an encrypted tunnel such as WireGuard, which keeps SRT's recovery of lost packets.

## Listener passwords

A mount whose listener_users_file is set lets listeners play it only after they log in with one of the accounts in that file, as [Who may listen](mounts-and-fallback.md#who-may-listen) describes.
Each account's password is stored as an argon2id hash made with skywave hash-password, and is checked under the same limit of two checks at a time, the same backoff and the same remembered logins as source passwords, described below.
A wrong user name costs a check with the costs most of the file's hashes have, the highest among equally common ones, so the time a refusal takes does not reveal which names exist.
That holds fully only when every hash in the file has the same costs: someone timing refusals can tell a name whose hash has other costs from an unknown one, so make all of a file's hashes with the same costs.
Refusals for wrong credentials are logged as [SW-LISTENER-AUTH-FAILED](troubleshooting.md#sw-listener-auth-failed), with the user name the listener gave and without the password.
A request without credentials is answered with a request for them and not logged, because players send their first request that way.

With the default costs, each check takes 64 MiB of memory for a moment, and only two run at a time, so a mount whose listeners all log in at once, such as after a restart, admits them only as fast as two such checks at a time allow, and a listener that waits longer than 10 seconds for its turn is refused.
Once a login is remembered, the same listener reconnecting costs no check.
If that is too slow, make the hashes in the users file with lower costs, as described above.

Players send listener passwords in plain text in a Basic Authorization header, so serve such mounts on a TLS address when the listeners are not on a network you trust.

A mount's listener_webhook_url receives the user name and password each listener sends, as [Who may listen](mounts-and-fallback.md#who-may-listen) describes, so use an https URL for a webhook that is not on the same machine or a network you trust.
Skywave never logs the webhook's URL, which may carry a token, or the passwords it sends.
So that listener requests cannot become a flood of webhook requests or a way to guess passwords at the webhook's backend, Skywave sends at most 32 webhook requests at once, at most 4 of them for listeners from one address or IPv6 /64, and credentials the webhook refuses count toward the backoff described below.

An HLS player goes through these rules once, with its first playlist request, and then proves who it is with the session in its playlist's URL, as [Sessions and access](hls.md#sessions-and-access) describes.
On a mount whose listeners must log in, bring a signed link or pass the webhook, anyone who learns a live session's URL can play the mount until the session ends, as anyone who learns a signed link can until it expires.
The session is 128 random bits that Skywave chose, and it is not logged.
On such a mount, Skywave never keeps a session ID that a player chose itself or that was issued for another mount, as [Sessions and access](hls.md#sessions-and-access) describes.

On a mount without such rules, segment URLs carry no session, and shared caches may keep the segments, since anyone may play the mount.
When the mount has listener_allow_from or listener_deny_from, Skywave tells caches to keep nothing for other listeners, since a cache would not check their addresses.

## The administrator's password

The administrator's password, set with admin.password_hash in the [admin] table, authorizes every endpoint of the JSON API and every Icecast-compatible endpoint under /admin/, and signs in to the whole web admin, while a mount's source password authorizes only the endpoints about that mount and signs in to that mount's pages of the web admin; [Credentials](admin.md#credentials) lists which is which.
It is checked under the same limit of two checks at a time, the same backoff and the same remembered logins as source passwords, described below.
Refusals are logged as [SW-ADMIN-AUTH-FAILED](troubleshooting.md#sw-admin-auth-failed).
Without admin.password_hash, no administrator exists and endpoints that need one refuse every request.

Clients send this password in plain text in a Basic Authorization header, like sources do, so reach the JSON API and the /admin/ endpoints only over TLS, either on [an address of Skywave with TLS](configuration.md#serverlistenertls) or through a TLS-terminating proxy, or over a network you trust.
The web admin's sign-in form sends it in plain text too, and its session cookie then stands in for it until the session ends, so use the web admin over TLS: on a TLS listener the cookie is marked to be sent over TLS only.
Behind a TLS-terminating proxy, Skywave sees a plain connection, so it marks the cookie so only when server.public_url is an https address: set it.

/health, /status-json.xsl, /metrics, each mount's /{mount}/metadata, /{mount}/metadata-history and /{mount}/song-log, and its cover art under /art/{mount}/ need no credentials, but /metrics answers only the addresses in server.metrics_from, by default the same machine.

What each of these tells:

- The metrics tell who reads them the paths of every mount, their listener counts and their sources' timing, but no addresses, user agents or titles.
- /status-json.xsl tells anyone who asks the paths of the mounts that are playing or have listeners, their listener counts, stream types, start times and titles, and Skywave's start time, as Icecast's public status does, but leaves out the mounts that have no public page, such as those with public_page = false or whose listeners must sign in, and, for a client, the mounts whose listener address lists refuse it.
- /{mount}/metadata, including its stream of changes, /{mount}/metadata-history, /{mount}/song-log and the cover art under /art/{mount}/ tell anyone whose address the mount's listener_allow_from and listener_deny_from allow the mount's metadata, its latest changes and the images they name.
  They do so even on a mount whose listeners must log in, bring a signed link or pass the authentication webhook.
  They answer 404 for a path that is not a mount, so they also tell whether a mount exists.
  A mount's public page lists the songs of its song log as well.
  Setting public_songs to false takes the list off the page only; setting song_log to 0s also ends /{mount}/song-log.

Each open metadata event stream holds a connection, and server.max_listeners limits how many are open at once; [Metadata](metadata.md) describes them.

### Changing the configuration in the web admin

With admin.edit_config set to true, which it is not by default, the administrator can change most of the configuration file in the web admin.
Each change asks for the administrator's password again, so that a browser left signed in is not enough.
The setting itself, the administrator's name and password, admin.require_two_step, server.state_dir and server.allow_private_destinations can be changed only in the file.

It gives whoever has the administrator's password more than the other actions do:

- They can name files for Skywave to read and addresses for it to connect to, such as a relay with a password file, so they can send the content of some files that Skywave can read to a server of their choice; with server.allow_private_destinations set to true in the file, they can also reach services that only this machine or its network can.
- They can change who may listen, which sources may stream and where Skywave sends its events.

It also needs the configuration file in a directory that the Skywave process can write to, so a fault in Skywave that let someone run code in it would let them change the configuration, the administrator's password included, for good.
They could also put links there in place of its files, so change files there only as the user Skywave runs as, never as root, as [Running as a systemd service](installation.md#running-as-a-systemd-service) describes.
Leave it off unless you use it, and use it only over TLS.

### Second steps in the web admin

Each user of the web admin may turn on TOTP, so that signing in asks for a code from an authenticator app after the password, and may add security keys, asked for after the password, and passkeys, which sign in alone; [Authenticator apps](web-admin.md#authenticator-apps) describes them, and admin.require_two_step makes one of them compulsory for the administrator.
They need server.state_dir, where TOTP secrets and keys are kept in state.json, written with mode 0600; anyone who can read that file can make codes, so keep it, and its backups, as private as the configuration.
Windows has no such mode; [server.state_dir](configuration.md#serverstate_dir) says what to do there.
The file holds only the public half of each key, but anyone who can write it can add a key of their own.

Keys are checked by the WebAuthn library github.com/go-webauthn/webauthn, for the host of server.public_url only, and only from pages at its origin or at an origin of that host listed in server.trusted_origins, so a page at another address cannot ask for them.
A passkey must check its owner with a fingerprint, a face or a PIN each time, and signs in only while the account's password would.
Adding or removing a key asks for the password again, and for a code when TOTP is on, or else for one of the keys, so that a password and a signed-in browser are not enough to replace the owner's keys.

These protect the web admin only.
The JSON API, skywave ctl and the Icecast-compatible endpoints under /admin/ still accept the administrator's password alone, and a mount's source password alone, since encoders and scripts cannot give a code.
Someone who learns a password can still use those endpoints, so the advice above about where to send passwords stays: reach them only over TLS or a network you trust, or keep their listeners away from other networks.

Wrong codes and keys that are not accepted count toward the backoff per address described below, and toward a lock per account that a right password does not lift.
Codes sent at the same moment, over many connections or with their bodies held back, count together toward that lock, so they get no more codes checked than sending them one by one.
Codes are compared in constant time, and a code is never accepted twice, so one seen over someone's shoulder or in a proxy's log cannot sign in again.

### Repeated failed logins

Because only two checks run at a time, anyone sending wrong passwords could keep both busy, so that a real source waits and is refused after 10 seconds.
To prevent that, Skywave backs off addresses that keep failing.

Addresses are grouped: an IPv4 address is a group of its own, and an IPv6 address belongs to the group of its /64 network, because one host usually controls a whole /64.
Each group may fail 3 times.
The 3rd wrong user name or password backs the group off for 2 seconds, and every further failure doubles the delay, up to 5 minutes.
An IPv6 address also counts in the group of its /48 network, which may fail 30 times across all its /64s before the whole /48 is backed off the same way, so that someone holding many /64 networks cannot get 3 free tries from each without end.
A success clears the failures of the address's own group when they were all against the credentials that just succeeded, such as the same mount's source password or the same listener account, but not those of its /48, which other addresses may have made.
Failures against other credentials stay, so that someone who holds one valid login, such as a listener account, cannot clear the count between guesses at the administrator's password.
For the same reason, a metadata update accepted with the password a source connected with, after that password was [changed](#changing-a-source-password), clears nothing.

While a group is backed off, its requests are refused at once with status 429 Too Many Requests and a Retry-After header giving the seconds left, without checking the password, so they cost almost nothing.
This applies to the right password as well, since checking it would cost the work the backoff exists to save.
A request that was already waiting for a check when its group was backed off is refused the same way.

After the delay, the group may try again; a success clears its failures as described above, and 15 minutes without a failure clear them all.
A request without any credentials is refused as before but does not count as a failure.

The start of each backoff is logged once as [SW-AUTH-BACKOFF](troubleshooting.md#sw-auth-backoff), naming the group, the number of failures and the delay; the refusals during the delay are not logged.
Sources, SRT passphrases included, listeners, metadata updates and the JSON API share one record of failures, so failing on one also backs off the others.
Credentials that a mount's listener webhook refuses count as failures too, as [Who may listen](mounts-and-fallback.md#who-may-listen) describes.

Skywave remembers at most 4096 groups, about 350 KiB of memory.
When it has to remember a new one, it forgets the group whose last failure is the oldest.
These limits are fixed, not configuration keys.

The backoff has limits:

- It stops a single host, not a large network of them.
  An attacker with many IPv4 addresses, or many /48 networks, gets 3 checks from each address or 30 from each /48, and with more than 4096 groups can make Skywave forget groups before their delays end, so both checks can still be kept busy.
  A long random source password keeps such an attack from ever guessing it, even when it slows sources down.
- A real source that shares its address, /64 or /48 with an attacker, for example behind the same NAT or at the same hosting provider, is refused while the group is backed off.
- Skywave uses the address of the connection.
  Behind a proxy, every client has the proxy's address, so one attacker would back off every source, unless the proxy passes the client's address on with the PROXY protocol or an X-Forwarded-For header, as described below.

### Remembered logins

Icecast-compatible sources send a metadata update with their user name and password every time the song changes, and a source or a listener that reconnects sends them again.
So that each of these does not cost a full argon2id check, Skywave remembers a successful check for 15 minutes.

When a password passes, Skywave keeps an HMAC-SHA256 of the mount path, the user name and the password, with an empty path for the administrator and the mount path marked as a listener's for listener accounts, made with a random key it draws when it starts.
The key is never logged or written anywhere, and the password itself is not kept.
A later request for the same mount and user name is accepted without argon2id if the HMAC of what it sent equals the kept one; the comparison takes the same time whichever bytes differ.
A request that does not match is checked with argon2id as usual, so a wrong password costs a guesser as much as before.
A wrong password never creates an entry and never removes one.

An entry is used only while the mount's hash is the one the password was checked against, so changing a hash takes effect for the next request, except for the metadata of a source that stays connected, as [Changing a source password](#changing-a-source-password) describes; Skywave remembers the password such a source connected with in an entry of its own.
Each entry expires 15 minutes after the check that created it, however often it is used, so a station whose title changes every few minutes still pays a full check about four times an hour.
Skywave remembers at most 1024 entries, one for each mount and user name besides those of sources whose password has changed, shared by sources, listeners and the administrator, and when it has to remember a new one, forgets the one that expires soonest.
Restarting Skywave forgets them all.
These limits are fixed, not configuration keys.

A backed-off address is refused before its credentials are compared with remembered ones, so the backoff cannot be bypassed by guessing against them.

While an entry exists, someone able to read Skywave's memory gets the key and the HMAC.
Testing guesses against those takes one fast SHA-256 computation per guess, where the stored hash costs a full argon2id check, 64 MiB with the default costs, so a weak password would fall much faster.
Such a person could also read the password itself the next time a source sends it.
The 15-minute lifetime limits how long the faster target exists, and a long random password keeps even fast guessing from finding it.

A source with the password in mount_defaults.source_password_hash can stream to any valid path that has no [[mount]] table, which creates a mount there.
server.max_mounts limits how many such mounts exist at once, and setting it to 0 allows only the mounts listed in [[mount]] tables; [Mounts and listeners](mounts-and-fallback.md) describes this.

Sources send their password in plain text in a Basic Authorization header, which anyone watching the network can read unless the connection uses TLS, as described below.
See [Connecting sources](sources.md) for how to keep it from being read.

## Limits per address

server.max_listeners_per_address limits how many listeners, and apart from them how many metadata event streams, one address may have at once, 32 by default.
An HLS session holds a listener's place without holding a connection, so without this limit one client asking for playlists could fill server.max_listeners and turn every other listener away.
An IPv6 address counts together with the rest of its /64, as for the password backoff above.

server.max_connections_per_address limits how many connections one address may have open at once, 64 by default, whatever they are used for, so that one client cannot use up the file descriptors that every connection takes.
A connection over the limit is closed as soon as it is accepted, and [SW-CONNECTION-LIMIT](troubleshooting.md#sw-connection-limit) is logged at most once a minute for each address.
HLS segments that hls_rewind keeps on disk take a file descriptor each while they are sent, so one address may load at most as many of them at once, and they count toward the open-file limit described below.
The connections of the proxies listed in server.trusted_proxies and server.proxy_protocol_from are not counted, since each carries many clients.

Skywave also refuses connections beyond its open-file limit, less 64 file descriptors and one per listening address kept for its own files and sockets, so that running out of descriptors never stops it from opening its configuration or accepting a source later; [File descriptor limits](installation.md#file-descriptor-limits) describes the limit.

## Requests from other sites

A browser that has logged in to Skywave with Basic credentials sends them again with every request to it, including requests that a page of any other site makes it send: a form that posts to /api/v1/kill-source, or an image whose address is /admin/killsource.
Skywave refuses such requests with status 403 and logs [SW-CROSS-SITE-REFUSED](troubleshooting.md#sw-cross-site-refused) when they could change something: when their method is not GET, HEAD or OPTIONS, and for the actions that use GET, /admin.cgi, /admin/metadata, /admin/killclient, /admin/killsource and /admin/moveclients.
It knows a request comes from another site by the Sec-Fetch-Site header browsers send, or, from older browsers, by an Origin header that names another host than the request's own.

Browsers send Sec-Fetch-Site only to HTTPS addresses and to localhost, and a page or an image loaded over plain HTTP carries no Origin either.
Over plain HTTP, Skywave therefore also refuses the actions that use GET when the request looks like a browser loading a page or an image: when it carries an Upgrade-Insecure-Requests header, an Accept header that asks first for text/html or an image, or a Referer of another host than Skywave's own that is not in server.trusted_origins.
A script on a page of another site can still send a request without any of these marks, so over plain HTTP the protection is not complete: give the administrator's and sources' credentials to a browser only over HTTPS, and send these actions from encoders, scripts or skywave ctl.
Opening such an action in a browser's address bar over plain HTTP is refused too.

Requests from encoders, scripts and skywave ctl carry neither header and are not affected, and neither are pages that Skywave's own address serves.
To let a page of another site, such as a station's web panel, send metadata or act on mounts, list its origin in server.trusted_origins.

Every form of the web admin, from signing in to disconnecting a source, uses POST, so they are protected the same way, and its session cookie is never sent with requests that other sites start.

## The Server header

Every HTTP response carries the header Server: Skywave, except the bare status 200 that accepts a SOURCE request or a PUT without a declared length, so that clients and people reading a capture know which server answered.
The header gives no version, nor does /status-json.xsl; /metrics gives it to those who may read it.

## Without a proxy

Skywave can face listeners and sources on the internet directly, with no reverse proxy in front of it.
It serves TLS itself, as the TLS section below describes, and limits each request's headers by server.read_header_timeout and server.max_header_bytes, and the bodies of administration and metadata requests by server.request_body_timeout and their size.
A request that is refused before its body is read, for its credentials or its path, is answered at once and its connection closed, without waiting for the rest of the body.

The two ways a proxy can pass on a client's address, the PROXY protocol and the X-Forwarded-For header, described in the next two sections, are off by default.
Skywave reads a PROXY header only on the addresses of [[server.listener]] tables that set proxy_protocol, and only from the addresses in server.proxy_protocol_from; it reads X-Forwarded-For only from the addresses in server.trusted_proxies.
All three are empty or false unless set, so a Skywave without a proxy uses each connection's own address and ignores both headers, whatever a client sends.

A proxy is still useful when something else must share the same port, such as a website on port 443, or to terminate TLS for many services in one place.
Give it its own address, as the next section says, so that the addresses clients reach directly never expect a PROXY header.

## The PROXY protocol

A proxy that passes connections on to Skywave, such as a TCP or SNI proxy, can tell Skywave each client's address with the PROXY protocol, which HAProxy specifies: it sends one header, in version 1 or 2, before the client's own data.
Skywave reads it on the addresses of [[server.listener]] tables that set proxy_protocol, and then uses the client's address everywhere instead of the proxy's: in logs, listener lists, per-address limits and the password backoff above.
The [configuration reference](configuration.md) describes the keys.

A PROXY header can claim any address, so Skywave believes only the proxies listed in server.proxy_protocol_from.
A connection from any other address to a listener with proxy_protocol is closed before anything is read from it, and logged as [SW-PROXY-REFUSED](troubleshooting.md#sw-proxy-refused).
As the specification asks, Skywave never guesses whether a header is there: on such a listener, every connection must send one within server.read_header_timeout, or it is closed and logged as [SW-PROXY-HEADER-INVALID](troubleshooting.md#sw-proxy-header-invalid).
A version 1 line longer than 107 bytes or a version 2 header longer than 4096 bytes is refused.
A header that says the connection is the proxy's own, such as a version 2 LOCAL command or a version 1 UNKNOWN line, keeps the proxy's address.

Use a separate address for the proxy, such as a loopback or private address that only the proxy can reach, and keep server.listen for clients that connect directly.

### nginx passing connections on

Here nginx, on the same machine, holds port 443 and passes each connection on without reading it, so Skywave answers with its own certificate.
Sources can connect through it as well as listeners.
Listeners can use HTTP/2, which Apple's players need for low-latency HLS, but not HTTP/3, which does not run over TCP.

In skywave.toml:

```toml
[server]
listen = ["127.0.0.1:8000"]
public_url = "https://radio.example.com"
proxy_protocol_from = ["127.0.0.1"]

[mount_defaults]
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"

[[server.listener]]
address = "127.0.0.1:8443"
tls = true
http2 = true
proxy_protocol = true

[[tls.certificate]]
certificate_file = "/etc/skywave/fullchain.pem"
key_file = "/etc/skywave/key.pem"
```

In nginx.conf, outside the http block, with nginx's stream module:

```nginx
stream {
    server {
        listen 443;
        listen [::]:443;
        proxy_pass 127.0.0.1:8443;
        proxy_protocol on;
    }
}
```

## X-Forwarded-For

An HTTP reverse proxy usually adds the address of the client it is passing on to an X-Forwarded-For header, a comma-separated list to which each proxy on the way appends the address it received the request from.
Skywave reads that header only from the proxies listed in server.trusted_proxies, because anyone else could write any address into it.
The [configuration reference](configuration.md) describes the key.

For a request from a listed proxy, Skywave walks the addresses in the header from the last to the first, skipping those that are also listed, and takes the first address that is not listed as the client's.
Addresses that a client wrote into the header itself come before the ones the proxies appended, so they are never reached while a proxy's own entry is.

If an entry cannot be read as an address, Skywave stops there and uses the last listed address it passed.
If every address is listed, it uses the first one.

Skywave then uses the client's address instead of the proxy's: in logs, listener lists, server.max_listeners_per_address and the password backoff above.
The proxy's own connections are not counted against server.max_connections_per_address, since Skywave reads the header only after accepting them.
A proxy does not pass on the client's port, so the port is 0.

List only proxies that set or append to X-Forwarded-For on every request; a proxy that passes on a client's header unchanged lets that client choose its address.
Skywave does not read the Forwarded or X-Real-IP headers.

### nginx in front of listeners

Here nginx, on the same machine, answers HTTPS for radio.example.com with its own certificate and passes the requests on to Skywave, which listeners cannot reach directly.
nginx can serve other sites on the same port, each in a server block of its own.

In skywave.toml:

```toml
[server]
listen = ["127.0.0.1:8000"]
public_url = "https://radio.example.com"
trusted_proxies = ["127.0.0.1"]

[mount_defaults]
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"
```

In nginx.conf, inside the http block, with nginx 1.25.1 or later:

```nginx
server {
    listen 443 ssl;
    listen [::]:443 ssl;
    http2 on;
    server_name radio.example.com;
    ssl_certificate /etc/nginx/radio/fullchain.pem;
    ssl_certificate_key /etc/nginx/radio/key.pem;
    client_max_body_size 16m;

    location / {
        proxy_pass http://127.0.0.1:8000;
        proxy_http_version 1.1;
        proxy_set_header Host $http_host;
        proxy_set_header Connection "";
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_buffering off;
    }
}
```

What the settings are for:

- trusted_proxies and X-Forwarded-For give Skywave each listener's address.
  Without them, all listeners count as one address, and the 33rd is refused.
- Host tells Skywave the name in the browser's address bar.
  With another one, the web admin's forms are refused as requests from another site when an older browser sends them.
- public_url with https makes the web admin's session cookie one that browsers send only over HTTPS, although nginx reaches Skywave without TLS.
- proxy_buffering off passes the stream on as it comes.
  Otherwise nginx stores what a slow listener has not taken yet, so Skywave does not see that the listener falls behind.
- client_max_body_size leaves room for cover art, since nginx refuses bodies over 1 MiB by default.
- http2 lets Apple's players use low-latency HLS.

Each listener takes two of nginx's connections, one on each side, so set worker_connections in its events block to more than twice the number of listeners each worker should serve.

Let sources connect to Skywave itself, not through nginx's http block.
Most encoders, ffmpeg among them, send a stream without declaring a length, and nginx takes such a request to have no body: the encoder seems connected, Skywave receives nothing, and the source ends with [SW-SOURCE-TIMEOUT](troubleshooting.md#sw-source-timeout) after source_timeout.
Encoders on the same machine can use 127.0.0.1:8000.
For others, add a [[server.listener]] table with an address they can reach, with tls set if the encoder can use it, so that the password does not cross the network in the clear.

## Connections to private addresses

Relays and event webhooks connect to addresses that the configuration names, and that the administrator can change in the web admin with admin.edit_config.
Without a limit, such an address could reach services that listen only on this machine or on its network, such as a database, another program's administration interface, or a cloud provider's metadata service at 169.254.169.254, and a relay's answer could even be played to listeners.

So by default Skywave refuses to connect to loopback, private, link-local, unique local, multicast and unspecified addresses, IPv4 addresses written in IPv6 included, and logs [SW-DESTINATION-REFUSED](troubleshooting.md#sw-destination-refused).
It checks the address each connection is about to reach, after the host name was resolved, so neither a redirect from a public upstream nor a host name whose DNS answer changes between two lookups gets around it.
Event webhooks also ignore the proxy variables HTTPS_PROXY and HTTP_PROXY, since through a proxy only the proxy's address would be checked.

To relay from a server on your own network, or to send events to a service on this machine, set server.allow_private_destinations to true, as [the configuration reference](configuration.md#serverallow_private_destinations) describes.
It can be set only in the configuration file, not in the web admin, so that the administrator's password alone cannot open the way to this machine's network.
Listener webhooks, which listener_webhook_url names, are not checked: they usually run on the same machine.

## Never as root

Every skywave command refuses to run as root, whatever the configuration and whoever owns it, and logs [SW-ROOT-REFUSED](troubleshooting.md#sw-root-refused).
None of them needs root's rights, and root could be led by what another user controls to read or change any file: by a link that the user skywave put in /etc/skywave, which that user owns, or by a file the configuration names, which Skywave might read and send to a relay's host.
A fault in skywave serve, which clients reach over the network, would also give whoever found it the rights it runs with.

Run every command as the user skywave, with sudo -u skywave in front of it, and the server under the unit that [Running as a systemd service](installation.md#running-as-a-systemd-service) describes.
To listen on a port below 1024, give skywave serve only the CAP_NET_BIND_SERVICE capability, as that section also describes, or listen on a higher port behind a reverse proxy.
A file that only root may read is given to the command on standard input where it accepts one, as skywave import-icecast does with -, so that root only reads it, as [Converting icecast.xml](migrating.md#converting-icecastxml) shows.

## Restricting Skywave with Landlock

On Linux, skywave serve restricts itself with Landlock once it has read its configuration, so that a fault in Skywave that let someone run code in it would reach only what the configuration names.
Landlock is part of the kernel, and needs neither root nor anything outside Skywave.
From then on, Skywave may:

- read the configuration file's directory and the directory of every file the configuration names, under the name given and under the one its links lead to, all of /etc and the directories that its name resolution and certificate files lead to when they are links, such as /etc/resolv.conf to /run/systemd/resolve, the time zone database, the trusted certificates, its control group, and of its own entries in /proc only the memory use and the list of open files that its metrics read, not its environment;
- write, create, rename and remove files only in server.state_dir, in server.cache_dir when a mount keeps its rewind on disk, and, with admin.edit_config, in the directory that holds the name of the configuration file given with -config;
- connect to the socket that the NOTIFY_SOCKET environment variable names, through which it talks to systemd, and to no other Unix socket that has a name in the file system.

It may never run a program, make a symbolic link, make a hard link to a file of another directory, move a file from one directory to another, or send a signal to a process outside its Landlock domain.
A hard link within a directory it may write in stays possible, as Landlock allows.
Landlock judges the file that a name finally leads to, so a link in an allowed directory that leads elsewhere is refused too.
The network is not restricted: relays, webhooks and checks of security keys connect where the configuration says.

Skywave uses the highest version of Landlock that the kernel offers, and logs at start "Landlock restricts Skywave to the files and directories its configuration names.", with the version in the landlock_abi field.
Older versions restrict less: truncating a file needs version 3, from Linux 6.2, signals need version 6, from Linux 6.12, and Unix sockets that have a name need version 9; before those versions, Skywave may do these on any file or socket its user may.
Unix sockets in the abstract namespace, which have no name in the file system, are never restricted.
A kernel without Landlock, before Linux 5.13 or with Landlock turned off, runs Skywave unrestricted, and Skywave logs "The kernel offers no Landlock, so Skywave runs without it."
When a system call filter refuses Landlock, Skywave runs unrestricted too, and logs [SW-LANDLOCK-BLOCKED](troubleshooting.md#sw-landlock-blocked) instead.
Other systems have no Landlock, and Skywave runs there unrestricted without saying so.

A restriction can never be widened, so what Skywave may reach is fixed when it starts:

- Skywave makes server.state_dir when it starts, and server.cache_dir when a mount keeps its rewind on disk, since Landlock allows only directories that exist.
- A reload that names a file in a directory that was not allowed when Skywave started, or that turns admin.edit_config on, is rejected and logged as [SW-RELOAD-REJECTED](troubleshooting.md#sw-reload-rejected), with a problem that says to restart Skywave.
  A new file in a directory that was already allowed needs no restart.
- In the same way, a reload that first gives a mount a rewind on disk needs a restart when no mount kept its rewind on disk when Skywave started.
- The root directory is never allowed, so a file placed directly in it, such as -config /skywave.toml, cannot be used under Landlock: keep Skywave's files in a directory of their own.

skywave serve -no-landlock runs Skywave without Landlock, for a setup that needs a file outside what it allows.
It is a flag and not a setting of the configuration file, because the user Skywave runs as may change that file, and with admin.edit_config Skywave itself writes it: a fault in Skywave could otherwise turn Landlock off for its next start.
With admin.edit_config, Skywave may still change which directories its configuration names, and so what Landlock allows from its next start, though never the root directory, and only among what the user Skywave runs as may read and write anyway.
Under systemd, the flag goes in a drop-in made with sudo systemctl edit skywave, which belongs to root, under the Service section heading:

```ini
ExecStart=
ExecStart=/usr/bin/skywave serve -no-landlock -config /etc/skywave/skywave.toml
```

The path is that of the packages' binary; one [installed by hand](installation.md) is /usr/local/bin/skywave, as the ExecStart= line of its unit says.
The empty ExecStart= line removes the unit's own command before the new one replaces it.
Restart Skywave afterwards.
When the kernel offers Landlock but refuses Skywave's rules, Skywave does not start, and logs [SW-LANDLOCK-FAILED](troubleshooting.md#sw-landlock-failed).

The other commands restrict themselves too, once their flags are read, to what each one needs, and none may run a program:

- skywave check reads what skywave serve would, after reading the configuration file itself, and writes nothing; with -no-files, it reads only the configuration's directory.
- skywave set-admin-password reads the configuration's directory, and writes only in the directory that holds the name given with -config; it refuses a name that is a link to a file in another directory, on every system.
- skywave reset-two-step reads the configuration's directory, and writes only in server.state_dir.
- skywave config may read any file, since an answer can name one to check, and writes only in the directory of the file it makes.
- skywave import-icecast reads only the icecast.xml it is given, which may come from elsewhere, or no file when it is given - and reads standard input, and writes only in the directory of -output, or nowhere without it.
- skywave generate-key writes only in the directory of its -key-file.
- skywave sign-url reads only its -key-file, and skywave ctl only its -password-file.
- skywave hash-password and skywave version read no file of their own.

All of them may also read the system files that skywave serve may read.
So a link in /etc/skywave that leads to a file of the system cannot lead set-admin-password or the web admin to change it: the directory they may write in is /etc/skywave itself, and the file the link leads to is outside it.
They have no flag to turn Landlock off: their rules cover every file they open.
When the kernel refuses a command's rules, the command does nothing and says so.

## TLS

Skywave serves TLS on the addresses of [[server.listener]] tables that set tls, with certificates read from PEM files named in [[tls.certificate]] tables; it does not obtain certificates itself.
The [configuration reference](configuration.md) describes the keys.

Connections use TLS 1.2 or later, and HTTP/1.1 unless the table also turns HTTP/2 on.
Over TLS 1.3, Go's cipher suites are used, all of which authenticate and encrypt together (AEAD).
Over TLS 1.2, Skywave offers only the suites with ECDHE key exchange and AES-GCM or ChaCha20-Poly1305, leaving out the CBC suites that Go would otherwise also offer, which attacks such as Lucky Thirteen target.
Every current browser and player supports these; only clients from before about 2014, such as Android 4.3 or an unpatched Internet Explorer on Windows 7, cannot connect.

A client must complete its handshake within server.read_header_timeout, counted after its PROXY header when the address expects one.
A handshake that fails or takes longer closes the connection, is counted in the skywave_tls_handshake_failures_total metric, and is logged only at debug level, as [SW-TLS-HANDSHAKE-FAILED](troubleshooting.md#sw-tls-handshake-failed), since scanners and clients that do not trust the certificate cause many of them.

A table that also sets http2 offers HTTP/2 to clients that ask for it, at a higher memory cost per listener, which the [configuration reference](configuration.md) gives.
A table that sets http3 also accepts HTTP/3 over QUIC on the same UDP port, always with TLS 1.3, and without 0-RTT data, which an attacker could replay.
A QUIC handshake during which the client sends nothing for server.read_header_timeout is given up, and a failed one is neither counted nor logged.
Since the packet that starts one can carry a forged address, a new client must first show that it receives packets at its address, which costs it one round trip, while 64 handshakes or more are under way on the same listening address.
A client that has shown this counts against server.max_connections_per_address from then on, before its handshake is done.
At most 1024 handshakes are under way at once on one address; more are refused, and [SW-HTTP3-HANDSHAKE-LIMIT](troubleshooting.md#sw-http3-handshake-limit) is logged.
Browsers then use HTTP/1.1 or HTTP/2, whose connections are not affected.

Over TLS, the passwords that sources, metadata updates and the administrator send in Basic Authorization headers are encrypted on the way, so sources and administrators outside a trusted network should use a TLS address.
Many source clients can only send plain HTTP; give them a plain address on a network you trust, or a TLS-terminating proxy close to them.

Skywave checks the certificate files every minute and loads a renewed certificate without a restart or a reload.
It warns in the log when a certificate is about to expire, as [SW-TLS-CERTIFICATE-EXPIRING](troubleshooting.md#sw-tls-certificate-expiring), and the metric skywave_tls_certificate_expiry_time_seconds gives the date.
Each key file holds a private key, so keep it readable only by root and the user Skywave runs as; [TLS certificates under systemd](installation.md#tls-certificates-under-systemd) describes a certbot hook that copies the files to where the service can read them.
