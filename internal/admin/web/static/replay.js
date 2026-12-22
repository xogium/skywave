// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// This part replays earlier songs on a station's public page. On a mount
// with an HLS rewind, each song of the list on that page that the rewind
// holds gets a button that plays from its start, or from what is left of
// it, and the player one that goes back to the live stream.
//
// WebKit's browsers play the rewind with their own HLS player, which can
// seek in it. For the others, which cannot, this script loads the
// segments and gives them to the browser through Media Source
// Extensions, in MP4 when the browser does not take MP3 or AAC without
// it, as Firefox may not. What decoded.js plays goes to it instead.
(() => {
  "use strict";

  const list = document.querySelector("[data-songs]");
  const region = list && list.querySelector("[data-rewind]");
  if (!player || !region) {
    return;
  }
  const { audio, stream, say } = player;
  const pause = (ms) => new Promise((resolve) => window.setTimeout(resolve, ms));
  // seeks is whether the browser's own player plays the rewind.
  const seeks = "getStartDate" in audio && audio.canPlayType("application/vnd.apple.mpegurl") !== "";
  // aheadSeconds is how much audio is loaded before it is played.
  const aheadSeconds = 30;
  // songSlack is how far apart, in milliseconds, the song log and the
  // playlist may date the start of the same song before the playlist is
  // taken to have only its end.
  const songSlack = 10000;
  // giveUpAfter is how long, in milliseconds, a replay that has run out
  // of audio waits for more, such as from a source that reconnects.
  const giveUpAfter = 30000;

  // loadLog loads the songs of the mount's song log.
  const loadLog = async () => {
    const res = await fetch(stream + "/song-log", { cache: "no-store" });
    return res.ok ? (await res.json()).songs : [];
  };

  // feed plays playlist from its segment i on through sink until the
  // replay mine ends.
  const feed = async (mine, sink, playlist, i) => {
    let init = "";
    let segments = playlist.segments;
    let last = segments[segments.length - 1].seq;
    let checked = performance.now();
    let failures = 0;
    // songs says from which time of the audio element each song plays.
    const songs = [];
    const append = async (url) => {
      const res = await fetch(url);
      if (!res.ok) {
        throw new Error("A segment was answered with status " + res.status + ".");
      }
      const loaded = await res.arrayBuffer();
      if (mine !== player.current()) {
        return;
      }
      await sink.append(loaded);
    };
    mine.songNow = () => {
      const now = songs.filter((s) => s.from <= sink.now() + 0.1).pop();
      return now && now.segment;
    };
    while (mine === player.current()) {
      try {
        // Loading the playlist also tells the server that this listener
        // is still here.
        if (performance.now() - checked > playlist.target * 1000) {
          checked = performance.now();
          const fresh = await rewind.loadPlaylist(playlist.url, true);
          playlist.url = fresh.url;
          const added = fresh.segments.filter((s) => s.seq > last);
          segments = segments.slice(i).concat(added);
          i = 0;
          if (added.length > 0) {
            last = added[added.length - 1].seq;
          }
        }
        if (mine !== player.current()) {
          return;
        }
        if (i >= segments.length || sink.end() - sink.now() > aheadSeconds) {
          await pause(500);
          continue;
        }
        const next = segments[i];
        if (next.init && next.init !== init) {
          await append(next.init);
          init = next.init;
        }
        const from = sink.end();
        await append(next.url);
        if (mine !== player.current()) {
          return;
        }
        if (songs.length === 0 || songs[songs.length - 1].segment.song !== next.song) {
          songs.push({ from, segment: next });
        }
        i++;
        failures = 0;
        await sink.trim();
      } catch (err) {
        if (mine !== player.current() || ++failures > 5) {
          throw err;
        }
        await pause(2000);
      }
    }
  };

  // playedDate returns the date of the audio that the browser's own
  // player plays now, in milliseconds, or NaN while it knows none. The
  // date getStartDate returns is the one that fits the place being
  // played, so it changes with it on a stream that had gaps.
  const playedDate = () => audio.getStartDate().getTime() + audio.currentTime * 1000;

  // seek makes the browser's own player, which loads the rewind, go to
  // segment i of playlist.
  const seek = async (mine, playlist, i) => {
    const segments = playlist.segments;
    // The player joins at the live end, and forgets a place it was sent
    // to before it had audio there to play, though it says that it went.
    const joined = () => audio.readyState >= HTMLMediaElement.HAVE_CURRENT_DATA &&
      audio.seekable.length > 0 && Number.isFinite(audio.seekable.end(0)) && !Number.isNaN(playedDate());
    for (let waited = 0; !joined(); waited += 100) {
      if (mine !== player.current()) {
        return;
      }
      if (waited > 15000) {
        throw new Error("The browser did not load the rewind.");
      }
      await pause(100);
    }
    // A song that only just began may start closer to the live end than
    // the player goes.
    const at = Math.min(rewind.between(segments, rewind.firstHeld(segments, playedDate(), audio.currentTime), i) + 0.01, audio.seekable.end(0));
    for (let tries = 0; tries < 3; tries++) {
      const done = rewind.event(audio, "seeked").then(() => true);
      audio.currentTime = at;
      // The player may never answer, and then takes a second request.
      const went = await Promise.race([done, pause(5000)]);
      if (mine !== player.current() || (went && Math.abs(audio.currentTime - at) < 2)) {
        return;
      }
    }
    throw new Error("The browser did not go back to it.");
  };

  // newReplay returns the replay of the song title from item of the list,
  // to give to the player.
  const newReplay = (item, title) => {
    let waiting = 0;
    const mine = {
      live: false,
      silent: false,
      voice: null,
      // ready is whether the song plays, message what the status line says
      // of it then, and lost whether the rewind no longer holds it.
      ready: false,
      message: "Playing from the start of " + title + ".",
      lost: false,
      item,
      // object is the address of the audio given to the browser.
      object: "",
      // first is the segment it starts with, songs the song log, and
      // songNow returns the first segment of the song that plays, where
      // feed loads them. shown is the entry of the log on show, and guess
      // stands in for that of the song unknown to it.
      first: null,
      songs: [],
      songNow: null,
      shown: null,
      unknown: null,
      guess: null,
      playing: () => {
        if (mine.ready) {
          window.clearTimeout(waiting);
          say(mine.message);
        }
      },
      waiting: () => {
        if (mine.ready) {
          say("Waiting for the stream.");
          mine.message = "Playing from earlier.";
          window.clearTimeout(waiting);
          waiting = window.setTimeout(() => failed(mine), giveUpAfter);
        }
      },
      ended: () => {},
      error: () => player.broken(true),
      end: () => {
        window.clearTimeout(waiting);
        if (mine.object) {
          URL.revokeObjectURL(mine.object);
        }
        player.showEarlier(false);
      },
    };
    return mine;
  };

  // replayFrom plays the mount's rewind from the start of the song of
  // the list's item on, or from the rewind's own start when rest says
  // that the song began before it.
  const replayFrom = async (item, rest) => {
    const name = item.dataset.song;
    const at = Number(item.dataset.key);
    const title = item.querySelector(".song-name").textContent;
    player.halt();
    const mine = newReplay(item, title);
    player.play(mine);
    player.showEarlier(true);
    say("Going back to " + title + ".");
    const address = stream + "/hls-rewind.m3u8";
    try {
      // The browser allows playing only while it handles the press, so
      // play is called before anything is loaded.
      const type = region.dataset.rewind;
      const decodes = decoded.plays(type);
      const how = decodes || seeks ? null : rewind.sourceFor(type);
      let source;
      let opened;
      let allowed;
      let sounds;
      if (decodes) {
        allowed = decoded.open(player.rate);
        sounds = new Promise((resolve, reject) => {
          mine.voice = decoded.play(decoded.kindOf(type), {
            playing: () => {
              resolve();
              mine.playing();
            },
            waiting: mine.waiting,
            ended: () => {},
            error: reject,
            tick: showReplayed,
          });
        });
        sounds.catch((err) => failed(mine, err));
      } else if (seeks) {
        mine.silent = true; // Until it has found its place.
        player.setMuted();
        audio.src = address;
      } else {
        source = new MediaSource();
        mine.object = URL.createObjectURL(source);
        opened = rewind.event(source, "sourceopen");
        audio.src = mine.object;
      }
      const started = decodes ? allowed.then(() => sounds) : audio.play();
      started.catch(() => {}); // Awaited below, once there is audio.
      const [playlist, log] = await Promise.all([
        rewind.loadPlaylist(address),
        loadLog(),
      ]);
      const cut = rest && playlist.segments.length > 0 && playlist.segments[0].song === name;
      let i = cut ? 0 : rewind.findSong(playlist.segments, name, at);
      // The playlist lists a song that only just began once its first
      // segment is complete, which the log does not wait for.
      const begun = log.some((s) => s.song === name && s.timestamp === at && s.rewind === "full");
      for (let waited = 0; i < 0 && begun && waited < 3 * playlist.target && mine === player.current(); waited++) {
        await pause(1000);
        playlist.segments = (await rewind.loadPlaylist(playlist.url)).segments;
        i = rewind.findSong(playlist.segments, name, at);
      }
      if (mine !== player.current()) {
        return;
      }
      if (i < 0) {
        mine.lost = true;
        throw new Error("That song is no longer kept.");
      }
      if (cut || playlist.segments[i].date - at > songSlack) {
        mine.message = "Playing the rest of " + title + ", whose start is no longer kept.";
      }
      mine.songs = log;
      if (seeks && !decodes) {
        await seek(mine, playlist, i);
        await started;
      } else {
        await opened;
        const fed = feed(mine, decodes ? rewind.voiceSink(mine.voice) : rewind.sinkFor(audio, source, how), playlist, i);
        await Promise.race([started, fed]);
        fed.catch((err) => failed(mine, err));
      }
      if (mine === player.current()) {
        mine.silent = false;
        player.setMuted();
        mine.ready = true;
        mine.first = playlist.segments[i];
        say(mine.message);
        showReplayed();
      }
    } catch (err) {
      failed(mine, err);
    }
  };

  // failed ends the replay mine because of err, or because its audio
  // ended.
  const failed = (mine, err) => {
    if (mine !== player.current()) {
      return;
    }
    player.halt();
    if (mine.ready) {
      say("The stream stopped. Press Play to try again.", true);
      return;
    }
    say("The song could not be played from its start. " + (err && err.message ? err.message : "") + " Press Play for the live stream.", true);
    // The list may offer songs that the rewind no longer holds.
    document.dispatchEvent(new CustomEvent("skywave:replay-failed", { detail: mine.lost ? mine.item : null }));
  };

  // tagsNow returns the metadata, by ID3 frame, that the browser's own
  // player finds in the rewind's audio where it plays.
  const tagsNow = () => {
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

  // showReplayed shows the song that the replay plays now.
  const showReplayed = () => {
    const mine = player.current();
    if (!mine || mine.live || !mine.ready) {
      return;
    }
    let found;
    // unknown returns what is known of the song name without the song
    // log, and loads the log again, once for each such song: it started
    // after the log was loaded.
    const unknown = (name, ext) => {
      if (mine.unknown !== name) {
        mine.unknown = name;
        mine.guess = { song: name, metadata_ext: ext };
        loadLog().then((songs) => {
          mine.songs = songs;
          showReplayed();
        }).catch(() => {}); // What is known is shown.
      }
      return mine.guess;
    };
    if (mine.songNow) {
      const segment = mine.songNow() || mine.first;
      for (const s of mine.songs) {
        if (s.song === segment.song && (!found || Math.abs(s.timestamp - segment.date) < Math.abs(found.timestamp - segment.date))) {
          found = s;
        }
      }
      found = found || unknown(segment.song, {});
    } else if (seeks) {
      const tags = tagsNow();
      if (!tags.TIT2) {
        return;
      }
      found = mine.songs.find((s) => (s.metadata_ext.title || s.song) === tags.TIT2 && (s.metadata_ext.artist || "") === (tags.TPE1 || ""));
      found = found || unknown(tags.TIT2, { title: tags.TIT2, artist: tags.TPE1, album: tags.TALB });
    }
    if (found && found !== mine.shown) {
      mine.shown = found;
      player.showSong(player.songOf(found.song, found.metadata_ext));
    }
  };
  audio.addEventListener("timeupdate", showReplayed);
  if (seeks) {
    audio.textTracks.addEventListener("addtrack", (added) => {
      if (added.track.kind === "metadata") {
        added.track.mode = "hidden";
        added.track.addEventListener("cuechange", showReplayed);
      }
    });
  }

  // The rewind's type is known once it holds audio, which can be
  // after the page was loaded.
  const offer = () => {
    const type = region.dataset.rewind;
    list.classList.toggle("can-replay", Boolean(type && (seeks || decoded.plays(type) || rewind.sourceFor(type))));
  };
  offer();
  new MutationObserver(offer).observe(region, { attributes: true, attributeFilter: ["data-rewind"] });
  region.addEventListener("click", (pressed) => {
    const from = pressed.target.closest("[data-replay]");
    if (from) {
      replayFrom(from.closest("li"), from.dataset.replay === "rest");
    }
  });
})();
