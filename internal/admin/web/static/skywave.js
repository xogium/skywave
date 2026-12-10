// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Skywave web admin. Every page works without this script; it only
// adds two things:
//
// - After an action, it moves focus to the notice saying what happened,
//   so that a screen reader reads it first.
// - On pages that offer it, a checkbox turns on quiet updates of the
//   figures every 10 seconds. Updates change only the text that
//   differs, leave alone any region that holds the keyboard focus, are
//   never announced, and stop when the session ends. The choice is
//   remembered in this browser.

(() => {
  "use strict";

  const notice = document.querySelector("[data-notice]");
  if (notice) {
    notice.setAttribute("tabindex", "-1");
    notice.focus();
  }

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

  // morph makes the node cur look like next, changing as little as it
  // can so that a screen reader's place on the page is kept.
  const morph = (cur, next) => {
    if (cur.nodeType !== next.nodeType || cur.nodeName !== next.nodeName) {
      cur.replaceWith(document.importNode(next, true));
      return;
    }
    if (cur.nodeType === Node.TEXT_NODE) {
      if (cur.data !== next.data) {
        cur.data = next.data;
      }
      return;
    }
    if (cur.nodeType !== Node.ELEMENT_NODE) {
      return;
    }
    for (const attr of Array.from(cur.attributes)) {
      if (!next.hasAttribute(attr.name)) {
        cur.removeAttribute(attr.name);
      }
    }
    for (const attr of Array.from(next.attributes)) {
      if (cur.getAttribute(attr.name) !== attr.value) {
        cur.setAttribute(attr.name, attr.value);
      }
    }
    const a = Array.from(cur.childNodes);
    const b = Array.from(next.childNodes);
    if (a.length !== b.length) {
      cur.replaceChildren(...b.map((n) => document.importNode(n, true)));
      return;
    }
    a.forEach((n, i) => morph(n, b[i]));
  };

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
      const res = await fetch(window.location.href, {
        credentials: "same-origin",
        cache: "no-store",
        headers: { Accept: "text/html" },
      });
      if (res.redirected || !res.ok) {
        stop(res.redirected
          ? "Updates stopped because your session ended. Reload the page to sign in again."
          : "Updates stopped because the server answered with an error. Reload the page to try again.");
        return;
      }
      const doc = new DOMParser().parseFromString(await res.text(), "text/html");
      for (const region of document.querySelectorAll("[data-refresh]")) {
        if (region.contains(document.activeElement)) {
          continue;
        }
        const next = doc.querySelector('[data-refresh="' + region.dataset.refresh + '"]');
        if (next) {
          morph(region, next);
        }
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
