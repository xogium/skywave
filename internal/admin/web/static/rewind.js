// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// rewind reads a mount's HLS rewind, for player.js to replay earlier
// songs from: it loads the playlist, finds songs in it, and gives the
// browser the segments. It knows nothing of the page.
const rewind = (() => {
  "use strict";

  // behindSeconds is how much audio is kept after it was played.
  const behindSeconds = 30;

  // sourceFor returns how this browser's Media Source Extensions play
  // segments of type, or null when they do not: the type they know it
  // by, and how to make each segment what that type says.
  const sourceFor = (type) => {
    if (!window.MediaSource || !type) {
      return null;
    }
    const plays = (t) => window.MediaSource.isTypeSupported(t);
    const known = [type, type.toLowerCase()].find(plays);
    if (known) {
      return { type: known, pack: (segment) => segment };
    }
    const packed = mp4.types[type];
    return packed && plays(packed) ? { type: packed, pack: mp4.packer(type) } : null;
  };

  // event waits for target's event name, or throws what went wrong.
  const event = (target, name) => new Promise((resolve, reject) => {
    const settled = new AbortController();
    const settle = (then, value) => () => {
      settled.abort();
      then(value);
    };
    target.addEventListener(name, settle(resolve), { signal: settled.signal });
    target.addEventListener("error", settle(reject, new Error("The browser could not play the audio.")), { signal: settled.signal });
  });

  // parse returns what the media playlist text, loaded from url, says:
  // its target duration in seconds and its segments, each with its
  // sequence number, length in seconds, song, date in milliseconds and
  // the addresses of its audio and initialization section, which is ""
  // for packed audio. The segments an EXT-X-SKIP leaves out count in the
  // sequence numbers.
  const parse = (text, url) => {
    const lines = text.split("\n");
    const out = { url, target: 4, segments: [] };
    let seq = 0;
    let next = {};
    let init = "";
    for (const l of lines) {
      const colon = l.indexOf(":");
      const value = l.slice(colon + 1);
      switch (l.startsWith("#") ? l.slice(0, colon) : "") {
        case "#EXT-X-TARGETDURATION":
          out.target = Number(value);
          break;
        case "#EXT-X-MEDIA-SEQUENCE":
          seq += Number(value);
          break;
        case "#EXT-X-SKIP":
          seq += Number(value.split("=")[1]);
          break;
        case "#EXT-X-PROGRAM-DATE-TIME":
          next.date = Date.parse(value);
          break;
        case "#EXT-X-MAP":
          init = new URL(value.split('"')[1], url).href;
          break;
        case "#EXTINF": {
          const comma = value.indexOf(",");
          next.length = Number(value.slice(0, comma));
          next.song = value.slice(comma + 1);
          break;
        }
        case "":
          if (l && !l.startsWith("#")) {
            out.segments.push(Object.assign(next, { seq: seq++, init, url: new URL(l, url).href }));
            next = {};
          }
          break;
      }
    }
    return out;
  };

  // loadPlaylist loads the media playlist at url, or the one that the
  // multivariant playlist at url names. It returns what parse does; with
  // newest, the segments may be only the latest of them.
  const loadPlaylist = async (url, newest) => {
    const address = new URL(url, window.location.href);
    if (newest) {
      address.searchParams.set("_HLS_skip", "YES");
    }
    const res = await fetch(address, { cache: "no-store" });
    if (!res.ok) {
      throw new Error("The playlist was answered with status " + res.status + ".");
    }
    const text = await res.text();
    if (/^#EXT-X-STREAM-INF:/m.test(text)) {
      const media = text.split("\n").find((l) => l && !l.startsWith("#"));
      return loadPlaylist(new URL(media, res.url).href, newest);
    }
    return parse(text, res.url);
  };

  // findSong returns the index in segments where the song name that
  // started at the time at, in milliseconds, begins, or -1.
  const findSong = (segments, name, at) => {
    let best = -1;
    segments.forEach((s, i) => {
      const begins = s.song === name && (i === 0 || segments[i - 1].song !== name);
      if (begins && (best < 0 || Math.abs(s.date - at) < Math.abs(segments[best].date - at))) {
        best = i;
      }
    });
    return best;
  };

  // liveStart returns the index in the segments of playlist of the one to
  // start at to play it live: near its end, but with enough audio before
  // the end that the next segment comes in time.
  const liveStart = ({ segments, target }) => {
    let i = segments.length;
    for (let held = 0; i > 0 && held < 2.5 * target; held += segments[i].length) {
      i--;
    }
    return i;
  };

  // nearest returns the index in segments of the one whose date is
  // nearest to date.
  const nearest = (segments, date) => segments.reduce(
    (best, s, k) => (Math.abs(s.date - date) < Math.abs(segments[best].date - date) ? k : best), 0);

  // between returns the length of the audio from the start of segment
  // from to that of segment to, below 0 when to is the earlier one. The
  // lengths are exact where the dates are smoothed.
  const between = (segments, from, to) => {
    const sum = (i, j) => segments.slice(i, j).reduce((all, s) => all + s.length, 0);
    return from <= to ? sum(from, to) : -sum(to, from);
  };

  // firstHeld returns the index in segments of the first segment that
  // the browser's own player found, where its time starts: the one from
  // which the audio up to date, which it plays now, is as long as time,
  // which it says it is at.
  const firstHeld = (segments, date, time) => {
    const k = nearest(segments, date);
    const past = time - (date - segments[k].date) / 1000;
    const apart = (f) => Math.abs(between(segments, f, k) - past);
    return segments.reduce((best, s, f) => (apart(f) < apart(best) ? f : best), 0);
  };

  // sinkFor returns what takes the segments for audio, which plays
  // source, a MediaSource, in the way how that sourceFor returned. Its
  // end and now are the times up to which it has audio and has played
  // it, append takes a segment, and trim drops what was played long ago.
  const sinkFor = (audio, source, how) => {
    const buffer = source.addSourceBuffer(how.type);
    buffer.mode = "sequence";
    return {
      end: () => (buffer.buffered.length ? buffer.buffered.end(buffer.buffered.length - 1) : 0),
      now: () => audio.currentTime,
      append: async (loaded) => {
        const data = how.pack(loaded);
        const done = event(buffer, "updateend");
        buffer.appendBuffer(data);
        await done;
      },
      trim: async () => {
        if (audio.currentTime > 2 * behindSeconds) {
          const done = event(buffer, "updateend");
          buffer.remove(0, audio.currentTime - behindSeconds);
          await done;
        }
      },
    };
  };

  // voiceSink is sinkFor for a voice of decoded.js, which keeps nothing
  // of what it played.
  const voiceSink = (to) => ({
    end: to.end,
    now: to.now,
    append: async (loaded) => to.append(new Uint8Array(loaded)),
    trim: async () => {},
  });

  return { sourceFor, event, parse, loadPlaylist, findSong, liveStart, between, firstHeld, sinkFor, voiceSink };
})();
