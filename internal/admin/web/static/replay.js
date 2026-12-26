// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// This part replays earlier songs on a station's public page. On a mount
// with an HLS rewind, each song of the list on that page that the rewind
// holds gets a button that plays from its start, or from what is left of
// it, and the player one that goes back to the live stream.
(() => {
  "use strict";

  const list = document.querySelector("[data-songs]");
  const region = list && list.querySelector("[data-rewind]");
  if (!player || !region) {
    return;
  }
  const { audio, stream, say } = player;
  const { seeks } = segments;
  const pause = (ms) => new Promise((resolve) => window.setTimeout(resolve, ms));
  // songSlack is how far apart, in milliseconds, the song log and the
  // playlist may date the start of the same song before the playlist is
  // taken to have only its end.
  const songSlack = 10000;
  // giveUpAfter is how long, in milliseconds, a replay that has run out
  // of audio waits for more, such as from a source that reconnects.
  const giveUpAfter = 30000;

  // playedDate returns the date of the audio that the browser's own
  // player plays now, in milliseconds, or NaN while it knows none. The
  // date getStartDate returns is the one that fits the place being
  // played, so it changes with it on a stream that had gaps.
  const playedDate = () => audio.getStartDate().getTime() + audio.currentTime * 1000;

  // seek makes the browser's own player, which loads the rewind, go to
  // segment i of playlist.
  const seek = async (mine, playlist, i) => {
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
    const at = Math.min(rewind.between(playlist.segments, rewind.firstHeld(playlist.segments, playedDate(), audio.currentTime), i) + 0.01, audio.seekable.end(0));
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
      // way is what plays it, once segments.begin returned that, and
      // follows finds the song it plays.
      way: null,
      follows: segments.follow(audio, stream, (found) => player.showSong(player.songOf(found.song, found.metadata_ext))),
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
        if (mine.way) {
          mine.way.end();
        }
        player.showEarlier(false);
      },
    };
    mine.follows.wanted = () => mine === player.current() && mine.ready;
    mine.tick = mine.follows.update;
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
      const way = segments.begin(audio, address, region.dataset.rewind, player.rate, mine);
      mine.way = way;
      mine.voice = way.voice;
      if (way.native) {
        mine.silent = true; // Until it has found its place.
        player.setMuted();
      }
      // A voice that fails ends the replay at once; for the audio element,
      // this is awaited below, once there is audio.
      way.started.catch((err) => way.voice && failed(mine, err));
      const [playlist, log] = await Promise.all([
        rewind.loadPlaylist(address),
        segments.loadLog(stream),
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
      mine.follows.songs = log;
      if (way.native) {
        await seek(mine, playlist, i);
        await way.started;
      } else {
        const fed = segments.feed(await way.sink(), playlist, i, () => mine === player.current());
        mine.follows.songNow = () => fed.songNow() || playlist.segments[i];
        await Promise.race([way.started, fed.done]);
        fed.done.catch((err) => failed(mine, err));
      }
      if (mine === player.current()) {
        mine.silent = false;
        player.setMuted();
        mine.ready = true;
        say(mine.message);
        mine.tick();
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

  // The rewind's type is known once it holds audio, which can be
  // after the page was loaded.
  const offer = () => {
    const type = region.dataset.rewind;
    list.classList.toggle("can-replay", segments.plays(type));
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
