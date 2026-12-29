// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// This part keeps the list of songs on a station's public page up to
// date. The list follows the mount's metadata events, shows the time of
// day in the visitor's time zone, and grows to the whole song log in
// place, so that what plays goes on. Songs that leave the newest 10 stay
// listed, and their buttons are brought up to date with the rest of the
// list, at most once a minute, and at once after a replay that failed.
(() => {
  "use strict";

  const box = document.querySelector("[data-songs]");
  if (!box || !window.fetch || !window.DOMParser) {
    return;
  }
  const region = box.querySelector("[data-refresh]");
  let timer = 0;

  // keptEvery is how often, at most, in milliseconds, the songs that the
  // list keeps beyond the server's copy are brought up to date, and
  // keptAt when they last were.
  const keptEvery = 60000;
  let keptAt = 0;
  // lost holds the songs whose replay found that the rewind has dropped
  // them.
  const lost = new WeakSet();

  // updateKept brings up to date the songs that the list keeps although
  // doc, the server's copy of the page, no longer lists them, so that
  // they stop offering audio that the rewind has dropped. It loads the
  // whole song log for them, unless it did less than keptEvery ago.
  const updateKept = async (doc) => {
    const next = doc.querySelector('[data-refresh="songs"]');
    if (!next) {
      return;
    }
    const listed = new Set(Array.from(next.querySelectorAll("li"), (item) => item.dataset.key));
    const kept = Array.from(region.querySelectorAll("li")).filter((item) => !listed.has(item.dataset.key));
    if (kept.length === 0 || Date.now() - keptAt < keptEvery) {
      return;
    }
    keptAt = Date.now();
    const address = new URL(window.location.href);
    address.searchParams.set("songs", "all");
    const { doc: all } = await page.load(address.href);
    if (!all) {
      return;
    }
    const fresh = new Map(Array.from(all.querySelectorAll('[data-refresh="songs"] li'), (item) => [item.dataset.key, item]));
    for (const item of kept) {
      const same = fresh.get(item.dataset.key);
      if (same && item.isConnected) {
        page.morph(item, same);
      } else if (lost.has(item) && item.querySelector("[data-replay]") && !item.querySelector("[data-replay-gone]")) {
        // The song log has dropped it too, as after a restart of the
        // server, so the server's copy does not say it.
        const gone = document.createElement("p");
        gone.className = "hint";
        gone.dataset.key = "gone";
        gone.dataset.replayGone = "";
        gone.textContent = "Audio no longer available";
        item.append(gone);
      }
    }
    dropGone();
  };

  // dropGone removes the button of a song that the rewind no longer
  // holds, which an update leaves while it has the focus. The focus goes
  // to what says that the audio is gone, so that a screen reader reads
  // that rather than losing its place.
  const dropGone = () => {
    for (const gone of region.querySelectorAll("li [data-replay-gone]")) {
      const button = gone.parentElement.querySelector("[data-replay]");
      if (!button) {
        continue;
      }
      if (button.contains(document.activeElement)) {
        gone.setAttribute("tabindex", "-1");
        gone.focus();
      }
      button.remove();
    }
  };

  region.addEventListener("skywave:updated", (event) => {
    dropGone();
    updateKept(event.detail).catch(() => {});
  });

  // refresh brings the list up to date, and reports whether it could.
  const refresh = async () => {
    const { doc } = await page.load();
    if (doc) {
      page.update(region, doc);
    }
    return Boolean(doc);
  };

  // A replay that failed may have been offered by a song that the list
  // shows from an older copy, so the whole list is brought up to date.
  document.addEventListener("skywave:replay-failed", (event) => {
    if (event.detail) {
      lost.add(event.detail);
    }
    window.clearTimeout(timer);
    keptAt = 0;
    refresh().catch(() => {});
  });

  // The whole log replaces the newest songs in place, since following
  // the link would stop the player. The focus goes from the link, which
  // is removed, to the first song that was not listed before; when it has
  // moved on while the log loaded, it stays where it is. When the server
  // does not give the log, the link stays, and a text next to it says so.
  region.addEventListener("click", async (event) => {
    const link = event.target.closest("[data-more]");
    if (!link || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) {
      return;
    }
    event.preventDefault();
    const listed = new Set(region.querySelectorAll("li"));
    const before = window.location.href;
    const note = link.parentElement.querySelector("[role=status]") || document.createElement("span");
    if (!note.isConnected) {
      note.setAttribute("role", "status");
      link.after(" ", note);
    }
    note.textContent = "";
    window.history.replaceState(null, "", link.href);
    link.focus(); // Safari does not focus a link that is clicked.
    if (!(await refresh().catch(() => false))) {
      window.history.replaceState(null, "", before);
      note.textContent = "The songs could not be loaded. Try again in a moment.";
      return;
    }
    // The list may have grown to all the songs already.
    const items = Array.from(region.querySelectorAll("li"));
    const first = items.find((item) => !listed.has(item)) || items.pop();
    if (first) {
      if (document.activeElement === link) {
        first.setAttribute("tabindex", "-1");
        first.focus();
      }
      link.parentElement.remove();
    }
  });

  // Each change of the metadata updates the list, after a moment chosen
  // at random so that the station's listeners do not all ask at once.
  // The first event says what plays already, which the page shows.
  let first = true;
  document.addEventListener("skywave:metadata", () => {
    if (first) {
      first = false;
      return;
    }
    window.clearTimeout(timer);
    timer = window.setTimeout(() => refresh().catch(() => {}), 500 + Math.random() * 2500);
  });
})();
