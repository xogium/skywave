<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Files played around the stream

A mount can play short audio files of its own around its stream, such as a greeting for each new listener, announcements during the stream, or a goodbye.
This page describes them; the [configuration reference](configuration.md#the-mount-table) lists their keys, which only [[mount]] tables have.
For a file that plays while the mount has no source, see [Playing a file while there is no source](mounts-and-fallback.md#playing-a-file-while-there-is-no-source).

## Pre-rolls

A pre-roll is a file that each listener hears on connecting, before the stream, as Icecast's intro file is.
For example:

```toml
[mount_defaults]
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"

[[mount]]
path = "/live"
preroll_file = "welcome.mp3"
preroll_title = "Welcome"
```

Each listener hears the file from its beginning, and then the stream.
The file takes the place of as much of the stream as it lasts: a listener who hears a file of 20 seconds misses the 20 seconds of the stream that were sent meanwhile, and then hears the stream as late as any other listener does.
The burst on connecting holds the start of the file, so that the player starts as quickly as without it.

These listeners receive the stream alone:

- HLS listeners, since everybody receives the same segments;
- a listener who connects before the source has sent anything, since the format of the stream is not known yet;
- a listener of a mount whose stream the file does not match.

While the mount plays its fallback, new listeners hear the pre-roll before it too.
Moving a listener to another mount ends the file, and the listener goes on with the other mount's stream.

Listeners that ask for ICY metadata receive preroll_title while the file plays, or without one the title in the comment header of an Ogg file, or else the title of the stream.
The file is not part of the mount's stream, so it appears neither in the metadata history nor in the song log.

### Who hears the file again

Players reconnect on their own when a network fails, and some open several connections before they play anything.
A listener who has heard the whole file therefore does not hear it again until it has been away from the mount for preroll_repeat_after, 10 minutes by default.
It counts as heard only once all of it was sent, so a connection that ends early changes nothing.

Skywave knows a listener by its address, an IPv6 one by its /64, and by the User-Agent header its player sends.
Two people with the same player behind one address are thus one listener, and the second does not hear the file while the first is connected.
With preroll_repeat_after set to "0s", every connection hears the file.

Skywave remembers at most 65536 listeners, in memory only: after a restart, everybody hears the file again.

## Mid-rolls

A mid-roll is a file that takes the place of the source's stream for every listener at once, such as an advertisement or a station's announcement.
For example, with two files that play in turn, one every half hour:

```toml
[mount_defaults]
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"

[[mount]]
path = "/live"
midroll_files = ["first.mp3", "second.mp3"]
midroll_title = "Advertisement"
midroll_interval = "30m"
```

The next file starts in one of these cases:

- someone asks for it, with [POST /api/v1/midroll](admin.md#post-apiv1midroll), [skywave ctl midroll](ctl.md#skywave-ctl-midroll) or the button Play a mid-roll now on the mount's page of the [web admin](web-admin.md#managing-a-mount);
- the source has played for midroll_interval since it connected or since the last file ended.
  Without midroll_interval, files play only when asked for.

The file takes the place of as much of the source's stream as it lasts.
What the source plays meanwhile is lost, so a station should ask for a file when its own programme leaves room for one.
The file moves on with the audio that the source sends: when the source pauses, so does the file.

Everybody who receives the mount's stream hears the file: progressive and HLS listeners, and those of other mounts that play this one as their fallback.
A mid-roll needs a source, and does not play over a fallback.
When the source leaves during a file, the file stops there, and the mount goes on as it does whenever its source leaves.
A source that takes the place of another starts with its own stream, also when a file was playing.

Files that do not match the source's stream are passed over, and only one file plays at a time.

While the file plays, midroll_title is the mount's title, or without one the title in the comment header of an Ogg file, or else the title of the stream.
A title that the source sends meanwhile is shown once the stream is back.
The file's title appears neither in the metadata history nor in the song log, where the song before it goes on.

## Post-rolls

A post-roll is a file that each listener hears after the stream, before Skywave disconnects it.
For example, with a mount that lets each listener stay for two hours:

```toml
[mount_defaults]
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"

[[mount]]
path = "/live"
postroll_file = "goodbye.mp3"
postroll_title = "Goodbye"
max_listener_duration = "2h"
```

Listeners hear it in two cases:

- The stream ends and nothing follows it: the source has left, reconnect_grace has passed, and the mount has no fallback to play.
  With a long reconnect_grace, players run out of audio and fall silent before the file starts.
- The listener's time is up, by max_listener_duration or by the time that a webhook allowed it.
  The stream goes on for the others.

Listeners who are disconnected for another reason do not hear it: by an administrator, because they fell behind, because Skywave stops, or because a source has connected whose stream cannot follow the one that ended.
Neither do HLS listeners, nor those of a mount whose stream the file does not match.

The file is sent about as fast as it plays, up to two seconds ahead, so the listener stays connected, and counted, for about as long as the file lasts, also beyond max_listener_duration.
A source that connects meanwhile does not cut the file short; the player has to connect again to hear it.

Listeners that ask for ICY metadata receive postroll_title while the file plays, or without one the title in the comment header of an Ogg file, or else the last title of the stream.
The line that Skywave logs when the listener is disconnected names the file in its postroll_file field.

## Files that match the stream

Skywave does not convert audio, so a file must have the format, the sample rate and the channels of the stream, by the rules that [What a fallback's stream must match](mounts-and-fallback.md#what-a-fallbacks-stream-must-match) lists.
The bitrate may differ.
[Playing a file while there is no source](mounts-and-fallback.md#playing-a-file-while-there-is-no-source) gives an ffmpeg command for each format.

A file that does not match is left out: with a FLAC file on a mount that streams AAC, listeners receive the AAC stream as if there were no file, and Skywave logs [SW-ROLL-MISMATCH](troubleshooting.md#sw-roll-mismatch) when the source connects.

Ogg Vorbis files are refused, when Skywave starts or reloads.
In Vorbis, each encoding has tables of its own that the player must load again at each change.
Players announce support for that but do not all do it: ffmpeg decodes the stream after the file as noise, and mpv plays nothing after the file.
To play files around an Ogg stream, send Opus or FLAC.

## What players receive at each change

Skywave sends whole frames, and never parts of two streams in one frame.
What it adds depends on the format:

- MP3: a frame can keep part of its data in the frames before it.
  The first frames of a stream joined partway lack that data, and would be heard as a click after a file.
  Skywave empties them, which gives about 50 milliseconds of silence, and up to about 200 at low bitrates, and changes nothing else.
- AAC: nothing; the frames of one follow those of the other.
- Ogg: the file is a link of its own in a chained stream, with its own header pages and serial number, and the stream's header pages are sent again when it follows the file, so players see a new track each time.
  Apple's player, AVPlayer, goes on to a new link only when the last page of the one before holds audio, so Skywave marks the last page of the stream that it sends before a mid-roll, or before a post-roll at the end of a listener's time, as the end of its link.
  When the source's connection drops instead, that page was already sent.
  Skywave then ends an Opus stream with a page that holds an empty frame, and AVPlayer goes on; it ends an Ogg FLAC stream with a page without audio, after which AVPlayer does not play the post-roll.
  With Opus, mpv and ffmpeg can play the first 20 milliseconds or so of a post-roll too loud when the source ended its stream itself.
  They do the same with two files of ffmpeg's own that follow each other, so this does not come from Skywave.
- Native FLAC: the player receives the STREAMINFO of the stream first, then the frames of the file and those of the stream.
  The frames keep their own numbers, so the playing time that some players show jumps, while the audio plays on whole.
  AVPlayer does not play native FLAC outside HLS, with or without such files.
