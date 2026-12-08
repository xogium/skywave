# SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
# SPDX-License-Identifier: MIT

"""Play an HLS stream with GStreamer's playbin and report what happened.

Usage: gstplay.py URL SECONDS

Plays URL into a fakesink that keeps real time for SECONDS seconds and
prints one line per title change ("title SECONDS TEXT"), warning and
error, then a summary line:

    done elapsed=E played=P stalls=S errors=N

where P is how far the playback position advanced, in seconds.

A stall is a second, after the first fifteen, in which the playback
position did not advance. Buffering messages are counted but not acted
on, as a player of a live stream would: gst-launch-1.0 pauses the whole
pipeline on each one, which a live HLS stream sends at every segment.
playbin is used, not playbin3, because GStreamer 1.28's playbin3 keeps
the first title of a live HLS stream.

Skywave's interop tests run it with the system Python, which has the
GStreamer bindings (python3-gi and gir1.2-gstreamer-1.0).
"""

import sys
import time

import gi

gi.require_version("Gst", "1.0")
from gi.repository import GLib, Gst  # noqa: E402


def main():
    if len(sys.argv) != 3:
        print("usage: gstplay.py URL SECONDS", file=sys.stderr)
        return 2
    url, seconds = sys.argv[1], float(sys.argv[2])
    Gst.init(None)
    player = Gst.ElementFactory.make("playbin")
    sink = Gst.ElementFactory.make("fakesink")
    sink.set_property("sync", True)
    player.set_property("uri", url)
    player.set_property("audio-sink", sink)
    loop = GLib.MainLoop()
    start = time.monotonic()
    state = {"title": None, "first": -1, "last": -1, "stalls": 0, "errors": 0, "buffering": 0}

    def on_message(_bus, msg):
        kind = msg.type
        if kind == Gst.MessageType.TAG:
            ok, title = msg.parse_tag().get_string("title")
            if ok and title != state["title"]:
                state["title"] = title
                print("title %.1f %s" % (time.monotonic() - start, title), flush=True)
        elif kind == Gst.MessageType.ERROR:
            err, _ = msg.parse_error()
            print("error %s" % err.message, flush=True)
            state["errors"] += 1
            loop.quit()
        elif kind == Gst.MessageType.WARNING:
            err, _ = msg.parse_warning()
            print("warning %s" % err.message, flush=True)
        elif kind == Gst.MessageType.BUFFERING:
            state["buffering"] += 1
        elif kind == Gst.MessageType.EOS:
            print("eos", flush=True)
            loop.quit()
        return True

    def tick():
        ok, position = player.query_position(Gst.Format.TIME)
        elapsed = time.monotonic() - start
        if ok:
            if state["first"] < 0:
                state["first"] = position
            if state["last"] >= 0 and position <= state["last"] and elapsed > 15:
                state["stalls"] += 1
            state["last"] = position
        if elapsed >= seconds:
            loop.quit()
            return False
        return True

    bus = player.get_bus()
    bus.add_signal_watch()
    bus.connect("message", on_message)
    GLib.timeout_add(1000, tick)
    player.set_state(Gst.State.PLAYING)
    loop.run()
    player.set_state(Gst.State.NULL)
    print(
        "done elapsed=%.0f played=%.1f stalls=%d errors=%d"
        % (time.monotonic() - start, max(state["last"] - state["first"], 0) / 1e9, state["stalls"], state["errors"]),
        flush=True,
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
