// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Run by webplay in a mount's public page, which it leaves open while
// songs change: waits until songs that left the newest 10 the page lists
// also left the rewind, then until none of the songs that ended long
// before still offers to be played. It says how many such songs the page
// lists and how many offer audio, each second, then "done", or "failed"
// once the time given to it is over. Before that, it puts the focus on
// the button of the oldest song that offers audio, which must give way,
// once that song is gone, to what says so, which then has the focus.
"use strict";

(async () => {
  const say = (line) => window.webkit.messageHandlers.say.postMessage(line);
  const pause = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
  // goneAfter is how long, in milliseconds, after a song ended that the
  // page must no longer offer it: the rewind of 1 minute, the minute the
  // page may wait before it updates songs that left the newest 10, and
  // some slack for the moment it waits after a change of song.
  const goneAfter = 130000;
  const deadline = Date.now() + 210000;

  const offering = [...document.querySelectorAll("[data-songs] li[data-key]")].filter((item) => item.querySelector("[data-replay]"));
  const watched = offering[offering.length - 1];
  if (!watched) {
    say("failed: no song offers audio");
    return;
  }
  watched.querySelector("[data-replay]").focus();
  if (document.activeElement !== watched.querySelector("[data-replay]")) {
    say("failed: the button of " + watched.dataset.song + " did not take the focus");
    return;
  }

  for (;;) {
    const items = [...document.querySelectorAll("[data-songs] li[data-key]")];
    // A song ended when the song listed before it, the next one, began.
    const old = items.filter((item, i) => i > 0 && Date.now() - Number(items[i - 1].dataset.key) > goneAfter);
    const kept = old.filter((item) => items.indexOf(item) >= 10);
    const offered = old.filter((item) => item.querySelector("[data-replay]"));
    const focused = watched.contains(document.activeElement) && document.activeElement.matches("[data-replay-gone]");
    say(`listed=${items.length} old=${old.length} kept=${kept.length} offered=${offered.length} focused=${focused}`);
    if (kept.length >= 3 && offered.length === 0 && focused) {
      say("done");
      return;
    }
    if (Date.now() > deadline) {
      say("failed: " + offered.map((item) => item.dataset.song).join(", ") + " still offered");
      return;
    }
    await pause(1000);
  }
})().catch((err) => {
  window.webkit.messageHandlers.say.postMessage("failed: " + err);
});
0;
