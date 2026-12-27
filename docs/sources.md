<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Connecting sources

A source is the program that sends a stream to Skywave, such as ffmpeg or an audio encoder.
Each source streams to one mount, which is a path such as /live.
Skywave stores the stream as it arrives and never transcodes it.

Listeners play the stream from the same path; [Mounts and listeners](mounts-and-fallback.md) describes how.

## Setting up a mount

skywave config sets the source login of a new configuration, as [Creating a configuration](configuration.md#creating-a-configuration) describes.
To set it by hand, make a hash of the source password with skywave hash-password, as [Password hashing](security.md#password-hashing) describes, and put it in the [mount_defaults] table:

```toml
[mount_defaults]
source_user = "source"
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"
```

The hash in this example is of the password "change-me"; replace it with your own.
Nothing else is needed: a source with this user name and password can stream to any valid path, and Skywave creates the mount when the source connects and removes it when the source leaves, as [Mounts created on the fly](mounts-and-fallback.md#mounts-created-on-the-fly) describes.

To give a mount a user name, password hash or any other setting of its own, add a [[mount]] table for its path.
This configuration gives /live a larger buffer, and every other path the defaults:

```toml
[mount_defaults]
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"

[[mount]]
path = "/live"
buffer_size = 2097152
```

The [configuration reference](configuration.md) lists the settings, and [mount.toml](examples/mount.toml) is a complete configuration with one listed mount.

## How a source connects

A source sends an HTTP request to the mount's path, with the user name and password in a Basic Authorization header, and then sends the stream as the request body.
Skywave accepts two request methods.

### PUT

The source sends a PUT request.
The body may be sent in chunked transfer encoding, with a Content-Length, or with neither, in which case the stream lasts until the source closes the connection.
ffmpeg uses the last form.

If the request has an Expect: 100-continue header, Skywave answers 100 Continue before the source sends any data, and then status 200.
Otherwise status 200 is the only response.

A source that waits for status 200 before it sends its stream gets it as soon as it is accepted.
A source that starts to send without waiting gets it once Skywave has waited for more of the stream for about a second in all, which is soon after the start for a source that sends at real-time pace, or when the stream ends.
Until then, a source that sends a short stream at once can close its connection without reading the response, and Skywave still receives the whole stream; a response that reached the closed connection could make the source's system drop what it had yet to send.
A source that sends Expect: 100-continue along with chunked transfer encoding or a Content-Length, or over HTTP/2, gets status 200 after its first data instead.

### SOURCE

The source sends a request with the method SOURCE in place of PUT, which older Icecast sources use.
The stream follows the request head without a length and lasts until the source closes the connection.
Skywave answers with status 200 using the HTTP version of the request, at the same moment as it answers a PUT request.

### Over HTTP/2 and HTTP/3

On a TLS address that offers HTTP/2, a source that connects with HTTP/2 sends its stream as the request body, framed by HTTP/2, with either method; the stream lasts until the source ends the request or closes the connection.
Expect: 100-continue is answered as for PUT.
On an address with http3, a source that connects with HTTP/3 sends its stream with PUT as the request body in the same way, framed by HTTP/3.

### The stream's content type

The request's Content-Type header gives the stream's format, for example audio/mpeg or audio/ogg.
Without one, the stream is stored as application/octet-stream.
Listeners receive the same Content-Type, along with X-Content-Type-Options: nosniff and a Content-Security-Policy of default-src 'none'; media-src 'self'; form-action 'none'; base-uri 'none', so that a browser that opens a stream plays it but never runs anything in it, as [Listening to a mount](mounts-and-fallback.md#listening-to-a-mount) describes.

### Describing the station

A source can describe its station with request headers, which listeners then receive as the icy- headers that [Listening to a mount](mounts-and-fallback.md#listening-to-a-mount) lists:

- ice-name or icy-name, the station's name;
- ice-description or icy-description, a description of it;
- ice-genre or icy-genre, its genres;
- ice-url or icy-url, its website;
- ice-public, icy-pub or icy-public, 1, true or yes to ask to be listed in directories, and 0, false or no to ask not to be;
- ice-bitrate or icy-br, the bitrate in kbit/s;
- ice-audio-info, pairs separated by semicolons such as ice-samplerate=44100;ice-bitrate=128;ice-channels=2, with or without the ice- prefix, of which the bitrate, sample rate and channels are kept.

When a source sends both an ice- header and its icy- counterpart, the ice- one is used.
Text that is not valid UTF-8 is read as windows-1252, as titles are.
Text is cleaned like a title, with control characters turned into spaces, and cut to 512 bytes; a number that is not a whole number in range is ignored.
The mount's stream_name, stream_description, stream_genre, stream_url, stream_public and stream_bitrate settings, which the [configuration reference](configuration.md) describes, replace what the source declares, for example to correct an encoder that sends the wrong name.

Only an audio or video type, such as audio/mpeg or video/webm, application/ogg, application/x-ogg or application/octet-stream is accepted.
A source that declares any other type, such as text/html or image/svg+xml, or a value that is not a well-formed media type, is refused with status 415 and logged as [SW-SOURCE-TYPE-REFUSED](troubleshooting.md#sw-source-type-refused): what it sent would otherwise reach listeners' browsers as a page of the server's own origin.

## Formats

Skywave splits MPEG audio, including MP3, AAC and native FLAC streams into whole frames and Ogg streams into whole pages, and passes any other format through as it arrives, except from SRT sources, which must send a format it can split.
[Formats](formats.md) lists the content types for each and what splitting into frames changes.

## Streaming with ffmpeg

ffmpeg streams to Skywave through its icecast protocol, which uses PUT.
This sends a test tone to a mount at /live:

```sh
ffmpeg -re -f lavfi -i sine=frequency=440 -c:a libmp3lame -b:a 128k \
  -content_type audio/mpeg -f mp3 icecast://source:PASSWORD@localhost:8000/live
```

Replace PASSWORD with the source password.
Adding -legacy_icecast 1 before -f makes ffmpeg use SOURCE instead of PUT.
The -re option makes ffmpeg send at real-time pace; [Sending at real-time pace](#sending-at-real-time-pace) explains why that matters.

## Streaming with Liquidsoap

Liquidsoap streams to Skywave through its output.icecast.
This plays the audio file music.mp3 again and again to a mount at /live, in MP3:

```liquidsoap
output.icecast(%mp3, host="localhost", port=8000, password="PASSWORD", mount="/live",
  mksafe(single("music.mp3")))
```

Replace PASSWORD with the source password; Liquidsoap uses the user name source unless it is given another with user.
%mp3 chooses the format: %vorbis and %ogg(%opus), for example, send Ogg Vorbis and Ogg Opus.
Liquidsoap sends at real-time pace by itself, and sets the mount's title at each track.

## Shoutcast sources

Encoders that speak the Shoutcast source protocol, version 1, the text login of version 2, or Ultravox 2.1, the binary protocol of Shoutcast 2, stream to an address of their own, which takes only Shoutcast sources and no HTTP requests.
Add a [[server.listener]] table for it with shoutcast_mount set to the mount its sources stream to:

```toml
[server]
listen = ["0.0.0.0:8000"]

[[server.listener]]
address = "0.0.0.0:8001"
shoutcast_mount = "/live"

[mount_defaults]
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"
```

Shoutcast encoders add one to the port they are given and connect there, so set the encoder's server port to one less than the Shoutcast address's port: 8000 in this example, which is also the HTTP address listeners use.
The Shoutcast address is a plain address: it cannot set tls, but it can set proxy_protocol.
The password and the stream therefore cross the network unprotected, as [Passwords on the network](#passwords-on-the-network) explains.

### How a Shoutcast source logs in

The source first sends a line with its password.
Skywave checks it against the mount's source_password_hash, under the mount's source_user, with the same limits and backoff as other sources.
The line may also give the user name before the password, separated by a colon, as user:password; the part before the first colon counts as a user name only when it is the mount's source_user, so a password may contain colons.

The line may end with a stream ID, a colon, a number sign and a number from 1 to 65535, as in password:#2.
A source with a stream ID streams to the [[mount]] whose shoutcast_id is that number, and is checked against that mount's password.
A source without one, or with stream ID 1 when no mount has shoutcast_id 1, streams to the address's shoutcast_mount, which may be a listed mount or a path that sources create on the fly.

Skywave answers a right password with the line OK2, an icy-caps line and an empty line, and a wrong one with a line starting with "invalid password", then closes the connection.
The source then sends header lines, each a name, a colon and a value, ending with an empty line, and after them the stream.
Skywave uses these: content-type gives the stream's format, audio/mpeg when it is missing, unlike for HTTP sources; user-agent names the program; and the icy- and ice- lines describe the station as for HTTP sources, with icy-name, the station's name, also in the log line saying the source connected.
The login and the header lines must arrive within server.read_header_timeout.
The login may take at most 1024 bytes, and the header lines at most 100 lines and server.max_header_bytes in all.

Shoutcast encoders set their title with a GET request to /admin.cgi on the HTTP address, the port they were given, which [Administration endpoints](admin.md#get-admincgi) describes.

Once the stream has started, everything in the other sections of this page applies to a Shoutcast source as to any other: formats, pacing, the de-jitter buffer, takeovers and how the stream ends.
A refused source gets one line saying why, such as "stream in use", instead of an HTTP status, and the refusal is logged with the same ID as for an HTTP source.

### Ultravox 2.1 sources

Shoutcast 2 encoders that use the binary protocol, Ultravox 2.1 or 2.0, connect to the same Shoutcast address; Skywave tells them from a password line by their first two bytes.
Skywave follows Nullsoft's published description of the protocol.

The encoder asks for a cipher key, and Skywave answers with a random one for each connection.
The encoder then logs in with a stream ID, a user ID and a password, the last two enciphered with that key.
Since the key travels in clear on the same connection, the cipher only hides the password from a casual look: treat the password as sent in plain text.
The stream ID selects the mount as for the text login: the [[mount]] whose shoutcast_id it is, or the address's shoutcast_mount for stream ID 1 when no mount has shoutcast_id 1.
The password is checked as for the text login, including the user:password form; the user ID is not checked, since encoders fill it from a field of their own, and it appears in the log lines as the uid field.
A wrong password is answered with Deny, and an unknown stream ID with Stream ID Error, and both are logged as for the text login.

Skywave then answers the encoder's configuration: its content type, which is required and refused as for HTTP sources when listeners may not receive it, its bitrates, buffer and message sizes, and its name, genre, URL and public flag, which describe the station as the icy- headers of a text login do, the name also appearing in the log line saying the source connected.
Intro and backup files are refused.
When the encoder says it is ready, Skywave attaches it to its mount, or answers Stream In Use when the mount already has a source, has a relay_url, or cannot be created.
From then on the audio in its data messages is the stream, and everything else on this page applies; its log lines have the protocol field ultravox.

Metadata messages in the stream are skipped: the protocol's description gives no layout for its XML titles.
Encoders set their title through /admin.cgi, as for the text login.
The login and the configuration must arrive within server.read_header_timeout.

## SRT sources

SRT (Secure Reliable Transport) carries a stream over UDP, resends packets lost on the way, and encrypts the stream.
It suits sources on links that lose packets, such as mobile or long-distance connections.
Skywave takes SRT sources on the UDP addresses of [[server.srt]] tables, and only for [[mount]] tables that set srt_passphrase_file:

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

The file /etc/skywave/live.srt holds the passphrase, 10 to 79 bytes on one line; use a random one of 20 characters or more.
Listeners still connect to the HTTP address: an SRT address takes only sources.

### How an SRT source connects

The source connects in SRT's caller mode, Skywave being the listener.
It names the mount in its stream ID, either as the mount path alone, such as /live, or in the access control form that SRT recommends, #!::r=/live,m=publish.
In that form, r names the mount; m, the mode, may be left out or be publish, and t, the type, may be left out or be stream; u gives a user name, which appears in the log lines as the user field but is not checked; other keys are ignored.

The source must encrypt its stream with the passphrase in the mount's srt_passphrase_file, with any key length SRT offers: 16, 24 or 32 bytes.
The passphrase is what lets an SRT source in, in place of the mount's source user name and password.
A wrong passphrase counts toward the same backoff as wrong passwords, described under "When a source is refused".

Skywave refuses a source in the SRT handshake, with the rejection reason SRT defines for the problem, and logs why:

- a stream ID it cannot use, logged as [SW-SRT-STREAMID-INVALID](troubleshooting.md#sw-srt-streamid-invalid);
- a path that is not a [[mount]] table with an srt_passphrase_file, logged as [SW-SRT-MOUNT-REFUSED](troubleshooting.md#sw-srt-mount-refused): SRT sources do not create mounts on the fly;
- a stream that is not encrypted, logged as [SW-SRT-UNENCRYPTED](troubleshooting.md#sw-srt-unencrypted);
- a wrong passphrase, logged as [SW-SOURCE-AUTH-FAILED](troubleshooting.md#sw-source-auth-failed);
- packets announced as smaller than 76 bytes, logged as [SW-SRT-ACCEPT-FAILED](troubleshooting.md#sw-srt-accept-failed).

### What an SRT source sends

SRT sends no content type, so Skywave recognizes the format from the start of the stream: an Ogg stream by its first page, a native FLAC stream by its fLaC marker, and MP3 or AAC in ADTS framing by three frames in a row.
The stream must be one of these formats as it is, without a container around it such as MPEG-TS, which ffmpeg uses for srt:// unless told otherwise.
A stream Skywave does not recognize within its first 64 KiB is disconnected and logged as [SW-SRT-FORMAT-UNKNOWN](troubleshooting.md#sw-srt-format-unknown).
Once recognized, the source is attached to its mount as any other source, and everything else on this page applies: pacing, the de-jitter buffer, takeovers, source_timeout and how the stream ends.
A source refused at that point, for example because the mount already has one, is disconnected, and the refusal is logged with the same ID as for an HTTP source.
The log line saying that it connected has the protocol field srt and the stream_id field.

SRT holds each packet for the latency of the [[server.srt]] table, 120 milliseconds by default, or longer if the source asks for it, so that lost packets can be sent again before they are due.
A packet that still arrives too late is dropped by SRT; Skywave then finds the next whole frame or page and logs the gap as for any corrupt input.
A source may have up to 25600 packets waiting this way; one that has more is disconnected and logged as [SW-SRT-BUFFER-FULL](troubleshooting.md#sw-srt-buffer-full).

This sends a test tone in AAC to /live with ffmpeg built with SRT support:

```sh
ffmpeg -re -f lavfi -i sine=frequency=440 -c:a aac -b:a 128k \
  -f adts 'srt://example.com:9000?streamid=/live&passphrase=PASSPHRASE'
```

Replace PASSPHRASE with the passphrase, escaping any character that has a meaning in a URL.
ffmpeg -protocols lists srt when ffmpeg was built with SRT support.

## Relaying another server's stream

A mount can play a stream that another server serves, such as a mount of an Icecast, Shoutcast or Skywave server, instead of taking sources.
Set its relay_url to the stream's URL:

```toml
[mount_defaults]
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"

[[mount]]
path = "/relayed"
relay_url = "https://relay@stream.example.com/live"
relay_password_file = "relay-password"
```

Skywave connects when it starts, or when a reload adds the relay, and the relay is then the mount's source.
It sends an HTTP/1.0 GET request with the User-Agent Skywave and Icy-MetaData: 1, and accepts answers that start with ICY 200 OK, as Shoutcast servers send, as well as HTTP/1.0 and HTTP/1.1 ones, chunked or not.
It follows up to 5 redirects to other http or https URLs, on any host, since a load balancer or a content delivery network may send it elsewhere.
Unless server.allow_private_destinations is true, it connects neither to an address of this machine or of a private network, nor through a redirect or a host name that leads to one, and logs [SW-DESTINATION-REFUSED](troubleshooting.md#sw-destination-refused) instead; set it to relay from a server on your own network.
Even so, relay only from an upstream you trust, because it can make Skywave send that GET request to any public address.
With a user name in relay_url, Skywave sends it with the password from relay_password_file in a Basic Authorization header, only to the scheme, host and port of relay_url: a redirect anywhere else drops them.
An https URL is checked against the system's certificate authorities, with TLS 1.2 at least.

The upstream must answer with status 200 and a content type that listeners may receive, as for any source; an answer without a Content-Type is taken as audio/mpeg.
Connecting, the TLS handshake and the answer's head must together finish within 10 seconds, counted anew for each redirect.
The stream then goes through everything this page describes for a source, from frame splitting to pacing and the de-jitter buffer, and its log lines name it with the relay_url field, which leaves out the user name, the query and the fragment.
The relay_failed and relay_recovered events have that field too.
Servers send a new listener a burst of buffered audio at once, so the audio that arrives in the first 2 seconds does not count against the mount's unpaced_allowance, up to one minute of it; audio further ahead counts as any audio sent ahead does.

ICY metadata in the stream sets the mount's metadata: StreamTitle becomes the title, StreamUrl the artwork_url field when it is an http or https URL, and the fields of a json value, as Skywave and RSAS send it, the extended fields.
A StreamUrl that is a path, as a Skywave server without server.public_url sends for its stored art, is taken relative to the stream's URL.
A StreamTitle that is not valid UTF-8 is read as windows-1252, which older encoders send and which covers Latin-1, since ICY cannot say which character set it uses.
When it is UTF-8 that was only cut in the middle of its last character, that character is left out instead.
Skywave takes the blocks out of the audio and sends its own to its listeners, as [Metadata](metadata.md) describes.
The upstream's icy- and ice- response headers describe the station as a source's request headers do.

When the artwork URL is on the host of relay_url, or of the URL that answered after redirects, Skywave fetches the image and stores it as cover art of the mount, as [Cover art](metadata.md#cover-art) describes, so that listeners' players load it from Skywave rather than from the upstream.
The title waits for its image, for at most 10 seconds, so that both change together; a newer title that arrives meanwhile replaces the one waiting.
The image is fetched without credentials, and an image already stored from the same URL is used again without a new fetch.
Redirects of the image are followed only on those same hosts; a redirect to any other host is refused, without a request to it, and counts as an image that cannot be fetched.
An image whose address is that of this machine or of a private network is refused as the stream would be, unless server.allow_private_destinations is true, and logged as [SW-DESTINATION-REFUSED](troubleshooting.md#sw-destination-refused).
An image that cannot be fetched or stored, because the upstream refuses it or redirects it to another host, it is not a JPEG, PNG or WebP image, or it would pass the art limits, is logged as [SW-RELAY-ART-FAILED](troubleshooting.md#sw-relay-art-failed), and artwork_url then keeps the upstream's URL; that URL is not tried again during the same stream.
Artwork URLs on other hosts are kept as they are.

When the stream ends or the connection fails, Skywave connects again after 1 second, then waits twice as long after each further failure, up to 1 minute, each wait varied by up to a fifth so that several relays of one server do not retry together.
A stream that played for at least 1 minute starts the waits again from 1 second.
An attempt fails too when the server answers with a stream that ends, or falls silent for source_timeout, before any audio arrives.
Each failed attempt is logged as [SW-RELAY-CONNECT-FAILED](troubleshooting.md#sw-relay-connect-failed), the first 3 in a row and then at most once a minute.
After 30 seconds without a stream, Skywave logs [SW-RELAY-FAILED](troubleshooting.md#sw-relay-failed) and sends the relay_failed event, and sends relay_recovered once audio arrives again; [Event webhooks](monitoring.md#event-webhooks) describes the events.
While the relay has no stream, the mount's listeners wait for its reconnect_grace and then receive its fallback, as for any source.

Disconnecting the relay, with POST /api/v1/kill-source for example, makes it connect again after about a second, or later when its last streams were short.
A reload starts a relay that relay_url adds, stops one it removes, and restarts one whose relay_url or password changed; the mount's other settings apply as for any mount.

A mount with a relay_url takes no other sources: an HTTP source is answered with status 403 and a Shoutcast source with the line "mount relays another server and takes no sources", and both are logged as [SW-SOURCE-RELAY-MOUNT](troubleshooting.md#sw-source-relay-mount).
A source that was streaming to the mount when a reload gave it a relay_url is replaced by the relay.

## Sending at real-time pace

A source must send its audio about as fast as it plays.
For every stream it splits into frames, Skywave adds up the duration of the audio a source has sent and compares it with the time since its first audio arrived.
In Ogg, the duration comes from the pages' granule positions, and from the packets themselves where a page gives none, or one that does not rise, so a source cannot run ahead unmeasured by leaving them out.
A source may run up to the mount's unpaced_allowance ahead, 10 seconds by default, which covers an encoder that sends its buffer at once when it connects, and one catching up after a stall on its network.
A clock that runs a little fast does not count: Skywave leaves out a lead that grows by up to one part in a thousand of the time that passes, 3.6 seconds an hour, so a source at its own clock's pace is never slowed down or refused, however long it streams.
Skywave does not correct the drift itself, and warns of a large one with [SW-SOURCE-DRIFT](troubleshooting.md#sw-source-drift).

A source that goes further ahead, such as ffmpeg sending a file without -re, is handled according to the mount's unpaced_source setting.
With "throttle", the default, Skywave reads from it at real-time pace from then on, so the connection slows the sender down, and logs [SW-SOURCE-UNPACED](troubleshooting.md#sw-source-unpaced) once, with the source's speed compared with real time.
With "refuse", Skywave disconnects it and logs [SW-SOURCE-UNPACED](troubleshooting.md#sw-source-unpaced).

SRT gives a receiver no way to slow a sender down, so "throttle" cannot make an SRT source send more slowly.
Skywave still reads its audio at real-time pace, and holds what comes faster in memory, up to 2 MiB, which is about 50 seconds at 320 kbit/s or 2 minutes at 128 kbit/s.
An SRT source that gets further ahead than that is disconnected and logged as [SW-SRT-UNPACED](troubleshooting.md#sw-srt-unpaced): it must send at real-time pace itself, as an encoder of live audio does, and as ffmpeg does with -re.

Streams passed through without framing are not checked.
[Source clock drift](monitoring.md#source-clock-drift) describes how Skywave also measures the drift of a source's clock.

## How often a source is read

Encoders send most of their audio one frame at a time, around 40 times a second.
Skywave does not wake up for each frame: it reads what a source has sent every 100 milliseconds, and reads its Icecast sources at the same moments as each other, and its Shoutcast sources likewise.
This takes much less processor time, above all on a server with many sources and few listeners.
Listeners receive the audio up to 100 milliseconds later than they otherwise would.

A source that sends much faster than live audio, more than about 2.6 Mbit/s, such as one that catches up after a stall, is read without this wait until it slows down, and so is every source for the first tenth of a second.
Some sources are always read as their data arrives:

- on a mount with a dejitter_buffer, which needs to know when each frame arrived;
- on a mount whose source_timeout is shorter than 1 second;
- when they stream over HTTP/2, HTTP/3 or SRT, or are relays of another server's stream.

## Smoothing uneven arrivals

A source on a congested or wireless link may deliver its audio in bursts with gaps between them.
Listeners already have a few seconds of audio in their players, but a mount can also hold back some of the source's audio itself with its dejitter_buffer setting, off by default.

The mount then waits until it holds that much audio and releases it frame by frame at the pace of the audio, following the source's own clock, so its listeners and the mount's own timeline receive a steady flow, later by the buffer's depth.

When a gap is longer than the buffer holds, the buffer runs empty and Skywave logs [SW-SOURCE-UNDERRUN](troubleshooting.md#sw-source-underrun); listeners wait until it holds its depth again.
A source that ends its stream has what the buffer holds played out first; a source that is replaced or disconnected has it dropped.

Streams Skywave passes through without framing are not buffered.
The [configuration reference](configuration.md) describes the setting.

## Setting the title

A source sets its mount's title with a GET request to /admin/metadata using its own user name and password.
Liquidsoap does this when the track's metadata changes; ffmpeg does not.
[Administration endpoints](admin.md) describes the request and [Metadata](metadata.md) how the title reaches listeners.
A source can also send extended metadata, such as artist, album and an artwork URL, through /admin/metadata or POST /{mount}/metadata, and a source streaming Ogg can set the title and some of those fields with the comment header of a new link of its stream, as [Metadata](metadata.md#post-mountmetadata) describes.

## When a source is refused

A request without credentials, or with a wrong user name or password, is answered with status 401 and a WWW-Authenticate header, and logged as [SW-SOURCE-AUTH-FAILED](troubleshooting.md#sw-source-auth-failed).
The password is always checked, even when the user name is wrong, so the time a refusal takes does not reveal which part was wrong.

After 3 wrong user names or passwords from one address, or from one IPv6 /64 network, Skywave refuses that address for a while without checking its password: such requests get status 429 and a Retry-After header saying how many seconds to wait, even with the right password.
The delay starts at 2 seconds and doubles with each further failure, up to 5 minutes, and the start of each delay is logged as [SW-AUTH-BACKOFF](troubleshooting.md#sw-auth-backoff).
[Securing a server](security.md) describes this in full.

A mount takes one source at a time.
By default, a second source for a mount that already has one is answered with status 403 and logged as [SW-SOURCE-BUSY](troubleshooting.md#sw-source-busy), and the first source keeps streaming.
With the mount's on_source_conflict set to "replace", the second source takes over the mount instead; [When a second source connects](mounts-and-fallback.md#when-a-second-source-connects) describes both choices.

A source for a mount with a relay_url is answered with status 403 and logged as [SW-SOURCE-RELAY-MOUNT](troubleshooting.md#sw-source-relay-mount), since the relay is the mount's only source.

A source for a mount whose [[mount]] table a reload removed while another source was streaming to it, or while its own password was being checked, is answered with status 403, or a Shoutcast source with the line "mount was removed and takes no new source", and logged as [SW-SOURCE-MOUNT-REMOVED](troubleshooting.md#sw-source-mount-removed); [Reloading the configuration](configuration.md#reloading-the-configuration) describes such kept mounts.

A source for a path with no [[mount]] table creates a mount there, unless server.max_mounts mounts created this way already exist; then it is answered with status 503 and logged as [SW-MOUNT-LIMIT](troubleshooting.md#sw-mount-limit).
A source for a path that is not a valid mount path, or for an unlisted path while server.max_mounts is 0, is answered with status 404.

## When a stream ends

A stream ends when the source closes the connection or, for a PUT with a Content-Length, when the whole body has arrived; Skywave logs that the source ended its stream.
Skywave also ends it in these cases:

- The source sends nothing for longer than the mount's source_timeout, which is logged as [SW-SOURCE-TIMEOUT](troubleshooting.md#sw-source-timeout).
- The connection fails, for example because it is reset, which is logged as [SW-SOURCE-CONNECTION-LOST](troubleshooting.md#sw-source-connection-lost).
  ffmpeg using SOURCE resets the connection when it finishes, so its streams end this way even when every byte arrived.
- The source declares MPEG audio, AAC, Ogg or FLAC but sends no whole frames or pages of it, which is logged as [SW-SOURCE-NO-FRAMES](troubleshooting.md#sw-source-no-frames).
- The source sends an Ogg stream whose structure Skywave cannot follow, which is logged as [SW-SOURCE-STREAM-REFUSED](troubleshooting.md#sw-source-stream-refused); [Formats](formats.md) describes what it needs.
- The source sends audio more than the mount's unpaced_allowance ahead of real time while its unpaced_source is "refuse", which is logged as [SW-SOURCE-UNPACED](troubleshooting.md#sw-source-unpaced).
- An SRT source sends packets faster than their timestamps say they are to be played and fills its receive buffer, which is logged as [SW-SRT-BUFFER-FULL](troubleshooting.md#sw-srt-buffer-full).
- An SRT source sends audio faster than real time and gets further ahead than Skywave holds in memory, which is logged as [SW-SRT-UNPACED](troubleshooting.md#sw-srt-unpaced).
- An administrator, or the mount's source user, disconnects it.
- Another source takes over the mount, when its on_source_conflict setting is "replace".
- A reload removes the mount's relay_url, or changes its relay_url or password, which ends the relay's stream.
- Skywave shuts down.

Once the stream has ended, the mount is free for a new source.
Its listeners receive what is left in the mount's buffer, then the stream of the mount's fallback if it has one they can play, or else wait up to the mount's reconnect_grace for a source to continue the stream, and are disconnected if none does.
[Mounts and listeners](mounts-and-fallback.md) describes this.

## Passwords on the network

The Basic Authorization header carries the user name and password in plain text, encoded but not encrypted, so on a plain connection anyone who can watch the network between a source and Skywave can read the password.
Connect sources to an address that serves TLS, as the [configuration reference](configuration.md) describes, if they support it, and otherwise over a trusted network or through an encrypted tunnel.
Use a password that is not used anywhere else.
Shoutcast sources always send their password in plain text, since their protocol has no TLS; Ultravox enciphers it with a key sent in clear, which does not protect it either.
The stream itself is not encrypted with either login.
Take Shoutcast sources only over a trusted network or through an encrypted tunnel, and prefer an HTTP source on a TLS address when the encoder offers one.
SRT sources never send their passphrase, and encrypt their audio with it, which hides both from anyone watching the network as long as the passphrase is long and random; [What SRT's encryption does not do](security.md#what-srts-encryption-does-not-do) gives its limits.
