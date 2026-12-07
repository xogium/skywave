<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Monitoring Skywave

## Logs

skywave serve writes its log to standard error, one line per event. Each line holds a UTC timestamp with milliseconds, the level, a sentence saying what happened, and then fields in key=value form. A value is quoted when it contains spaces, quotes or equals signs. For example:

```text
2026-01-02T15:04:05.123Z INFO Listening for connections. address=192.0.2.10:8000
```

The levels are DEBUG, INFO, WARN and ERROR. log.level sets the least severe level written; the default writes INFO and above.

With log.format set to "json", each line is instead one JSON object with the fields time, level and msg, followed by the event's own fields. Times are in UTC and durations are strings such as "10s", as in the text format:

```text
{"time":"2026-01-02T15:04:05.123456789Z","level":"INFO","msg":"Listening for connections.","address":"192.0.2.10:8000"}
```

Lines logged before the configuration has been read, such as the startup line and configuration problems, are always in the text format at INFO and above. docs/configuration.md describes both keys.

Every WARN and ERROR line carries a message ID in its id field, such as id=SW-LISTEN-FAILED. Each ID is explained in docs/troubleshooting.md.

When a source connects, an INFO line names the mount, says whether it created the mount on the fly or took it over from another source, the source's address, the request method, the content type, the format, which is mpeg, aac, ogg, flac or passthrough, and the source's User-Agent. When its stream ends, a line gives the number of bytes it sent and how long it was connected; for a stream Skywave splits into frames, audio gives the length of the audio it sent, and peak_burst the most audio it sent ahead of its steady pace, such as an encoder's buffer sent at once on connect or a catch-up after a stall, and after five minutes of audio, drift_ppm and jitter, as the section on source clock drift below describes; and for MPEG audio or AAC with data that was not part of a frame, the bytes dropped in dropped_bytes and how often Skywave lost track of the frames in lost_sync; it is INFO when the source or a shutdown ended the stream, and a WARN with a message ID otherwise. When a mount's source disconnects and no source connects within the mount's reconnect_grace, an INFO line says that the mount's stream ended, and for a mount created on the fly, that it was removed. For a mount with a fallback, INFO lines say when its listeners start receiving the fallback's stream and when that stream ends, naming the fallback in the fallback field, and a source that connects while the fallback plays says so in its connection line. See docs/sources.md and docs/mounts-and-fallback.md.

When a listener disconnects, one line names the mount, the listener's address and User-Agent, the bytes sent including the response head, how long it was connected, and why it ended. It is INFO when the listener left, the stream ended or Skywave shut down, and a WARN with a message ID when Skywave disconnected a listener that fell behind. A HEAD request is logged at DEBUG. See docs/mounts-and-fallback.md.

## Source clock drift

A source's encoder plays its audio by its own clock, usually its sound card's, which runs slightly fast or slow compared with real time. Skywave cannot change the audio, but it measures the difference, so that a source whose clock is far off, or a file sent without real-time pacing, is noticed.

For every stream it splits into frames, Skywave adds up the duration of the frames or pages the source sends and compares it with the time that has passed since its first audio arrived, on a clock that system clock changes do not affect. Over the last five minutes of audio, it fits a straight line to that difference: the slope is the drift, in parts per million, positive when the source sends audio faster than real time, and the spread of the arrivals around the line is the jitter. A drift of 500 ppm is 1.8 seconds per hour. Streams passed through without framing have no frame durations and are not measured.

When the drift goes beyond the mount's drift_warning_ppm, 500 by default, Skywave logs SW-SOURCE-DRIFT with the estimate in drift_ppm and the jitter, once; when it is back within four fifths of the limit, an INFO line says so. The line logged when the source's stream ends gives the last estimate. While the source streams, the JSON API reports the same measurements, updated once a second, in the timing field of the mount's source; docs/admin.md describes GET /api/v1/mount.
