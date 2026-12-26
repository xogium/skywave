// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Run by webplay in a mount's public page: presses Play, and says what
// the player then plays and how it goes. Then it presses Play from here for
// the three oldest songs that the page lists, oldest first, then for the
// next song that begins, right as the page shows it, when no segment of
// it is complete yet. For each it says where in the rewind the song
// starts, where the player plays from once the page says that it plays
// the song, both in seconds, what the page says then, and what it says
// a moment later: a song that only just began plays so close to the live
// end that the player may have to wait for more of it, which the page
// says too, perhaps at once.
"use strict";

(async () => {
  const say = (line) => window.webkit.messageHandlers.say.postMessage(line);
  const pause = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
  const audio = document.querySelector("[data-audio]");
  const volume = document.querySelector("[data-volume]");
  const status = document.querySelector("[data-player-status]");
  audio.addEventListener("error", () => {
    say(`error code=${audio.error && audio.error.code} at=${audio.currentTime.toFixed(1)} message="${audio.error && audio.error.message}"`);
  });
  // shown is all that the status line said since it was last emptied, with
  // where the audio was and what time it was then. The page may say the
  // next thing too soon for a look at the line every so often to see both.
  let shown = [];
  new MutationObserver((changes) => {
    for (const node of changes.flatMap((c) => [...c.addedNodes])) {
      shown.push({ text: node.textContent, at: audio.currentTime, time: performance.now() });
    }
  }).observe(status, { childList: true });
  // The script of the page sets the volume from the slider.
  volume.value = 0;
  volume.dispatchEvent(new Event("input"));

  // starts returns where each song starts in the rewind, in seconds.
  const starts = async () => {
    const address = location.pathname.replace(/listen$/, "hls-rewind.m3u8");
    let res = await fetch(address);
    let text = await res.text();
    if (text.includes("#EXT-X-STREAM-INF")) {
      res = await fetch(new URL(text.split("\n").find((l) => l && !l.startsWith("#")), res.url));
      text = await res.text();
    }
    const found = {};
    let at = 0;
    for (const line of text.split("\n").filter((l) => l.startsWith("#EXTINF:"))) {
      const comma = line.indexOf(",");
      const song = line.slice(comma + 1);
      found[song] = found[song] === undefined ? at : found[song];
      at += Number(line.slice("#EXTINF:".length, comma));
    }
    return found;
  };

  const replay = async (item) => {
    const song = item.dataset.song;
    shown = [];
    item.querySelector("[data-replay]").click();
    const begun = () => shown.find((s) => /^Playing|not be played|stopped/.test(s.text));
    for (let waited = 0; !begun() && waited < 20000; waited += 50) {
      await pause(50);
    }
    const first = begun() || { text: status.textContent, at: audio.currentTime, time: performance.now() };
    // A player that does not stay where it was sent leaves soon after. One
    // that waits for more audio stays, though it plays less than the time
    // that goes by.
    await pause(1500);
    const moved = audio.currentTime - first.at;
    const got = first.at + Math.min(moved, 0) + Math.max(moved - (performance.now() - first.time) / 1000, 0);
    const want = (await starts())[song];
    say(`replay song="${song}" want=${want.toFixed(1)} got=${got.toFixed(1)} status="${first.text}" then="${status.textContent}"`);
  };

  document.querySelector("[data-play]").click();
  for (let waited = 0; !/^Playing|not be played|stopped/.test(status.textContent) && waited < 20000; waited += 50) {
    await pause(50);
  }
  const from = audio.currentTime;
  await pause(5000);
  say(`live address="${audio.getAttribute("src")}" played=${(audio.currentTime - from).toFixed(1)} status="${status.textContent}"`);

  const listed = () => [...document.querySelectorAll("[data-songs] li[data-song]")];
  for (const item of listed().slice(-3).reverse()) {
    await replay(item);
  }
  const newest = listed()[0].dataset.song;
  while (listed()[0].dataset.song === newest) {
    await pause(20);
  }
  await replay(listed()[0]);
  say("done");
})().catch((err) => {
  window.webkit.messageHandlers.say.postMessage("failed: " + err);
});
0;
