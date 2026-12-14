// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Run by webplay in a mount's public page: presses Play from here for
// each song that the page lists but the newest two, oldest first, and
// says where in the rewind the song starts, where the player plays from
// after the page says that it plays the song, both in seconds, and what
// the page says. Songs at the live end are left out, since a player that
// went there instead would be too close to tell.
"use strict";

(async () => {
  const say = (line) => window.webkit.messageHandlers.say.postMessage(line);
  const pause = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
  const audio = document.querySelector("[data-audio]");
  const volume = document.querySelector("[data-volume]");
  const status = document.querySelector("[data-player-status]");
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

  const items = [...document.querySelectorAll("[data-songs] li[data-song]")].slice(2).reverse();
  for (const item of items) {
    const song = item.dataset.song;
    const want = (await starts())[song];
    item.querySelector("[data-replay]").click();
    for (let waited = 0; !/^Playing|not be played|stopped/.test(status.textContent) && waited < 20000; waited += 50) {
      await pause(50);
    }
    const ready = performance.now();
    // A player that does not stay where it was sent leaves soon after.
    await pause(1500);
    const got = audio.currentTime - (performance.now() - ready) / 1000;
    say(`replay song="${song}" want=${want.toFixed(1)} got=${got.toFixed(1)} status="${status.textContent}"`);
  }
  say("done");
})().catch((err) => {
  window.webkit.messageHandlers.say.postMessage("failed: " + err);
});
0;
