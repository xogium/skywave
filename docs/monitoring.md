<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Monitoring Skywave

## Logs

skywave serve writes its log to standard error, one line per event.
Each line holds a UTC timestamp with milliseconds, the level, a sentence saying what happened, and then fields in key=value form.
A value is quoted when it is empty or contains spaces, quotes, equals signs or characters that cannot be printed.
For example:

```text
2026-01-02T15:04:05.123Z INFO Listening for connections. address=192.0.2.10:8000
```

The levels are DEBUG, INFO, WARN and ERROR.
log.level sets the least severe level written; the default writes INFO and above.

With log.format set to "json", each line is instead one JSON object with the fields time, level and msg, followed by the event's own fields.
Times are in UTC and durations are strings such as "10s", as in the text format:

```text
{"time":"2026-01-02T15:04:05.123456789Z","level":"INFO","msg":"Listening for connections.","address":"192.0.2.10:8000"}
```

Lines logged before the configuration has been read, such as the startup line and configuration problems, are always in the text format at INFO and above.
The [configuration reference](configuration.md) describes both keys.

Every WARN and ERROR line carries a message ID in its id field, such as id=[SW-LISTEN-FAILED](troubleshooting.md#sw-listen-failed).
Each ID is explained in [Troubleshooting](troubleshooting.md).

When a source connects, an INFO line names the mount, says whether it created the mount on the fly or took it over from another source, the source's address, the request method, the content type, the format, which is mpeg, aac, ogg, flac or passthrough, and the source's User-Agent.
For an SRT source, the protocol field is srt and the stream_id field gives the stream ID it sent, with the value of every key other than r, m, t and u replaced by hidden, since senders may put tokens there, and the user field when that names a user.

When its stream ends, a line gives the number of bytes it sent and how long it was connected.
For a stream Skywave splits into frames, it also gives:

- audio, the length of the audio it sent;
- peak_burst, the most audio it sent ahead of its steady pace, such as an encoder's buffer sent at once on connect or a catch-up after a stall;
- after about five minutes, drift_ppm and jitter, as the section on source clock drift below describes;
- for a stream that Skywave splits into frames or pages, with data that was not part of one, the bytes dropped in dropped_bytes, and how often Skywave lost track of the frames or pages in lost_sync.

For an SRT source, the line also gives the state of its link when it ended:

- srt_rtt, the smoothed round-trip time;
- srt_latency, how long SRT held each packet, as the source and Skywave agreed;
- srt_packets, the data packets that arrived, resent ones included;
- srt_lost, the packets found missing on arrival, which SRT then asked the source to send again;
- srt_retransmitted, the packets that arrived after being sent again;
- srt_dropped, the packets thrown away on arrival, because they came too late to be played, had been received already or could not be decrypted; a packet that never arrives is not counted here.

The line is INFO when the source, another source taking over, an administrator, a reload or a shutdown ended the stream, and a WARN with a message ID otherwise.

When a mount's source disconnects and no source connects within the mount's reconnect_grace, an INFO line says that the mount's stream ended, and for a mount created on the fly, that it was removed.
For a mount kept after a reload removed its [[mount]] table, an INFO line says when its source leaves that its stream ended and the mount was removed, at once.
For a mount with a fallback, INFO lines say when its listeners receive the fallback's stream once reconnect_grace has passed, and when that stream ends, naming the fallback in the fallback field.
For a mount that plays its fallback_file, the same line when it starts names the file, without its directory, in the fallback_file field instead.
A source that connects while the fallback plays says so in its connection line.
See [Connecting sources](sources.md) and [Mounts and listeners](mounts-and-fallback.md).

When a listener disconnects, one line names the mount, the listener's address and User-Agent, the bytes sent including the response head, how long it was connected, and why it ended.
The listener no longer counts as connected by then, and when thousands leave at the same moment, their lines are written a few at a time over the next seconds.
It is INFO when the listener left, the stream ended, an administrator disconnected the listener, the time its webhook or the mount's max_listener_duration allowed passed, or Skywave shut down.
It is a WARN with a message ID when the listener fell behind, or accepted no data within listener_write_timeout.
A HEAD request is logged at DEBUG.
See [Mounts and listeners](mounts-and-fallback.md).

## Source clock drift

A source's encoder plays its audio by its own clock, usually its sound card's, which runs slightly fast or slow compared with real time.
Skywave cannot change the audio, but it measures the difference, so that a source whose clock is far off, or a file sent without real-time pacing, is noticed.

For every stream it splits into frames, Skywave adds up the duration of the frames or pages the source sends and compares it with the time that has passed since its first audio arrived, on a clock that system clock changes do not affect.
Over the last five minutes of audio, it fits a straight line to that difference: the slope is the drift, in parts per million, positive when the source sends audio faster than real time, and the spread of the arrivals around the line is the jitter.
A drift of 500 ppm is 1.8 seconds per hour.
A jitter of up to 10 milliseconds or so is normal even for a source that sends evenly, because Skywave reads most sources [every 100 milliseconds](sources.md#how-often-a-source-is-read).
Streams passed through without framing have no frame durations and are not measured.

When the drift goes beyond the mount's drift_warning_ppm, 500 by default, Skywave logs [SW-SOURCE-DRIFT](troubleshooting.md#sw-source-drift) with the estimate in drift_ppm and the jitter, once; when it is back within four fifths of the limit, an INFO line says so.
The line logged when the source's stream ends gives the last estimate.
While the source streams, the JSON API reports the same measurements, updated once a second, in the timing field of the mount's source; [Administration endpoints](admin.md#get-apiv1mount) describes GET /api/v1/mount.

## Dead air from a source

A source can stay connected while sending nothing but silence, usually because the program feeding its encoder stopped playing or lost its sound device while the encoder kept running.
Skywave notices digital silence, audio whose every sample is zero, by reading fields of the encoded frames that say no audio is coded, without decoding them:

- in MP3, layer III frames whose granules hold no coded data;
- in AAC in ADTS, frames whose channels code every band with the zero codebook;
- in FLAC, native or in Ogg, frames whose subframes are all constant at zero.

Quiet audio that is not exactly zero, such as a microphone's noise floor or a very quiet passage, is never counted, so the warning has no false alarms, but a source sending low noise instead of silence is not noticed.
Opus, Vorbis, MPEG audio layers I and II, and streams passed through without framing are not checked.

Skywave counts the silence in the source's audio, frame by frame, not on the clock, so a source that sends nothing at all is not dead air: source_timeout disconnects it, as [Connecting sources](sources.md) describes.
When a run of silence reaches the mount's silence_warning, 30 seconds by default, Skywave logs [SW-SOURCE-SILENCE](troubleshooting.md#sw-source-silence) once and sends the source_silent event.
When audio that is not silent follows, an INFO line says how long the silence lasted, and the source_silence_ended event is sent.
If the source's stream ends during a silence that was warned about, the line logged when it ends gives the silence's length in its silence field.
silence_warning = "0s" turns the warning off; the [configuration reference](configuration.md#mount_defaultssilence_warning) describes the key.
The length of the current run of silence is reported, updated once a second, whether or not it has reached silence_warning: in the silence_seconds field of the source's timing in the JSON API, in the metric skywave_mount_source_silence_seconds, by skywave ctl mount and on the mount's page in the web admin; [Administration endpoints](admin.md#get-apiv1mount) describes them.

## GET /metrics

Skywave serves metrics for Prometheus at /metrics, in the Prometheus text exposition format, version 0.0.4, with the Content-Type text/plain; version=0.0.4; charset=utf-8.
Only clients whose address is in server.metrics_from may read them, by default only the same machine, 127.0.0.1 and ::1; behind a proxy listed in server.trusted_proxies, the address is the client's that the proxy passes on in X-Forwarded-For, as [Securing a server](security.md) describes.
A request that came through a proxy whose client Skywave cannot tell is refused, and a proxy that adds no forwarding header at all cannot be told from a client of its own machine, as [server.metrics_from](configuration.md#servermetrics_from) explains.
Any other client gets status 403 with the text "This address may not read the metrics.", and Skywave logs [SW-METRICS-REFUSED](troubleshooting.md#sw-metrics-refused), or [SW-METRICS-PROXY-REFUSED](troubleshooting.md#sw-metrics-proxy-refused) for a request through a proxy whose client it cannot tell.
The endpoint takes no credentials.
The [configuration reference](configuration.md) describes the key.

A Prometheus scrape configuration for a Skywave on the same machine listening on port 8000:

```yaml
scrape_configs:
  - job_name: skywave
    static_configs:
      - targets: ["localhost:8000"]
```

Values are read when the request arrives.
Times are Unix times in seconds and durations are in seconds.

### Server metrics

- skywave_build_info, a gauge that is always 1, with the version of Skywave in its version label.
- skywave_start_time_seconds, a gauge: when Skywave started.
- skywave_listeners, a gauge: listeners connected across every mount, HLS sessions included.
- skywave_max_listeners, a gauge: the value of server.max_listeners.
- skywave_mounts, a gauge: mounts that exist, listed or created on the fly.
- skywave_art_bytes, a gauge: the bytes the stored cover art of every mount takes, which server.art_total_bytes caps.
- skywave_listener_sent_bytes_total, a counter: bytes written to listeners, response heads included, and the HLS segments sent, without their response heads.
- skywave_listener_connections_total, a counter: listeners admitted to a stream, and HLS sessions started.
  HEAD requests are not counted.
- skywave_listener_refusals_total, a counter with a reason label: listeners refused by a mount's access rules or listener limits.
  The reasons are:

  - address, for the address lists;
  - login, for a missing or wrong user name or password, including the first request without credentials that players send before they are asked for them, and for a backed-off address;
  - link, for a missing, expired or wrong signed link;
  - webhook, when the mount's webhook refused, and unavailable, when the webhook could not be asked;
  - limit, for server.max_listeners, server.max_listeners_per_address or a mount's max_listeners.

- skywave_source_received_bytes_total, a counter: bytes read from sources.
- skywave_source_connections_total, a counter: sources attached to a mount.
- skywave_tls_handshake_failures_total, a counter: connections to TLS addresses closed because their TLS handshake failed or did not finish within server.read_header_timeout, each logged at debug level as [SW-TLS-HANDSHAKE-FAILED](troubleshooting.md#sw-tls-handshake-failed).
- skywave_tls_certificate_expiry_time_seconds, a gauge with a certificate_file label: when each TLS certificate in use expires.
  Skywave also logs [SW-TLS-CERTIFICATE-EXPIRING](troubleshooting.md#sw-tls-certificate-expiring) before that.
- skywave_reloads_total, a counter with a result label, applied or rejected: configuration reloads.

Counters start at 0 when Skywave starts.

### Protection metrics

These show when Skywave's limits on connections, logins and webhooks are reached, which happens quietly apart from log lines that are themselves limited.

- skywave_connections, a gauge: client connections open, on every listening address.
- skywave_max_connections, a gauge: the most client connections the open-file limit leaves room for, as [File descriptor limits](installation.md#file-descriptor-limits) describes, or 0 when there is no such cap.
- skywave_connection_refusals_total, a counter with a reason label: connections closed as soon as they were accepted because a cap was reached, logged as [SW-CONNECTION-LIMIT](troubleshooting.md#sw-connection-limit).
  The reasons are open_file_limit, for the cap from the open-file limit, per_address, for server.max_connections_per_address, and http3_handshakes, for the HTTP/3 handshakes under way on one address, logged as [SW-HTTP3-HANDSHAKE-LIMIT](troubleshooting.md#sw-http3-handshake-limit).
- skywave_accept_errors_total, a counter: failures to accept a connection on a listening address, logged as [SW-ACCEPT-FAILED](troubleshooting.md#sw-accept-failed).
- skywave_password_backoff_groups, a gauge: the address groups the password backoff remembers failures of, at most 4096, as [Repeated failed logins](security.md#repeated-failed-logins) describes.
- skywave_listener_webhook_busy_total, a counter: listeners refused because all 32 webhook requests allowed at once were under way, or the 4 allowed at once for the listener's address, or the 8 allowed at once for its IPv6 /48.
  They are also counted under the unavailable reason of skywave_listener_refusals_total.
- skywave_event_webhook_events_total, a counter with a result label: the events of every [[event_webhook]] table together.
  The results are sent, failed, for events given up, logged as [SW-EVENT-WEBHOOK-FAILED](troubleshooting.md#sw-event-webhook-failed) or [SW-DESTINATION-REFUSED](troubleshooting.md#sw-destination-refused), and dropped, for events that found the queue full, logged as [SW-EVENT-DROPPED](troubleshooting.md#sw-event-dropped).
  Alert on these through Prometheus rather than through an event webhook, which could not tell of its own failure.
- skywave_log_lines_suppressed_total, a counter: log lines left out because their kind was written too often for one address group, as [Lines left out of the log](troubleshooting.md#lines-left-out-of-the-log) describes.

### Memory and process metrics

These describe the Skywave process itself, to tell how much memory it holds and why, and how close it is to its open-file limit.
They are read when the request arrives, without pausing Skywave.

- skywave_go_heap_live_bytes, a gauge: heap memory the last garbage collection found in use.
  This is the memory Skywave really needs at the moment; a figure that keeps rising while listeners and mounts stay the same means memory is being kept that should not be.
- skywave_go_heap_goal_bytes, a gauge: the heap size at which the next garbage collection is due, by default about twice the live heap.
- skywave_go_heap_objects_bytes, a gauge: heap memory held by objects, in use or not yet collected.
- skywave_go_stack_bytes, a gauge: memory held by goroutine stacks.
- skywave_go_memory_bytes, a gauge: all memory the Go runtime has mapped, including memory it has returned to the system.
- skywave_go_memory_released_bytes, a gauge: memory the Go runtime has returned to the system.
  It returns memory it no longer needs gradually, over minutes, so after a drop in listeners the resident memory falls more slowly than the live heap.
- skywave_go_goroutines, a gauge: goroutines that exist, about one per listener connection and one per source, plus a few dozen of Skywave's own.
- skywave_go_maxprocs, a gauge: how many threads may run Go code at once, GOMAXPROCS, which follows the CPUs Skywave may use.
- skywave_go_gc_cycles_total, a counter: garbage collections completed.
- skywave_go_gc_cpu_seconds_total, a counter: the Go runtime's estimate of the CPU time spent on garbage collection.
- skywave_go_memory_limit_bytes, a gauge: the soft memory limit set with server.memory_limit or the GOMEMLIMIT environment variable.
  Only when one is set.
- skywave_process_open_fds, a gauge: file descriptors the process has open, one per connection plus a few.
  Not on Windows.
- skywave_process_max_fds, a gauge: the process's open-file limit, which bounds the connections Skywave accepts as [File descriptor limits](installation.md#file-descriptor-limits) describes.
  Not on Windows.
- skywave_process_cpu_seconds_total, a counter: the CPU time the process has used, user and system together.
  Not on Windows.
- skywave_process_resident_memory_bytes, a gauge: the memory of the process held in RAM, without the files that the system caches for it.
  Only on Linux.

### Mount metrics

Each of these has a mount label holding the mount's path, and covers only the mounts that exist when the request arrives, so a mount created on the fly disappears from the metrics once it is removed.

- skywave_mount_listeners, a gauge: listeners connected to the mount.
- skywave_mount_max_listeners, a gauge: the mount's max_listeners, 0 when it has no limit of its own.
- skywave_mount_listed, a gauge: 1 when a [[mount]] table lists the mount, 0 when it was created on the fly.
- skywave_mount_source_connected, a gauge: 1 when a source is streaming to the mount.
- skywave_mount_playing_fallback, a gauge: 1 when the mount's listeners receive its fallback's stream or its fallback_file.
- skywave_mount_media_seconds_total, a counter: the length of the audio the mount has played, from every source and fallback, as the media_seconds field of GET /api/v1/mount in [Administration endpoints](admin.md#get-apiv1mount) describes.
- skywave_mount_buffer_bytes, a gauge: the stream data the mount's buffer holds, at most its buffer_size once the stream has run long enough to fill it.
  While a mount plays its fallback's stream, its buffer holds the same data as the fallback's own buffer rather than a copy, except for Ogg streams whose serial numbers Skywave changes, so adding the figures of both mounts counts that memory twice.
- skywave_mount_hls_bytes, a gauge: the data of the HLS segments the mount keeps in memory, as [How segments are made](hls.md#how-segments-are-made) describes.
- skywave_mount_hls_disk_bytes, a gauge: the data of the HLS segments the mount keeps on disk for its hls_rewind.
  Segments of the normal playlist are both in memory and on disk, and count in both.
- skywave_mount_art_bytes, a gauge: the bytes the mount's stored cover art takes, as [Cover art](metadata.md#cover-art) describes.
- skywave_mount_source_start_time_seconds, a gauge: when the mount's source connected.
  Only while it has one.

These are present only while the mount's source sends a stream that Skywave splits into frames, as the section on source clock drift above describes:

- skywave_mount_source_audio_seconds, a gauge: the length of the audio the source has sent.
- skywave_mount_source_speed_ratio, a gauge: how fast the source sends audio compared with real time, on average since its first audio.
- skywave_mount_source_burst_seconds and skywave_mount_source_peak_burst_seconds, gauges: how far the source is ahead of its steady pace now, and the most it has been.
- skywave_mount_source_drift_ppm and skywave_mount_source_jitter_seconds, gauges: the drift and jitter estimates, once about five minutes have passed.
- skywave_mount_source_silence_seconds, a gauge: how long the source's latest audio has been digital silence without a break, as the section on dead air describes; 0 while it is not silent, and always 0 for a format Skywave does not check.

These are present only while the mount's source sends its stream through a de-jitter buffer, set by the mount's dejitter_buffer as the [configuration reference](configuration.md#mount_defaultsdejitter_buffer) describes:

- skywave_mount_source_dejitter_depth_seconds, a gauge: the audio the buffer holds now, the delay it adds.
- skywave_mount_source_dejitter_underruns_total, a counter: how many times the buffer has run empty during the source's connection, each logged as [SW-SOURCE-UNDERRUN](troubleshooting.md#sw-source-underrun).
  It starts again from 0 with each new source.

These are present only while the mount's source streams over SRT, as [SRT sources](sources.md#srt-sources) describes:

- skywave_mount_source_srt_rtt_seconds, a gauge: the smoothed round-trip time of the source's link.
- skywave_mount_source_srt_latency_seconds, a gauge: how long SRT holds each packet, as the source and Skywave agreed.
- skywave_mount_source_srt_packets_received_total, a counter: the data packets that arrived, resent ones included.
- skywave_mount_source_srt_packets_lost_total, a counter: the packets found missing on arrival, which SRT asked the source to send again.
- skywave_mount_source_srt_packets_retransmitted_total, a counter: the packets that arrived after being sent again.
- skywave_mount_source_srt_packets_dropped_total, a counter: the packets thrown away on arrival, because they came too late to be played, had been received already or could not be decrypted.
  A packet sent again that turns out to have been only late arrives twice, and the second one counts here without any audio missing.
  A packet that never arrives is not counted.
  A rise together with gaps in the audio can mean that the latency of the [[server.srt]] table, or the one the source asks for, is too short for its link.

These counters start again from 0 with each new source.

These are present only for mounts with a relay_url, as [Relaying another server's stream](sources.md#relaying-another-servers-stream) describes:

- skywave_mount_relay_failed, a gauge: 1 while the mount's relay has had no stream for 30 seconds or more, from its relay_failed event until relay_recovered.
- skywave_mount_relay_connect_failures_total, a counter: the relay's attempts to get a stream that failed, which [SW-RELAY-CONNECT-FAILED](troubleshooting.md#sw-relay-connect-failed) reports, counting those whose log line was left out.
  It starts again from 0 when a reload restarts the relay.

## Event webhooks

Skywave can tell other services when something happens, such as a source disconnecting, by sending an HTTP POST request to each URL that an [[event_webhook]] table names, as the [configuration reference](configuration.md) describes.
Each webhook gets the events its events key names, or every event.

Each webhook has its own queue of up to 256 events, which it sends one at a time, in the order they happened, so sources and listeners never wait for it.
A request that fails, by not being answered within 5 seconds, by failing to connect, or by being answered with a status outside 200 to 299, is tried again after 1 second, then after 2 more, then 4, and so on up to once a minute, until 10 minutes after the event happened.
The events behind it wait meanwhile, so they still arrive in order, and one that has waited longer than 10 minutes for its turn is still sent once.
After three failures in a row Skywave logs [SW-EVENT-WEBHOOK-RETRYING](troubleshooting.md#sw-event-webhook-retrying), once until the webhook accepts an event again.
After those 10 minutes the event is given up, and Skywave logs [SW-EVENT-WEBHOOK-FAILED](troubleshooting.md#sw-event-webhook-failed).
An answer with a status from 300 to 499, other than 408 and 429, gives the event up at once, since sending it again would be answered the same way.
The time field of an event says when it happened, however late it arrives.
When a webhook falls so far behind that its queue is full, the oldest waiting event is dropped, and Skywave logs [SW-EVENT-DROPPED](troubleshooting.md#sw-event-dropped) with the number dropped when it sends the next one.
On shutdown, Skywave waits up to 5 seconds, after the connections have closed, for the waiting events to be sent, trying a failed one again every second at most; those not sent by then are lost.
Log lines name a webhook by its position in the file, counting from 1, never by its URL.

Unless server.allow_private_destinations is true, Skywave does not send events to an address of this machine or of a private network, such as an ntfy server on 127.0.0.1, whatever the URL's host name resolves to: it gives the event up at once and logs [SW-DESTINATION-REFUSED](troubleshooting.md#sw-destination-refused).
Requests go straight to the webhook's address, never through a proxy that the HTTPS_PROXY or HTTP_PROXY variable names.

Every request has the headers of the webhook's headers key, and a User-Agent of Skywave unless they set another.

### The request body

The body is a JSON object of strings, with the Content-Type application/json.
Its keys are event, the event's name; time, when it happened, in UTC with up to nanoseconds; mount, the mount's path, empty for events that concern no mount; message, a sentence saying what happened; and then the event's own fields, listed below.
For example:

```json
{"event":"source_ended","time":"2026-01-02T15:04:05.123456789Z","mount":"/live","message":"The connection to the source was lost.","remote":"192.0.2.10:51000","reason":"connection_lost","bytes":"52428800","duration":"1h2m3.456s"}
```

Every value is written as a JSON string, so a quote, a line break or any other character in a value, such as a source's user agent or a stream title, cannot change the object's structure.
A receiver that needs another format reads the fields it wants from this object.

### Events

- source_connected: a source connected to a mount.
  Its fields are remote, the source's address; user_agent; content_type, as the source declared it; and format, which is mpeg, aac, ogg, flac or passthrough.
  For a relay, remote is the address of the server it relays from, and user_agent the Server header that server sent.
  The message says whether it created the mount on the fly, took it over from another source, or came back while listeners waited for it or received the fallback.
- source_ended: a source's connection ended.
  Its fields are remote; bytes, the bytes it sent; duration, how long it was connected, such as 1h2m3.456s; and reason, which is one of:

  - ended, when the source ended its stream;
  - replaced, when another source took over the mount;
  - killed, when an administrator disconnected it;
  - shutdown, when Skywave shut down;
  - timeout, when it sent nothing within source_timeout;
  - connection_lost, when its connection failed;
  - stream_refused, when Skywave could not follow its stream's structure;
  - no_frames, when it sent no whole frames of its declared format;
  - unpaced, when it ran too far ahead of real time on a mount whose unpaced_source is refuse, or over SRT, which cannot slow it down;
  - srt_buffer_full, when an SRT source sent packets faster than their timestamps say they are to be played, and filled its receive buffer;
  - relay_removed, when a reload removed the relay_url of the relay's mount;
  - relay_changed, when a reload changed the relay's relay_url or password, and the relay restarted.

- source_drift: a source's clock drifts from real time by more than the mount's drift_warning_ppm, as the section on source clock drift above describes.
  Its fields are remote; drift_ppm, the estimate in parts per million; and jitter, such as 12ms.
  It is sent once each time the drift goes beyond the limit.
- source_silent: a source has sent nothing but digital silence for the mount's silence_warning, as the section on dead air above describes.
  Its fields are remote and silence, the length of the silence so far, such as 30s.
  It is sent once per run of silence.
- source_silence_ended: a source whose silence sent source_silent sends audio that is not silent again.
  Its fields are remote and silence, how long the silence lasted, such as 2m14.5s.
- source_unpaced: a source sends audio faster than real time, more than unpaced_allowance ahead, and Skywave now reads it at real-time pace.
  Its fields are remote and speed, how many times faster than real time the source has sent audio, on average since its first audio.
  It is sent once per connection.
- fallback_started: a mount without a source, or whose source has sent no audio yet, plays its fallback's stream or its fallback_file to its listeners, and its reconnect_grace has passed.
  Listeners receive the fallback as soon as the source disconnects; a source that sends audio within reconnect_grace sends neither this event nor fallback_ended.
  Its field is fallback, the fallback's path, or for a file fallback_file, its name without its directory.
- fallback_ended: a mount's listeners no longer receive the fallback or the file that fallback_started named.
  Its fields are the same fallback or fallback_file, and reason, which is source when a source of the mount sent its first audio, no_stream when the fallback's own stream ended, or when the fallback waits for a source and the mount has a fallback_file to play meanwhile, refused when the fallback started a stream the mount cannot switch to, reload when a reload changed or removed the fallback, or removed the mount, and fallback_available when the mount left its file because its fallback has a stream, as [Playing a file while there is no source](mounts-and-fallback.md#playing-a-file-while-there-is-no-source) describes.
  A mount that goes from one to the other sends fallback_ended, then fallback_started.
  So does a reload that gives a mount another fallback.
  A shutdown sends neither.
- reload_applied: the configuration was reloaded.
  It has no mount and no fields of its own.
- reload_rejected: a reload was rejected and the running configuration stays in effect.
  It has no mount.
  Its field problems holds each problem as a sentence, one per line.
- relay_failed: a relay has had no stream from the server it relays from for 30 seconds, and keeps trying, as [Relaying another server's stream](sources.md#relaying-another-servers-stream) describes.
  Its field relay_url is the relay's URL without its user name, query and fragment.
  It is sent once each time the relay loses its stream for that long.
- relay_recovered: a relay that sent relay_failed has a stream again.
  Its field is relay_url.

### A webhook for ntfy

ntfy sends a push notification for each POST to a topic.
With its Template header set to yes, ntfy reads the body as JSON and builds the notification from its Title and Message headers, in which a field of the body is written as {{.name}}, such as {{.mount}} or {{.reason}}; ntfy's publishing documentation describes these templates.
This sends a notification when a source's stream ends or a mount switches to its fallback, with the server's topic and access token in place of the examples:

```toml
[mount_defaults]
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"

[[event_webhook]]
url = "https://ntfy.example.com/skywave"
events = ["source_ended", "fallback_started"]
headers = { Template = "yes", Title = "Skywave", Message = "{{.mount}}: {{.message}}", Authorization = "Bearer tk_example" }
```
