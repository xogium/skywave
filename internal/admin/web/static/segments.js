// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// segments plays a mount's HLS audio: it makes the browser ready for it,
// gives it one segment after the other, and tells which song is heard,
// which is not the one on air.
//
// WebKit's browsers play a playlist with their own HLS player, which can
// seek in it. For the others, which cannot, this script loads the
// segments and gives them to the browser through Media Source
// Extensions, in MP4 when the browser does not take MP3 or AAC without
// it, as Firefox may not. What decoded.js plays goes to it instead.
const segments = (() => {
  "use strict";

  const pause = (ms) => new Promise((resolve) => window.setTimeout(resolve, ms));
  // aheadSeconds is how much audio is loaded before it is played.
  const aheadSeconds = 30;

  // seeks is whether the browser's own player plays HLS, and can seek in
  // it.
  const probe = document.createElement("audio");
  const seeks = "getStartDate" in probe && probe.canPlayType("application/vnd.apple.mpegurl") !== "";

  // plays says whether segments of type can be played here.
  const plays = (type) => Boolean(type && (seeks || decoded.plays(type) || rewind.sourceFor(type)));

  // begin makes ready to play the playlist at address, whose segments are
  // of type, at rate samples a second. The browser allows playing only
  // while it handles a press, so begin must be called then, before
  // anything is loaded. It calls the functions of on as decoded.play
  // does, for a voice only: what an audio element does, its events say.
  // Instead of error, it calls undecodable, if on has it.
  // It returns
  //
  // - native, whether the browser's own player loads the playlist, so
  //   that nothing is to be fed,
  // - voice, the voice of decoded.js that plays the segments, or null,
  // - started, a promise that is kept once there is sound,
  // - sink, which returns what takes the segments, as rewind.sinkFor
  //   describes, and
  // - end, which frees what begin made.
  const begin = (audio, address, type, rate, on) => {
    if (decoded.plays(type)) {
      const allowed = decoded.open(rate);
      let voice = null;
      const sounds = new Promise((resolve, reject) => {
        voice = decoded.play(decoded.kindOf(type), {
          playing: () => {
            resolve();
            on.playing();
          },
          waiting: on.waiting,
          ended: () => {},
          error: (err) => {
            reject(err);
            if (on.undecodable) {
              on.undecodable();
            }
          },
          tick: on.tick,
        });
      });
      const started = Promise.all([allowed, sounds]);
      return { native: false, voice, started, sink: async () => rewind.voiceSink(voice), end: () => {} };
    }
    if (seeks) {
      audio.src = address;
      return { native: true, voice: null, started: audio.play(), sink: null, end: () => {} };
    }
    const how = rewind.sourceFor(type);
    const source = new MediaSource();
    const object = URL.createObjectURL(source);
    const opened = rewind.event(source, "sourceopen");
    audio.src = object;
    return {
      native: false,
      voice: null,
      started: audio.play(),
      sink: async () => {
        await opened;
        return rewind.sinkFor(audio, source, how);
      },
      end: () => URL.revokeObjectURL(object),
    };
  };

  // feed plays playlist from its segment i on through sink while wanted
  // says so. It returns done, a promise that is broken when it cannot go
  // on, songNow, which returns the first segment of the song that is
  // heard, and dry, which says whether the server had no more to give.
  const feed = (sink, playlist, i, wanted) => {
    // songs says from which time of the sink each song plays.
    const songs = [];
    let dry = false;
    const run = async () => {
      let init = "";
      let listed = playlist.segments;
      let last = listed[listed.length - 1].seq;
      let checked = performance.now();
      let failures = 0;
      let refused = false;
      const append = async (url) => {
        const res = await fetch(url);
        if (!res.ok) {
          throw new Error("A segment was answered with status " + res.status + ".");
        }
        const loaded = await res.arrayBuffer();
        if (!wanted()) {
          return;
        }
        try {
          await sink.append(loaded);
        } catch (err) {
          // Audio that is refused from the first segment on will not be
          // taken later either.
          refused = songs.length === 0;
          throw err;
        }
      };
      while (wanted()) {
        try {
          // Loading the playlist also tells the server that this listener
          // is still here.
          if (performance.now() - checked > playlist.target * 1000) {
            checked = performance.now();
            dry = false; // Until the server has answered.
            const fresh = await rewind.loadPlaylist(playlist.url, true);
            playlist.url = fresh.url;
            const added = fresh.segments.filter((s) => s.seq > last);
            listed = listed.slice(i).concat(added);
            i = 0;
            if (added.length > 0) {
              last = added[added.length - 1].seq;
            }
          }
          if (!wanted()) {
            return;
          }
          dry = i >= listed.length;
          if (dry || sink.end() - sink.now() > aheadSeconds) {
            await pause(500);
            continue;
          }
          const next = listed[i];
          if (next.init && next.init !== init) {
            await append(next.init);
            init = next.init;
          }
          const from = sink.end();
          await append(next.url);
          if (!wanted()) {
            return;
          }
          if (songs.length === 0 || songs[songs.length - 1].segment.song !== next.song) {
            songs.push({ from, segment: next });
          }
          i++;
          failures = 0;
          await sink.trim();
        } catch (err) {
          if (!wanted() || refused || ++failures > 5) {
            throw err;
          }
          await pause(2000);
        }
      }
    };
    return {
      done: run(),
      dry: () => dry,
      songNow: () => {
        const now = songs.filter((s) => s.from <= sink.now() + 0.1).pop();
        return now && now.segment;
      },
    };
  };

  // loadLog loads the songs of the song log of the mount at stream.
  const loadLog = async (stream) => {
    const res = await fetch(stream + "/song-log", { cache: "no-store" });
    return res.ok ? (await res.json()).songs : [];
  };

  // tagsNow returns the metadata, by ID3 frame, that the browser's own
  // player finds in the audio where it plays.
  const tagsNow = (audio) => {
    const now = {};
    for (const track of audio.textTracks) {
      for (const cue of (track.kind === "metadata" && track.activeCues) || []) {
        if (cue.value && cue.value.key) {
          now[cue.value.key] = cue.value.data;
        }
      }
    }
    return now;
  };

  // follow returns what finds the song that audio of the mount at stream
  // plays now, which its update gives to show each time it is another
  // one: an entry of the song log, or one like it. songNow, once set,
  // returns the first segment of that song, where feed loads them;
  // without it, the tags that the browser's own player finds say it.
  const follow = (audio, stream, show) => {
    // unknown is the last song that is not in songs, and guess stands in
    // for its entry.
    let unknown = null;
    let guess = null;
    const lookUp = (name, ext) => {
      // The song started after the log was loaded, which is loaded again
      // once for each such song.
      if (unknown !== name) {
        unknown = name;
        guess = { song: name, metadata_ext: ext };
        loadLog(stream).then((songs) => {
          mine.songs = songs;
          mine.update();
        }).catch(() => {}); // What is known is shown.
      }
      return guess;
    };
    const mine = {
      // songs is the song log, shown the entry on show, and wanted
      // whether to show any.
      songs: [],
      shown: null,
      songNow: null,
      wanted: () => true,
      update: () => {
        if (!mine.wanted()) {
          return;
        }
        let found;
        if (mine.songNow) {
          const segment = mine.songNow();
          if (!segment) {
            return;
          }
          for (const s of mine.songs) {
            if (s.song === segment.song && (!found || Math.abs(s.timestamp - segment.date) < Math.abs(found.timestamp - segment.date))) {
              found = s;
            }
          }
          found = found || lookUp(segment.song, {});
        } else if (seeks) {
          const tags = tagsNow(audio);
          if (!tags.TIT2) {
            return;
          }
          found = mine.songs.find((s) => (s.metadata_ext.title || s.song) === tags.TIT2 && (s.metadata_ext.artist || "") === (tags.TPE1 || ""));
          found = found || lookUp(tags.TIT2, { title: tags.TIT2, artist: tags.TPE1, album: tags.TALB });
        }
        if (found && found !== mine.shown) {
          mine.shown = found;
          show(found);
        }
      },
    };
    return mine;
  };

  return { seeks, plays, begin, feed, loadLog, follow };
})();
