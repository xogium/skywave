<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Mounts and listeners

A mount is a path, such as /live, that one source streams to and any number of listeners play from.
[Connecting sources](sources.md) explains how a source connects, and the [configuration reference](configuration.md) lists every mount setting.

## Mounts created on the fly

A mount does not have to be listed in the configuration.
When a source connects to a path that has no [[mount]] table, Skywave creates a mount at that path with the settings in [mount_defaults], so a source can stream to /live, /asmr or any other valid path without any setup.
Skywave logs that the mount was created on the fly.
When that source disconnects and no source connects to the path again within the mount's reconnect_grace, the mount is removed and logged as removed, and its path answers listeners with status 404 until a source connects again.

server.max_mounts caps how many mounts created on the fly exist at once, 100 by default.
A source that would create one more is refused with status 503 and logged as [SW-MOUNT-LIMIT](troubleshooting.md#sw-mount-limit).
Setting server.max_mounts to 0 turns the feature off, so that sources can stream only to mounts listed in [[mount]] tables.

Anyone who has the password whose hash is in mount_defaults.source_password_hash can create mounts, up to server.max_mounts.
To give a path a different password or other settings, list it in a [[mount]] table.
A listed mount exists for as long as Skywave runs, even without a source: it keeps its path and settings, appears in the status and the mount lists, and plays its fallback or its fallback_file when it has one.
For listeners, a listed mount behaves like one created on the fly: while it has nothing to play, neither a source, a fallback with a stream nor a fallback_file, it answers them with status 404, and listeners already connected are disconnected once its reconnect_grace passes.
The only difference is that a listed mount is not removed and keeps its own settings, so a source that connects later streams to it under them.

## The mount's buffer

While a source is connected, the mount keeps the most recent part of its stream in memory, up to the mount's buffer_size in bytes.
The stream is stored once, however many listeners there are, and passed to them without transcoding or copying it for each listener.

When the source disconnects, listeners first receive what is left in the buffer for them.
For Ogg, Skywave then ends each logical stream the source left open with an end-of-stream page, which holds no audio; for Opus it holds an empty frame, without which Apple's player would not go on to the next stream.
A source that takes the mount over while another is connected can keep the listeners connected, as the next section describes.

## When a source disconnects

After its source disconnects, a mount keeps its listeners connected for its reconnect_grace, 3 seconds by default, so that a source that reconnects after a network failure can continue the same stream.
A mount with a fallback whose stream its listeners can play moves them to that stream at once, so that they hear no gap, as the section on fallbacks describes.
So does a mount with a fallback_file they can play, as the section on playing a file describes.
Otherwise, during that time listeners receive nothing, keep the title they had, and new listeners can still connect and wait.

If a source connects within that time, Skywave logs that it connected within the mount's reconnect_grace.
If its stream can continue the old one, under the same rules as a takeover, which the next section gives, listeners stay connected and receive the new stream from its first frame, and Skywave logs that they stayed connected.
If it cannot, listeners are disconnected, new listeners receive the new stream, and Skywave logs [SW-SOURCE-INCOMPATIBLE](troubleshooting.md#sw-source-incompatible) with what differs.

If no source connects within that time and the mount has a fallback or a fallback_file that can play, its listeners receive it, as the section on fallbacks describes.
Otherwise, the mount's stream ends: listeners are disconnected, after the mount's [postroll_file](rolls.md#post-rolls) if it has one, and the mount answers new listeners with status 404 until a source connects.
Skywave logs that no source connected within reconnect_grace.
With reconnect_grace set to 0, the stream ends as soon as the source disconnects, without that log line, or the fallback starts at once.

## When a second source connects

A mount has at most one source at a time.
What happens when another source connects with the right credentials while one is streaming depends on the mount's on_source_conflict setting.

With "reject", the default, the new source is refused with status 403 and logged as [SW-SOURCE-BUSY](troubleshooting.md#sw-source-busy), and the current source keeps streaming.

With "replace", the new source takes the mount over.
Skywave closes the current source's connection, and from then on only the new source's data reaches the mount.
What happens to the listeners depends on whether the new stream can continue the old one:

- For MPEG audio, it can when the frames of both streams have the same MPEG version, layer, sample rate and number of channels; the bitrate and the stereo mode may differ.
  For AAC in ADTS, it can when they have the same MPEG version, profile, sample rate and channel configuration.
  For any other format Skywave does not split into frames, it can when both sources declare the same Content-Type.
- For Ogg, the new stream becomes a new link of the chain, with header pages of its own, so the header fields that every link sets anew, such as Opus's pre-skip, need not match.
  What a player keeps from one link to the next must: the new link must carry logical streams of the same codecs, in the same order, with the same parameters.
  For Opus, these are the channel count and the channel mapping family, and with a family other than 0 also the number of streams, the number of coupled streams and the channel mapping table.
  For Ogg FLAC, they are the sample rate, the number of channels and the bits per sample.
  The new link's blocks may be larger than the old one's, which players built on ffmpeg, such as mpv, cannot follow: Skywave keeps every listener connected and logs [SW-FLAC-LARGER-BLOCKS](troubleshooting.md#sw-flac-larger-blocks), which says how to avoid it.
  For Vorbis and Speex, they are the sample rate and the number of channels.
- For native FLAC, listeners keep the first STREAMINFO they received, so both streams must have the same sample rate, number of channels and bits per sample, and the same blocking strategy, fixed or variable.
  The new stream's largest block size must be no larger than the old one's, and so must its largest frame size when both STREAMINFO blocks give one.
- When it can, listeners stay connected.
  They receive what is left of the old stream, then the new stream from its first frame, or for Ogg its first page that begins a packet.
  For Ogg, Skywave first ends each logical stream the old source left open with an end-of-stream page, then the new link starts with its own header pages, so a player sees an ordinary chained stream.
  The old source's pages that arrive after the takeover are dropped, but they are still counted, so the sequence number of the end-of-stream page that ends its stream can skip the numbers of those pages; Ogg players treat that as a gap in the stream and play on.
  For native FLAC, the new stream's marker and STREAMINFO are not sent to these listeners again, since they match the ones they already have.
  A listener who connects while the new stream plays receives its STREAMINFO with the old stream's largest sizes when those are larger, so that it can also play the old stream when that comes back.
  Skywave logs that the listeners stayed connected.
- When it cannot, listeners receive what is left of the old stream, including the end-of-stream pages for Ogg, and are then disconnected, because their players expect the old format.
  Skywave logs [SW-SOURCE-INCOMPATIBLE](troubleshooting.md#sw-source-incompatible), with a differences field that names each parameter that differs and its old and new values.

In both cases, new listeners receive the new stream, starting with its own header pages or STREAMINFO.
Until the old source's connection is closed, Skywave holds up to buffer_size bytes of the new source's data, so that the two streams do not mix; when more arrives first, the new stream starts without waiting.
The new stream starts without a title and has none until the new source sends one; listeners receive the old source's title until they reach the new stream's audio.
[Metadata](metadata.md) describes titles.

This lets a source that reconnects after a network failure take its mount back at once, even before Skywave has noticed that its old connection is gone.
It also lets anyone who has the source password take the mount from a source that is streaming.

## Fallbacks

A mount listed in a [[mount]] table can name another mount as its fallback with its fallback setting, for example:

```toml
[mount_defaults]
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"

[[mount]]
path = "/live"
fallback = "/autodj"
```

The hash in this example is of the password "change-me"; make your own with skywave hash-password.

While /live has no source, its listeners receive the stream of /autodj, and its titles, each with the audio it belongs to in /autodj's stream.

/autodj may be listed or created on the fly by its own source, and may have a fallback of its own.
A mount plays whatever its fallback plays, so with /live falling back to /autodj and /autodj falling back to /loop, /live plays /loop when neither /live nor /autodj has a source.
skywave check refuses fallbacks between listed mounts that form a cycle.

A mount plays its fallback from startup until its first source sends audio, and again as soon as its source disconnects, so that listeners hear the fallback right after the mount's own stream, without waiting for reconnect_grace to pass.
If the fallback has no stream the mount's listeners can play, they wait through reconnect_grace as on a mount without a fallback, and receive the fallback's stream if it gets one in that time.

When the fallback loses its own source while the mount plays it, and has nothing else to play, the listeners of both mounts wait through the fallback's reconnect_grace.
A mount with a fallback_file of its own plays that file meanwhile, as the section on playing a file describes.

A source takes over from the fallback with its first audio, not when it connects: until it has sent something a player can start at, the listeners go on hearing the fallback.
So a source that connects and stays silent, such as a relay whose server answers but sends nothing, or one whose audio waits in a de-jitter buffer, leaves no gap, and the mount shows both a source and the fallback meanwhile.
If the fallback stops while such a source is connected, the listeners wait for it, and are disconnected if it leaves without sending audio while there is still nothing else to play.

A source that connects within reconnect_grace takes over from the fallback as any returning source does, and Skywave logs that it connected within the mount's reconnect_grace.
A switch that a source undoes with its audio within reconnect_grace is a short interruption rather than a move to the fallback: Skywave does not log it as one and sends no fallback_started or fallback_ended event for it.
Once reconnect_grace passes with the listeners receiving the fallback's stream, Skywave logs that they receive it and sends fallback_started.
When a source then connects to the mount, Skywave logs that it connected while the mount played its fallback; its listeners move back to it once it sends audio, and Skywave then sends fallback_ended.

Both moves happen between two frames, without disconnecting listeners, when the two streams can continue each other, under the same rules as a takeover, which the previous section lists.
For Ogg, the stream listeners leave is ended with end-of-stream pages, and the one they move to starts as a new link of the chain with its own header pages.
If a logical stream of the fallback's link has the same serial number as one in the link listeners just left, Skywave gives it a new serial number in the mount's copy of its pages and logs that it did, so that a player never sees a link start with the serial number of the one that just ended; otherwise the fallback's pages are passed on unchanged.
For native FLAC, listeners do not receive a second STREAMINFO.
For MP3, the first frames of the fallback's stream can be silent, as [Formats](formats.md#mp3-streams-that-begin-partway) describes.
A listener of the mount does not hear the fallback's recent past: it receives the fallback's stream from the next point where a player can start, such as the next frame or Ogg page that begins a packet.

HLS players of the mount stay on its playlist through both moves, and through takeovers and reconnects within reconnect_grace.
The segment after each switch starts with EXT-X-DISCONTINUITY, as [How segments are made](hls.md#how-segments-are-made) describes, and so does the segment after the fallback mount's own source changes while the mount plays it.

The fallback's stream plays only if it can continue the stream the mount's own source played last.
If it cannot, for example because the fallback sends AAC while the mount's source sent MP3, or the same codec at another sample rate, the mount does not play it, and Skywave logs [SW-FALLBACK-REFUSED](troubleshooting.md#sw-fallback-refused).
Its listeners receive its fallback_file if it has one, or are disconnected once reconnect_grace has passed; the mount then has no stream until its fallback plays one that matches or a source connects.
A mount that has had no source since Skywave started plays its fallback in any format except the Ogg streams that Skywave never switches a mount to, which are listed below.
When the fallback itself has no stream, the mount's stream ends, and it starts again when the fallback has one, unless the mount has a fallback_file to play meanwhile, as the section on playing a file describes.

### What a fallback's stream must match

Skywave compares the two streams each time the mount is about to switch to its fallback, and again whenever the fallback's stream changes, using the parameters the previous section lists for each format.
That includes a source of the fallback that goes on with other parameters without reconnecting, as one that sends files of different kinds as they are may do.
A mount has no setting that gives its format, so skywave check cannot find a mismatch in advance: for a fallback mount, it shows up only when the mount switches.

- For MPEG audio, the MPEG version, the layer, the sample rate and the number of channels must match.
- For AAC in ADTS, the MPEG version, the profile, the sample rate and the channel configuration must match.
  ADTS headers do not say whether a stream uses spectral band replication or parametric stereo, as HE-AAC and HE-AAC v2 do: such a stream has the LC profile and half its output sample rate in its headers.
  Skywave cannot tell an HE-AAC stream from an AAC LC stream at that rate, so a fallback that differs from the mount's stream only in this way plays, and players may play it at the wrong speed or in mono.
  Configure both encoders with the same AAC profile.
- For Ogg, the fallback's stream must carry a single logical stream of Opus or FLAC, with the parameters a takeover requires.
  Header fields that each new link sets, such as Opus's pre-skip, need not match.
  Skywave does not switch a mount to an Ogg stream of Vorbis or Speex, or to one with more than one logical stream, such as a stream with an Ogg Skeleton track, even when the parameters match.
- For native FLAC, the rules of a takeover apply: the same sample rate, number of channels, bits per sample and blocking strategy, and block and frame sizes no larger than those of the stream listeners started with.
- For any other format, the Content-Type must be the same.

When the fallback's stream does not qualify, Skywave logs [SW-FALLBACK-REFUSED](troubleshooting.md#sw-fallback-refused) once for that stream.
For streams whose parameters differ, the differences field names each one with the value the listeners' players were set up for and the fallback's, for example "channels 1 instead of 2".
For a stream Skywave does not switch to, the reason field says why.

The fallback's stream is not copied for the mount, apart from Ogg pages whose serial number Skywave changes: both mounts' listeners receive the same data from memory.

### Playing a file while there is no source

A mount listed in a [[mount]] table can play an audio file of its own in a loop while it has no source, such as a message saying that the station will be back, with its fallback_file setting.
fallback_file_title gives the title listeners receive meanwhile.
For example:

```toml
[mount_defaults]
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"

[[mount]]
path = "/live"
fallback_file = "back-soon.mp3"
fallback_file_title = "We'll be right back"
```

A relative name such as this one is looked for in the directory of the configuration file.
The [configuration reference](configuration.md) describes the formats and limits of the file.

The mount turns to its file at the same moments as to a fallback mount: from startup until its first source sends audio, and as soon as its source disconnects.
Listeners move to the file and back between two frames, under the same rules, and stay connected.
The file starts from its beginning at each of these moments, so that a message is heard whole by the listeners who were there; a listener who connects while it plays joins where it is.
A source that comes back after a second therefore lets a second of the file be heard.

A mount may have both a fallback and a fallback_file.
It then plays the fallback mount's stream whenever there is one it can play, and the file only while there is none; when the fallback mount gets a stream, listeners move from the file to it between two frames.
The file also plays while the fallback mount only waits through its own reconnect_grace for a source, so that listeners hear no gap when both mounts lose their sources.
A mount that falls back to one playing its file plays that file too, as it plays whatever its fallback plays.

While a mount plays its file it is on air: it accepts listeners, and appears on the station index and in /status-json.xsl, even before its first source.

The file must match the stream the mount's source played last, by the rules the section on what a fallback's stream must match gives, since Skywave does not convert audio.
If it does not, the mount does not play it and Skywave logs [SW-FALLBACK-REFUSED](troubleshooting.md#sw-fallback-refused).
So that you need not wait for an interruption to learn of it, Skywave also compares the file with the stream of each source that connects, and logs [SW-FALLBACK-FILE-MISMATCH](troubleshooting.md#sw-fallback-file-mismatch) at once when they do not match.
What it cannot tell, as with a fallback mount, is whether an AAC stream is HE-AAC.

Between the end of the file and its next start, the encoder's padding can leave a short gap in MP3 and AAC, up to some tens of milliseconds.
It does not matter for a message, but is audible in music that should loop without a break; Opus and FLAC files have little or none.
For Ogg, each pass is a new link of the chain with its own serial number, as if a new track began.
Frames of a native FLAC file keep the frame numbers they have in the file, so the playing time that a player such as mpv shows jumps back at each start, while the audio plays on whole.

ffmpeg can make a matching file from any recording.
Set the sample rate with -ar and the number of channels with -ac to what the mount's source sends; the bitrate may differ from the source's.
The examples use 44100 Hz stereo, or 48000 Hz for Opus, which always plays at that rate.

For an MP3 stream:

```sh
ffmpeg -i message.wav -map 0:a -ar 44100 -ac 2 -c:a libmp3lame -b:a 128k back-soon.mp3
```

For an AAC stream:

```sh
ffmpeg -i message.wav -map 0:a -ar 44100 -ac 2 -c:a aac -b:a 128k -f adts back-soon.aac
```

For an Ogg Opus stream:

```sh
ffmpeg -i message.wav -map 0:a -ar 48000 -ac 2 -c:a libopus -b:a 128k back-soon.opus
```

For an Ogg FLAC stream of 16 bits per sample:

```sh
ffmpeg -i message.wav -map 0:a -ar 44100 -ac 2 -c:a flac -sample_fmt s16 -f ogg back-soon.oga
```

For a native FLAC stream of 16 bits per sample:

```sh
ffmpeg -i message.wav -map 0:a -ar 44100 -ac 2 -c:a flac -sample_fmt s16 back-soon.flac
```

A native FLAC file must also have blocks and frames no larger than the source's, so make it with the same encoder and settings as the source where you can.

## Listening to a mount

A listener plays a mount by requesting its URL with GET, for example:

```sh
curl -o recording.mp3 http://localhost:8000/live
```

or by opening the same URL in a media player.
If the mount has a source, Skywave answers with status 200 and the Content-Type the source declared.
The response has no length: the body is the stream, which continues until the listener disconnects or the stream ends.
If the mount has no source, the answer is status 404 with the text "This mount has no source."

### What the response head says

Besides the Content-Type, the response head describes the station with the headers that Icecast, Shoutcast and RSAS servers send, so that players can show them:

- icy-name, the station's name;
- icy-description, a description of it;
- icy-genre, its genres;
- icy-url, its website;
- icy-pub, 1 when the station asks to be listed in directories and 0 when it asks not to be;
- icy-br, the bitrate in kbit/s;
- icy-samplerate, the sample rate in Hz;
- icy-channels, the number of channels;
- ice-audio-info, the same channels, sample rate and bitrate in one value, such as channels=2;samplerate=44100;bitrate=128.

The name, description, genres, website, listing flag and bitrate are what the source declares, as [Connecting sources](sources.md) describes, unless the mount's stream_name, stream_description, stream_genre, stream_url, stream_public or stream_bitrate replaces them.
The sample rate and channels come from the stream's own frames or headers, which Skywave reads anyway, and from what the source declares only for formats it does not read.
Skywave never guesses a bitrate: without a declared or configured one, icy-br is left out, and ice-audio-info has no bitrate.
Any header whose value is unknown is left out.
While the mount plays its fallback, a listener that connects is told about the fallback's stream, which is what it receives, with the mount's own stream_ settings still replacing what they set.

The head also has Server: Skywave, as every response does; Accept-Ranges: none, since a live stream cannot be read from an offset; Cache-Control: max-age=0, no-cache, no-store with Pragma: no-cache and an Expires header equal to Date, so that no cache keeps it; X-Content-Type-Options: nosniff and a Content-Security-Policy of default-src 'none'; media-src 'self'; form-action 'none'; base-uri 'none', so that a browser that opens a stream plays it but never runs anything in it; and icy-metaint when the listener asks for ICY metadata, as [ICY metadata](metadata.md#icy-metadata) describes.
On a mount that keeps a song log, as it does by default, it has Skywave-Timeline and Skywave-Position, which tell a player where its audio starts so that it can go back to a song, as [Metadata](metadata.md#get-mountsong-log) describes.
It carries Access-Control-Allow-Origin: * and Access-Control-Expose-Headers naming the icy- headers, ice-audio-info, icy-metaint and the two Skywave- headers, so that players on web pages of other sites can play the stream with fetch or Web Audio and read those headers.
A browser first asks whether such a page may send Icy-MetaData, with an OPTIONS request for the mount, which Skywave answers with 204 and an Access-Control-Allow-Headers that names that header.
Browsers send no cookies or logins with such requests, so this gives other sites nothing a listener could not already get.
A HEAD request gets the same head without the stream, and without Skywave-Timeline and Skywave-Position, since it receives no audio.

A new listener first receives about the mount's burst_size in bytes of the most recent stream data at once, so that its player can fill its own buffer and start playing quickly, and then the stream as it arrives.
Frames or pages that arrive within 200 milliseconds of each other are sent to it together, since sending each on its own would take several times the processor time with many listeners; audio therefore reaches a listener up to that much later than it reached Skywave.
HLS does not wait for this.
The burst reaches back at least burst_size bytes, when the mount holds that much, to the nearest point where a player can start.

Where the burst starts depends on the format:

- For MPEG audio and AAC, the burst starts at the beginning of a frame, so a player can decode from the first byte.
- For Ogg, the listener first receives the stream's header pages, and the burst starts at a page that begins a new packet.
  Ogg pages are often around a second of audio, so the burst may be that much longer.
- For native FLAC, the listener first receives the fLaC marker and the STREAMINFO block, and the burst starts at a frame.
- For any other format, the burst starts at a boundary between two reads from the source, which need not be a frame boundary, so a player may have to skip a partial frame at the start.

[Formats](formats.md) describes the first three.


A player can also ask for the stream title inside the stream, as ICY metadata; [ICY metadata](metadata.md#icy-metadata) describes it.

MP3, AAC, Opus and FLAC mounts can also be played over HLS, from /{mount}/hls.m3u8, and with hls_rewind from /{mount}/hls-rewind.m3u8, which lets listeners go back; [HLS](hls.md) describes both.

## Moving listeners to another mount

An administrator can move every listener of a mount to another mount, with POST /api/v1/move-listeners, which [Administration endpoints](admin.md#post-apiv1move-listeners) describes.
The listeners stay connected and continue with the other mount's stream, between two frames or pages, as they do when a mount switches to its fallback.

A move needs both mounts to be playing a stream, and the destination's stream must qualify by the rules listed under "What a fallback's stream must match", compared with the stream the listeners are receiving.
Otherwise nobody is moved and the request is refused, saying why.
A listener who is behind and still receives an earlier stream of its mount, which the destination's cannot continue, is disconnected instead of switching.
Each moved listener belongs to the destination at once: it counts against the destination's max_listeners, and the API lists it there.
Listeners are moved in the order they connected until the destination reaches its max_listeners; the others stay where they are.
HLS listeners always stay, since their playlist names their mount.

A moved listener leaves whatever it had not yet received of its old mount's stream and starts at the destination's next frame or page, without a burst, so the switch costs at most a moment of silence.
If the destination's stream ends or makes way for one that does not qualify before a listener has switched, as while it is still being sent data, that listener is disconnected, and its log line says why.
What it receives at the switch depends on the format:

- For MPEG audio, AAC and formats Skywave passes through, nothing else: the destination's frames follow the old mount's.
- For native FLAC, no second fLaC marker and STREAMINFO: the player keeps the ones it started with, which the move requires to match.
- For MP3, silence in the place of the first frames, where they need data the listener never received, as [Formats](formats.md#mp3-streams-that-begin-partway) describes.
- For Ogg, a page that ends the logical stream the listener was receiving, made for the listener's own position in it, then the destination's header pages and its pages, so the player sees a new link of a chained stream.
  A move between Ogg streams whose newest pages use the same serial number is refused, because a player could not tell the two links apart; this is rare, since encoders choose serial numbers at random.

A listener that asked for ICY metadata keeps its icy_metaint interval and receives the destination's titles from then on.
Each moved listener is logged at info level with the mount it left and its destination.

## Who may listen

By default, anyone who can reach Skywave may play any mount.
A mount's listener_allow_from and listener_deny_from settings, which the [configuration reference](configuration.md) describes, restrict listeners by their address:

- when listener_allow_from names any address or range, only listeners from those may play the mount;
- listeners from an address in listener_deny_from may never play it, even when listener_allow_from names it too.

Behind a proxy, the address is the client's that the proxy passes on, as [Securing a server](security.md) describes.

A listener whose address is refused gets status 403 with the text "This address may not play this mount.", whether or not the mount has a source, and Skywave logs [SW-LISTENER-ADDRESS-REFUSED](troubleshooting.md#sw-listener-address-refused).

A mount whose listener_users_file is set also needs its listeners to log in, with a user name and password from that file, sent the way players send them for any password-protected stream: in the URL, as in http://alice:password@example.com:8000/live, or when the player asks for them.
A listener that sends no credentials gets status 401 with a request for them; one that sends wrong credentials gets status 401 too, and Skywave logs [SW-LISTENER-AUTH-FAILED](troubleshooting.md#sw-listener-auth-failed).
An address that fails too often is backed off for a while and gets status 429, as [Repeated failed logins](security.md#repeated-failed-logins) describes.
The address lists are checked first, so a refused address is never asked for a password.

A mount whose listener_url_key_file is set lets listeners in with a signed link instead: the mount's URL with two query parameters added, expires, the Unix time until which the link works, and sig, an HMAC-SHA256 of the mount's path and that time made with the key from the file.
The link is for one mount and cannot be changed to another mount or a later time without the key.
Make the key first, with skywave generate-key, which writes it to a new file that only the user who runs the command can read, and never replaces a file:

```sh
sudo -u skywave -- skywave generate-key -key-file /etc/skywave/url.key
```

The file then holds one line, SKYWAVE-KEY-V1- followed by 32 random bytes in URL-safe base64, and Skywave takes no other key.
V1 is the version of this form.
Whoever has one signed link can try keys against it on their own computers, as fast as those go and without Skywave noticing, so a key that someone made up could be found and used to sign links to every mount with that key; a random one cannot.
Skywave cannot tell a random key from one that was made to look like it, so do not write the line yourself.
Replacing the key ends every link made with the old one, once Skywave has reloaded.
A program that signs links itself uses the whole line as the key of the HMAC, SKYWAVE-KEY-V1- included and without the line break; what it signs is the mount's path, a line feed and the value of expires, and sig is the result in URL-safe base64 without padding.

Make a link with skywave sign-url, giving it the key file with -key-file, how long the link should work with -valid, 24 hours by default, and the mount's URL or path:

```sh
sudo -u skywave -- skywave sign-url -key-file /etc/skywave/url.key -valid 2h https://example.com/live
```

It prints the URL with expires and sig added, keeping any other query parameters, and never prints the key.
The sig value must reach Skywave exactly as sign-url printed it: another spelling of the same signature in base64 is refused like a wrong one.
The path signed is the path in the URL, so behind a reverse proxy that changes the path, give the path the request reaches Skywave with.

A listener that connects with a link that has expired or whose signature is wrong gets status 403 with the text "This link has expired or is not valid.", and Skywave logs [SW-LISTENER-URL-REFUSED](troubleshooting.md#sw-listener-url-refused).
A listener already playing when its link expires keeps playing.

A link can be shared like any URL, so anyone holding it can play the mount until it expires.

A mount whose listener_webhook_url is set asks that URL about each listener, in the form Icecast's URL authentication uses, so an existing Icecast authentication service can decide.
Skywave sends a POST request with a form, Content-Type application/x-www-form-urlencoded, holding these fields:

- action: listener_add.
- mount: the path the listener asked for, with its query string.
- server: the host name the listener asked for, without its port.
- port: the port the listener connected to.
- client: the listener's ID, the same that the JSON API and /admin/listclients show.
- user and pass: the user name and password the listener sent, or empty.
- ip: the listener's address.
- agent: the listener's User-Agent.

The listener may play only when the answer carries the header icecast-auth-user with the value 1, whatever its status; the body is ignored, and redirects are not followed.
An Icecast-Auth-Message header is logged, up to 256 bytes.
An icecast-auth-timelimit header, a whole number of seconds, limits how long the listener may stay: Skywave disconnects it when that time has passed, in place of the mount's max_listener_duration.
A refusal is logged as [SW-LISTENER-WEBHOOK-REFUSED](troubleshooting.md#sw-listener-webhook-refused) and answered with status 401 and a request for a user name and password, unless the listener brought a signed link that is not valid, which is answered with status 403.
When the webhook cannot be reached or does not answer within 5 seconds, the listener is refused with status 503 and the text "This mount could not check whether you may listen; try again later.", and Skywave logs [SW-LISTENER-WEBHOOK-FAILED](troubleshooting.md#sw-listener-webhook-failed).

Skywave sends at most 32 webhook requests at once, across every mount, and keeps up to 32 connections to each webhook host open for reuse.
A new listener waits up to 2 seconds for one of them to finish; if none does, it is refused with status 503 as when the webhook cannot be reached.
At most 4 of those requests are for listeners from one address, counting an IPv6 address together with the rest of its /64, so that one client cannot keep them all busy: a listener from an address that already has 4 under way is refused with status 503 at once, without the webhook being asked.
At most 8 are for listeners of one IPv6 /48, across all its /64s, so that a home or a network that holds many /64s cannot keep them all busy either; a listener over that limit is refused the same way.
When the webhook refuses a listener that gave no user name and password, Skywave believes it for 10 seconds: the same request from the same address, or the same IPv6 /64, is refused without the webhook being asked, since no backoff counts requests without credentials.
The same request means the same host, the same link with its query string and the same User-Agent, so another link, or another application, from that address still reaches the webhook.
Once the webhook has refused 32 different requests from one address for a mount within 10 seconds, every further listener without credentials from it is refused for that mount without the webhook being asked, until the oldest of those refusals is 10 seconds old.
A listener whose address already has as many listeners as server.max_listeners_per_address allows is refused before the webhook is asked.
A user name or password that the webhook refuses counts toward the same backoff as wrong passwords, described in [Repeated failed logins](security.md#repeated-failed-logins), unless the mount also takes logins and the login already counted it; once the address is backed off, its requests with credentials get status 429 without the webhook being asked.
Requests without credentials do not count.

When a listener the webhook allowed leaves, for whatever reason, Skywave sends the same fields with action listener_remove and duration, the whole seconds the listener stayed.
This happens even when the listener only made a HEAD request or the mount had no source.
The answer is ignored, and a failure is only logged as [SW-LISTENER-WEBHOOK-FAILED](troubleshooting.md#sw-listener-webhook-failed).
This request also waits for one of the 32, for up to 5 seconds.
The form carries the listener's password, so use an https URL unless the webhook is on the same machine or a network you trust.

When a mount sets more than one of these methods, any one is enough.
Skywave checks a signed link first, then a login, then asks the webhook.
A listener that none of them admits gets the first of these statuses that applies:

- 503 when the webhook could not be asked;
- 401, with a request for a user name and password, when it sent credentials and the mount takes logins or has a webhook;
- 403 when its link has expired or is not valid;
- 401, with the same request, when the mount takes logins or has a webhook;
- 403 on a mount that has only a key file.
A mount that has only a key file answers a listener without a link with status 403 and the text "This mount needs a signed link."

These rules apply to GET and HEAD requests alike, and are checked when a listener connects: a reload that changes them, a move to another mount or a switch to a fallback does not disconnect listeners already playing.

## Listener limits

server.max_listeners caps the number of listeners connected at once across every mount, 10000 by default, and a mount's max_listeners setting caps that mount, with no cap of its own by default.
server.max_listeners_per_address caps the listeners of one address across every mount, 32 by default, so that one client cannot take every place; an IPv6 address counts together with the rest of its /64.
A listener that would go over any of these limits is refused with status 503 and a short text saying which limit was reached, and Skywave logs [SW-LISTENER-LIMIT](troubleshooting.md#sw-listener-limit).
A place becomes free as soon as a listener disconnects.
HEAD requests are not counted.
Each HLS session counts as one listener, from its first playlist request until it ends, as [Sessions and access](hls.md#sessions-and-access) describes.

A mount's max_listener_duration setting limits how long one listener may stay, after which Skywave disconnects it, once it has heard the mount's [postroll_file](rolls.md#post-rolls) if there is one; there is no limit by default.
It applies to a listener as it was when the listener connected, also after a move to another mount.

## Listeners that fall behind

A listener whose connection cannot keep up with the stream is disconnected; Skywave never skips it ahead in the stream.
This happens in two ways:

- The listener has not received data that is no longer in the mount's buffer.
  Skywave logs [SW-LISTENER-LAGGED](troubleshooting.md#sw-listener-lagged).
- A single write to the listener did not complete within server.listener_write_timeout, because the listener stopped reading.
  Skywave logs [SW-LISTENER-STALLED](troubleshooting.md#sw-listener-stalled).

A listener that reconnects starts again from the burst.

Each listener connection has an operating system send buffer of server.listener_send_buffer bytes.
A smaller buffer keeps memory use per listener low; a larger one lets a listener with a briefly slow network fall further behind before a write blocks.
