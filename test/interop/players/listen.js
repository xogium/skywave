// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Run by TestReplayBrowser in a mount's public page, in a browser that
// plays HLS through Media Source: presses Play, and waits for the live
// stream to reach its next song. Then it presses Play from here for two
// earlier songs, then lets the second play on into a song that began
// after that, whose audio the page had to load while it played. Each
// time, it reports what the page says and the frequency of the tone that
// is heard, a few seconds into the song.
"use strict";

window.addEventListener("load", async () => {
  const report = { Browser: navigator.userAgent, Live: {}, Heard: [], Statuses: [], Error: "" };
  const pause = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
  const audio = document.querySelector("[data-audio]");
  const status = document.querySelector("[data-player-status]");
  const playing = document.querySelector("[data-song]");
  // step is what the script does now, and context plays the audio.
  let step = "starting";
  let context;
  const until = async (what, seconds, done) => {
    step = "waiting for " + what;
    for (const from = performance.now(); !done(); await pause(50)) {
      if (performance.now() - from > seconds * 1000) {
        throw new Error(`waited ${seconds} s for ${what}`);
      }
    }
  };
  audio.addEventListener("error", () => {
    if (audio.getAttribute("src")) {
      report.Statuses.push(`error ${audio.error && audio.error.code}: ${audio.error && audio.error.message}`);
    }
  });
  new MutationObserver(() => report.Statuses.push(status.textContent)).observe(status, { childList: true });

  const run = async () => {
    // What the audio element plays goes to analyser, and on to the
    // machine's output, which sets the pace. It is made far too quiet to
    // hear, but not silent: after 30 seconds of silence, Chrome leaves the
    // output for a timer, which runs at a third of the speed on some
    // virtual machines.
    step = "starting Web Audio";
    context = new AudioContext();
    const analyser = new AnalyserNode(context, { fftSize: 16384 });
    context.createMediaElementSource(audio).connect(analyser).connect(new GainNode(context, { gain: 0.00001 })).connect(context.destination);
    await context.resume();
    // tone returns the frequency of what is heard, from how often it
    // rises through 0, or 0 when that is next to nothing.
    const tone = () => {
      const samples = new Float32Array(analyser.fftSize);
      analyser.getFloatTimeDomainData(samples);
      if (Math.max(...samples) < 0.01) {
        return 0;
      }
      const rises = [];
      for (let i = 1; i < samples.length; i++) {
        if (samples[i - 1] < 0 && samples[i] >= 0) {
          rises.push(i - samples[i] / (samples[i] - samples[i - 1]));
        }
      }
      return rises.length < 2 ? 0 : (rises.length - 1) * context.sampleRate / (rises[rises.length - 1] - rises[0]);
    };
    // hear reports on what plays seconds after the audio's time from:
    // past the middle of a song of 8 seconds, as its tone may come late
    // from a source on a slow machine.
    const hear = async (asked, from, seconds) => {
      await until(`${seconds} s of ${asked}`, seconds + 15, () => audio.currentTime >= from + seconds);
      report.Heard.push({ Asked: asked, Shown: playing.textContent, Status: status.textContent, Tone: tone() });
    };
    // number is the number at the end of a song's name or title.
    const number = (song) => Number(/\d+$/.exec(song));
    const listed = () => [...document.querySelectorAll("[data-songs] li[data-song]")];
    const replay = async (item) => {
      const song = item.dataset.song;
      item.querySelector("[data-replay]").click();
      await until(`the replay of ${song}`, 20, () => /^Playing from|not be played|stopped/.test(status.textContent));
      await hear(song, 0, 5);
    };

    document.querySelector("[data-play]").click();
    await until("the live stream", 20, () => /^Playing\.$|not be played|stopped/.test(status.textContent));
    // By then the page shows the song that is heard, not the one on air.
    await until("2 s of the live stream", 20, () => audio.currentTime >= 2);
    const before = playing.textContent;
    await until("its next song", 30, () => playing.textContent !== before);
    const began = audio.currentTime;
    await until("5 s of it", 20, () => audio.currentTime >= began + 5);
    report.Live = { Asked: audio.getAttribute("src"), Shown: playing.textContent, Status: status.textContent, Tone: tone() };

    await replay(listed().pop());
    // The list has grown meanwhile. From the song that ended last, the
    // next to begin is not far, however slow the browser was.
    await replay(listed()[1]);
    // The page loaded the whole rewind before this, so a song that has
    // not begun yet can only come from what it loads from now on.
    const newest = number(listed()[0].dataset.song);
    // A replay that has given up shows the song of the live stream.
    await until("a song that began meanwhile", 60, () => !audio.paused && number(playing.textContent) > newest);
    await hear(playing.textContent, audio.currentTime, 5);
  };

  // A browser that stops anywhere still reports how far it got.
  const late = pause(100000).then(() => {
    throw new Error("not done after 100 s, while " + step);
  });
  try {
    await Promise.race([run(), late]);
  } catch (err) {
    const { buffered, currentTime, readyState, paused } = audio;
    const end = buffered.length ? buffered.end(buffered.length - 1) : 0;
    report.Error = `${err}; the audio is at ${currentTime} s of ${end} s, in state ${readyState}${paused ? ", paused" : ""}, ` +
      `Web Audio is ${context && context.state} at ${context && context.currentTime} s, the page shows ${playing.textContent}, ` +
      `and its list begins with ${document.querySelector("[data-songs] li[data-song]")?.dataset.song}`;
  }
  await fetch("/test/report", { method: "POST", body: JSON.stringify(report) });
});
