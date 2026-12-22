// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// This part serves the web admin's pages, which all work without it:
//
// - After an action, it moves focus to the notice saying what happened,
//   so that a screen reader reads it first.
// - On pages that offer it, a checkbox turns on quiet updates of the
//   figures every 10 seconds. Updates change only what differs, in
//   place, leave alone any region that holds the keyboard focus, are
//   never announced, and stop when the session ends. The choice is
//   remembered in this browser.
(() => {
  "use strict";

  // The focus goes to the notice's first paragraph, not to the notice:
  // Safari exposes a focused div as a group, which VoiceOver reads twice
  // and ends twice. The rest of the notice follows in reading order.
  const notice = document.querySelector("[data-notice]");
  if (notice) {
    const target = notice.matches("p") ? notice : notice.querySelector("p") || notice;
    target.setAttribute("tabindex", "-1");
    target.focus();
  }

  // A link to a place on the same page, such as one from a form's list
  // of errors to the field at fault, moves the focus there. Safari only
  // scrolls, and leaves the focus, and so Tab and VoiceOver, on the link.
  document.addEventListener("click", (event) => {
    const link = event.target.closest('a[href^="#"]');
    if (!link || event.defaultPrevented || link.hash.length < 2) {
      return;
    }
    const place = document.getElementById(decodeURIComponent(link.hash.slice(1)));
    if (!place) {
      return;
    }
    if (!place.matches("a[href], button, input, select, textarea, [tabindex]")) {
      place.setAttribute("tabindex", "-1");
    }
    place.focus();
  });

  const box = document.getElementById("refresh");
  if (!box || !window.fetch || !window.DOMParser) {
    return;
  }
  const input = document.getElementById("refresh-on");
  const state = document.getElementById("refresh-state");
  const key = "skywave.refresh";
  const every = 10000;
  let timer = 0;
  let busy = false;

  const stop = (message) => {
    window.clearInterval(timer);
    timer = 0;
    if (message) {
      input.checked = false;
      state.textContent = message;
    }
  };

  const update = async () => {
    if (busy || document.hidden) {
      return;
    }
    busy = true;
    try {
      const { res, doc } = await page.load();
      if (!doc) {
        stop(res.redirected
          ? "Updates stopped because your session ended. Reload the page to sign in again."
          : "Updates stopped because the server answered with an error. Reload the page to try again.");
        return;
      }
      for (const region of document.querySelectorAll("[data-refresh]")) {
        if (!region.hasAttribute("data-live") && region.contains(document.activeElement)) {
          continue;
        }
        page.update(region, doc);
      }
    } catch (err) {
      // A network failure: try again at the next tick.
    } finally {
      busy = false;
    }
  };

  const start = () => {
    state.textContent = "";
    if (!timer) {
      timer = window.setInterval(update, every);
    }
  };

  const remember = (on) => {
    try {
      window.localStorage.setItem(key, on ? "on" : "off");
    } catch (err) {
      // Storage may be disabled; the choice then lasts for this page.
    }
  };

  input.addEventListener("change", () => {
    remember(input.checked);
    if (input.checked) {
      start();
    } else {
      stop("");
    }
  });

  try {
    input.checked = window.localStorage.getItem(key) === "on";
  } catch (err) {
    input.checked = false;
  }
  box.hidden = false;
  if (input.checked) {
    start();
  }
})();
