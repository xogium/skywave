// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// player is the player of a station's public page, or null on other
// pages. Without it, that page has the browser's own audio controls. A
// Play/Stop button and a volume slider replace them, the song, artist,
// album and cover art follow the mount's metadata events, and the
// phone's lock screen shows them. Stop drops the connection, so Play
// always rejoins the live stream. Screen readers announce each new song
// as the listener chose. Play plays the mount's HLS, or its classic
// stream where there is none or it does not start. Where the browser
// leaves the volume alone, as on iPhones, decoded.js plays MP3 and AAC
// instead of the audio element.
//
// What plays is one object, which play puts in place of the one before:
// the live stream, made here, or a replay, made by replay.js. It holds
// all that belongs to it, and answers for itself what the audio does:
//
// - playing, waiting, ended and error are called when the audio element
//   does what the event of that name says.
// - end is called once something else plays or the player is stopped. It
//   stops the timers and downloads that the object started.
// - live is whether it is the live stream.
// - silent is whether it is not to be heard yet.
// - voice is the voice of decoded.js that plays it, or null.
// - tick, where there is one, is called several times a second while it
//   plays.
const player = (() => {
  "use strict";

  const box = document.querySelector("[data-player]");
  if (!box) {
    return null;
  }
  const audio = box.querySelector("[data-audio]");
  const controls = box.querySelector("[data-controls]");
  const button = box.querySelector("[data-play]");
  const volume = box.querySelector("[data-volume]");
  const mute = box.querySelector("[data-mute]");
  const status = box.querySelector("[data-player-status]");
  const song = box.querySelector("[data-song]");
  const artist = box.querySelector("[data-artist]");
  const album = box.querySelector("[data-album]");
  const art = box.querySelector("[data-art]");
  const label = box.querySelector("[data-label]");
  const back = box.querySelector("[data-back]");
  const announcer = box.querySelector("[data-announce]");
  const choice = box.querySelector("[data-announce-choice]");
  const stream = box.dataset.stream;
  const rate = Number(box.dataset.rate);
  // hls is the media type of the mount's HLS segments, or "" when Play is
  // to play the classic stream: the mount has no HLS, or this browser
  // turned out not to play it.
  let hls = box.dataset.hls || "";
  const volumeKey = "skywave.volume";
  const announceKey = "skywave.announce";
  const pause = (ms) => new Promise((resolve) => window.setTimeout(resolve, ms));

  // current is what plays, or is about to, and null while the player is
  // stopped. What waits for an answer compares it with what it asked
  // for, so that an answer that comes too late changes nothing.
  let current = null;

  // muted is what the listener chose with Mute.
  let muted = false;
  const loudness = () => Math.min(1, Math.max(0, Number(volume.value) / 100));
  const setLevel = () => decoded.setLevel(muted ? 0 : loudness());
  const setMuted = () => {
    audio.muted = muted || Boolean(current && current.silent);
    setLevel();
  };

  // say puts text in the status line, which screen readers announce; the
  // same text again would be announced again.
  const say = (text, error) => {
    if (status.textContent !== text) {
      status.textContent = text;
    }
    status.classList.toggle("error", Boolean(error));
  };

  // play makes next what plays, or nothing when it is null, and ends what
  // played before. It leaves the audio element to its caller.
  const play = (next) => {
    const before = current;
    current = next;
    if (before) {
      if (before.voice) {
        before.voice.stop();
      }
      before.end();
    }
    setMuted();
    page.setText(button, next ? "Stop" : "Play");
    button.classList.toggle("stop", Boolean(next));
  };

  // halt stops the audio and drops its connection.
  const halt = () => {
    play(null);
    decoded.rest();
    audio.pause();
    audio.removeAttribute("src");
    audio.load();
  };

  // broken says that what played cannot be played, or, when it was
  // heard, no longer.
  const broken = (heard) => {
    play(null);
    decoded.rest();
    say(heard
      ? "The stream stopped. Press Play to try again."
      : "The stream could not be played. Press Play to try again, or open the stream address in another player.", true);
  };

  // A live stream that has not played for lateAfter milliseconds, or that
  // ran out of sound tooManyStalls times within steadyAfter, arrives too
  // slowly to play.
  const lateAfter = 15000;
  const steadyAfter = 60000;
  const tooManyStalls = 3;
  // maxHeld is how much of the live stream, in seconds, decoded.js keeps
  // that it has not played.
  const maxHeld = 30;
  // hlsWait is how long, in milliseconds, HLS may take to give sound
  // before the classic stream is played instead.
  const hlsWait = 8000;

  // liveStream returns the live stream, to give to play. heard says
  // whether it was heard since Play was pressed, and rejoined when it was
  // last joined again after a cut, or 0.
  const liveStream = (heard, rejoined) => {
    // stalls holds when the stream ran out of sound within the last
    // steadyAfter milliseconds. slow says that the listener was told that
    // the connection may be too slow, which stays in the status line until
    // the stream has played that long without a stall, rather than change
    // at each of them. late and steady are the timers that say so and take
    // it back, and rejoin the one that joins a cut stream again.
    let stalls = [];
    let slow = false;
    let late = 0;
    let steady = 0;
    let rejoin = 0;
    const download = new AbortController();
    const tooSlow = () => {
      if (mine.dry && mine.dry()) {
        awaitSound(); // It is the station that sends nothing.
        return;
      }
      slow = true;
      say("Your connection may be too slow for this stream. Still trying.");
    };
    // awaitSound says so when the stream does not play soon.
    const awaitSound = () => {
      window.clearTimeout(late);
      window.clearTimeout(steady);
      late = window.setTimeout(tooSlow, lateAfter);
    };
    awaitSound();
    const mine = {
      live: true,
      silent: false,
      voice: null,
      // way plays the mount's HLS, once segments.begin returned it, dry
      // says whether the server has no more of it than was loaded, and
      // follows finds the song it plays, which is not yet the one on air.
      // They are null for the classic stream.
      way: null,
      dry: null,
      follows: null,
      // sounded is whether this stream was heard.
      sounded: false,
      // signal ends the download of what decoded.js plays.
      signal: download.signal,
      playing: () => {
        heard = true;
        mine.sounded = true;
        tick(); // It shows the song that is heard at once.
        window.clearTimeout(late);
        if (!slow) {
          say("Playing.");
          return;
        }
        window.clearTimeout(steady);
        steady = window.setTimeout(() => {
          stalls = [];
          slow = false;
          say("Playing.");
        }, steadyAfter);
      },
      waiting: () => {
        if (mine.way && !mine.sounded) {
          return; // Its first segment is being loaded.
        }
        if (!slow) {
          say("Waiting for the stream.");
        }
        awaitSound();
        if (heard && !(mine.dry && mine.dry())) {
          const now = Date.now();
          stalls = stalls.filter((at) => now - at < steadyAfter).concat(now);
          if (stalls.length >= tooManyStalls) {
            tooSlow();
          }
        }
      },
      // A live stream has no end: one that ends was cut, as when the
      // server restarts. The player joins it again once, after 3 seconds
      // that let the server and the station come back, and says that it
      // stopped when it is cut again within 10 seconds, rather than show
      // Stop while nothing plays.
      ended: () => {
        if (Date.now() - rejoined > 10000) {
          say("The stream was cut. Connecting again.");
          rejoin = window.setTimeout(() => start(heard, Date.now()), 3000);
          return;
        }
        halt();
        say("The stream stopped. Press Play to try again.", true);
      },
      error: () => {
        if (mine.way) {
          mine.classic(true);
        } else {
          broken(heard);
        }
      },
      // again plays the stream from now on in place of this one, and
      // classic the classic stream in place of the mount's HLS, for good
      // when this browser does not play that.
      again: () => start(heard, rejoined),
      classic: (forGood) => {
        if (mine !== current) {
          return;
        }
        if (forGood) {
          hls = "";
        }
        start(heard, rejoined, true);
      },
      end: () => {
        window.clearTimeout(late);
        window.clearTimeout(steady);
        window.clearTimeout(rejoin);
        download.abort();
        if (mine.way) {
          mine.way.end();
        }
        if (mine.follows && mine.follows.shown) {
          showSong(liveSong);
        }
      },
    };
    return mine;
  };

  // refused says that the browser did not allow playing, if that is what
  // err, from its play function, means.
  const refused = (err) => {
    if (!err || err.name !== "NotAllowedError") {
      return false;
    }
    halt();
    say("The browser did not allow playing. Press Play again.", true);
    return true;
  };

  // playHLS plays mine, the live stream, from the mount's HLS, or leaves
  // it to the classic stream when it does not start.
  const playHLS = async (mine) => {
    const address = stream + "/hls.m3u8";
    const late = window.setTimeout(() => mine.classic(true), hlsWait);
    mine.signal.addEventListener("abort", () => window.clearTimeout(late));
    // loaded is whether the server gave a playlist, so that a failure is
    // the browser's.
    let loaded = false;
    try {
      mine.follows = segments.follow(audio, stream, (found) => {
        const first = !mine.follows.shown;
        const next = songOf(found.song, found.metadata_ext);
        const changed = next.title !== shownSong.title || next.by !== shownSong.by;
        showSong(next);
        if (!first && changed) {
          announce(next);
        }
      });
      mine.follows.wanted = () => mine === current && mine.sounded;
      mine.tick = mine.follows.update;
      mine.undecodable = () => mine.classic(true);
      const way = segments.begin(audio, address, hls, rate, mine);
      mine.way = way;
      mine.voice = way.voice;
      const started = way.started.then(() => window.clearTimeout(late));
      started.catch(() => {}); // Awaited below, once there is audio.
      if (way.native) {
        await started;
        return;
      }
      const playlist = await rewind.loadPlaylist(address);
      loaded = true;
      if (mine !== current) {
        return;
      }
      if (playlist.segments.length === 0) {
        throw new Error("The playlist has no segments yet.");
      }
      const fed = segments.feed(await way.sink(), playlist, rewind.liveStart(playlist), () => mine === current);
      mine.dry = fed.dry;
      mine.follows.songNow = fed.songNow;
      await Promise.race([started, fed.done]);
      fed.done.catch(() => {
        if (mine === current) {
          mine.ended();
        }
      });
    } catch (err) {
      if (mine === current && !refused(err)) {
        mine.classic(loaded);
      }
    }
  };

  // start plays the live stream from now on, as liveStream describes:
  // from the mount's HLS where it has any that this browser plays, unless
  // classic is set, and the classic stream otherwise.
  const start = (heard, rejoined, classic) => {
    const mine = liveStream(heard, rejoined);
    if (!classic && segments.plays(hls)) {
      play(mine);
      say("Connecting.");
      playHLS(mine);
      return;
    }
    // A new address each time, so that no browser plays from a cache
    // and Play always joins the live stream where it is now.
    const address = stream + (stream.includes("?") ? "&" : "?") + "t=" + Date.now();
    play(mine);
    say("Connecting.");
    let p;
    if (decoded.plays(box.dataset.type)) {
      p = decoded.open(rate);
      playDecoded(mine, address);
    } else {
      audio.src = address;
      p = audio.play();
    }
    if (p && p.catch) {
      p.catch((err) => {
        if (mine === current && !refused(err)) {
          mine.error();
        }
      });
    }
  };

  // playDecoded plays mine, the live stream at address, through
  // decoded.js. A stream that it cannot play after all is left to the
  // browser.
  const playDecoded = async (mine, address) => {
    const type = box.dataset.type;
    const undecodable = () => {
      if (mine === current) {
        decoded.rest();
        decoded.refuse(type);
        mine.again();
      }
    };
    try {
      const res = await fetch(address, { cache: "no-store", signal: mine.signal });
      if (mine !== current) {
        return;
      }
      if (!res.ok) {
        throw new Error("The stream was answered with status " + res.status + ".");
      }
      const kind = decoded.kindOf(res.headers.get("Content-Type"));
      if (kind !== decoded.kindOf(type)) {
        undecodable();
        return;
      }
      const voice = decoded.play(kind, { playing: mine.playing, waiting: mine.waiting, ended: mine.ended, error: undecodable });
      mine.voice = voice;
      const reader = res.body.getReader();
      for (;;) {
        const { done, value } = await reader.read();
        if (mine !== current) {
          return;
        }
        if (done) {
          break;
        }
        try {
          voice.append(value);
        } catch (err) {
          undecodable();
          return;
        }
        // While the browser holds the sound, as during a phone call, no
        // more than this is kept for after.
        while (mine === current && voice.end() - voice.now() > maxHeld) {
          await pause(500);
        }
      }
      voice.finish();
    } catch (err) {
      if (mine !== current) {
        return;
      }
      if (mine.voice) {
        mine.voice.finish(); // What came before the cut is played.
      } else {
        mine.error();
      }
    }
  };

  const stop = () => {
    halt();
    say("Stopped.");
  };

  audio.controls = false;
  audio.removeAttribute("src");
  controls.hidden = false;
  button.addEventListener("click", () => {
    if (current) {
      stop();
    } else {
      start(false, 0);
    }
  });
  back.addEventListener("click", () => {
    button.focus();
    start(false, 0);
  });
  for (const name of ["playing", "waiting", "ended", "error"]) {
    audio.addEventListener(name, () => {
      if (current) {
        current[name]();
      }
    });
  }

  const tick = () => {
    if (current && current.tick) {
      current.tick();
    }
  };
  audio.addEventListener("timeupdate", tick);
  if (segments.seeks) {
    audio.textTracks.addEventListener("addtrack", (added) => {
      if (added.track.kind === "metadata") {
        added.track.mode = "hidden";
        added.track.addEventListener("cuechange", tick);
      }
    });
  }

  try {
    const saved = window.localStorage.getItem(volumeKey);
    if (saved !== null && saved !== "" && !Number.isNaN(Number(saved))) {
      volume.value = saved;
    }
  } catch (err) {
    // Storage may be disabled; the slider then starts full.
  }
  const setVolume = () => {
    audio.volume = loudness();
    setLevel();
    volume.setAttribute("aria-valuetext", volume.value + " percent");
  };
  setVolume();
  // Mute silences the player without stopping it, until it is pressed
  // again. It is not remembered, so that no visit starts silent.
  mute.addEventListener("click", () => {
    muted = !muted;
    mute.setAttribute("aria-pressed", String(muted));
    setMuted();
  });
  volume.addEventListener("input", () => {
    setVolume();
    try {
      window.localStorage.setItem(volumeKey, volume.value);
    } catch (err) {
      // Nothing to do.
    }
  });

  try {
    const saved = window.localStorage.getItem(announceKey);
    if (saved && choice.querySelector('option[value="' + saved + '"]')) {
      choice.value = saved;
    }
  } catch (err) {
    // Storage may be disabled; the title and artist are then announced.
  }
  choice.addEventListener("change", () => {
    try {
      window.localStorage.setItem(announceKey, choice.value);
    } catch (err) {
      // Nothing to do.
    }
  });

  // announce has a screen reader say the song that starts, as the
  // listener chose, while the live stream plays: nothing while the
  // player is stopped or plays an earlier song.
  let announced = 0;
  const announce = ({ title, by }) => {
    if (!current || !current.live || choice.value === "off") {
      return;
    }
    announcer.textContent = choice.value === "both" && by ? title + ", " + by : title;
    // Emptied once said, so that reading the page does not meet the
    // title a second time after the player.
    window.clearTimeout(announced);
    announced = window.setTimeout(() => {
      announcer.textContent = "";
    }, 5000);
  };

  const set = (el, text) => {
    page.setText(el, text || "");
    el.hidden = !text;
  };

  // lockScreen gives the phone's media controls what plays, and lets
  // them play and stop.
  const lockScreen = (title, by, from, cover) => {
    if (!("mediaSession" in navigator) || !window.MediaMetadata) {
      return;
    }
    const data = { title: title || document.title, artist: by || "", album: from || "" };
    if (cover) {
      data.artwork = [{ src: cover }];
    }
    navigator.mediaSession.metadata = new MediaMetadata(data);
  };
  if ("mediaSession" in navigator) {
    try {
      navigator.mediaSession.setActionHandler("play", () => { if (!current) { button.click(); } });
      navigator.mediaSession.setActionHandler("pause", () => { if (current) { stop(); } });
      navigator.mediaSession.setActionHandler("stop", () => { if (current) { stop(); } });
    } catch (err) {
      // An action this browser does not know.
    }
  }

  // showSong says which song plays, with the cover art at cover.
  // shownSong is what it was given last.
  let shownSong = {};
  const showSong = (next) => {
    const { title, by, from, cover } = next;
    shownSong = next;
    page.setText(song, title);
    set(artist, by);
    set(album, from);
    if (cover) {
      art.alt = "Cover art of " + (from || title);
      if (art.getAttribute("src") !== cover) {
        art.src = cover;
      }
      art.hidden = art.dataset.broken === cover;
    } else {
      art.hidden = true;
      art.removeAttribute("src");
    }
    lockScreen(title, by, from, cover);
  };

  // ownArt returns the address of cover art without server.public_url
  // when Skywave stores it, so that it loads from the address this page
  // was opened at.
  const ownArt = (url) => {
    const base = box.dataset.artBase;
    return base && url && url.startsWith(base + "/art/") ? url.slice(base.length) : url;
  };

  // songOf returns what showSong takes for a song with the display
  // string name and the extended metadata ext.
  const songOf = (name, ext) => ({
    title: ext.title || name || "No title yet",
    by: ext.title ? ext.artist : "",
    from: ext.album,
    cover: ownArt(ext.artwork_url),
  });

  // liveSong is the song on air, also during a replay and while HLS,
  // which is some seconds behind, still plays the one before it.
  let liveSong = {
    title: song.textContent,
    by: artist.textContent,
    from: album.textContent,
    cover: art.getAttribute("src"),
  };
  lockScreen(liveSong.title, liveSong.by, liveSong.from, liveSong.cover);

  // showEarlier shows, or no longer, that what plays is an earlier song:
  // the button that goes back to the live stream is there meanwhile.
  // After it, the song of the live stream is shown again.
  const showEarlier = (on) => {
    back.hidden = !on;
    page.setText(label, on ? "Playing from earlier" : "Now playing");
    if (!on) {
      showSong(liveSong);
    }
  };

  if (window.EventSource) {
    // The browser connects again by itself after a connection that broke,
    // but gives up for good at an answer other than 200, as a proxy gives
    // while the server restarts. Then the page connects again, after a
    // wait that grows from 2 seconds to 1 minute, each varied so that the
    // listeners of a server that comes back do not all ask at once.
    let refused = 0;
    const listen = () => {
      const events = new EventSource(box.dataset.metadata);
      events.onmessage = songChanged;
      events.onopen = () => {
        refused = 0;
      };
      events.onerror = () => {
        if (events.readyState === EventSource.CLOSED) {
          const wait = Math.min(60000, 2000 * 2 ** refused++);
          window.setTimeout(listen, wait * (0.5 + Math.random() / 2));
        }
      };
    };
    const songChanged = (event) => {
      document.dispatchEvent(new CustomEvent("skywave:metadata"));
      let data;
      try {
        data = JSON.parse(event.data);
      } catch (err) {
        return;
      }
      const before = liveSong;
      liveSong = songOf(data.metadata, data.metadata_ext || {});
      const follows = current && current.live && current.follows;
      if (follows) {
        follows.songs = follows.songs.concat({ song: data.metadata, timestamp: Date.now(), metadata_ext: data.metadata_ext || {} });
        if (follows.shown) {
          return; // It is shown, and announced, once it is heard.
        }
      }
      if (!current || current.live) {
        showSong(liveSong);
      }
      if (liveSong.title !== before.title || liveSong.by !== before.by) {
        announce(liveSong);
      }
    };
    listen();
  }

  return { audio, stream, rate, current: () => current, play, halt, broken, say, setMuted, songOf, showSong, showEarlier };
})();
