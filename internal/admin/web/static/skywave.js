// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Skywave web admin. Every page works without this script, except
// security keys and passkeys, which browsers offer only to scripts. It
// adds five things:
//
// - After an action, it moves focus to the notice saying what happened,
//   so that a screen reader reads it first.
// - On pages that offer it, a checkbox turns on quiet updates of the
//   figures every 10 seconds. Updates change only the text that
//   differs, leave alone any region that holds the keyboard focus, are
//   never announced, and stop when the session ends. The choice is
//   remembered in this browser.
// - The forms that add a security key or passkey and sign in with one
//   ask the browser for the key, send its answer to the server, and say
//   in a status line what happens.
// - On a station's public page, a Play/Stop button and a volume slider
//   replace the browser's own audio controls, the song, artist, album
//   and cover art follow the mount's metadata events, and the phone's
//   lock screen shows them. Stop drops the connection, so Play always
//   rejoins the live stream. Changes of song are not announced.
// - The list of songs on that page follows them too, shows the time of
//   day in the visitor's time zone, and grows to the whole song log in
//   place, so that what plays goes on.

// page holds what several parts of this script use to bring a page up to
// date with a newer copy of it.
const page = (() => {
  "use strict";

  // morphKeyed makes the children of cur those of next, matched by
  // their data-key, so that an item that stays is the same element
  // wherever it now is in the list, and keeps the focus and a screen
  // reader's place. An item that leaves stays while it has the focus.
  const morphKeyed = (cur, next) => {
    const old = new Map();
    for (const el of cur.children) {
      old.set(el.dataset.key, el);
    }
    let place = cur.firstElementChild;
    for (const el of Array.from(next.children)) {
      const kept = old.get(el.dataset.key);
      if (!kept) {
        cur.insertBefore(document.importNode(el, true), place);
        continue;
      }
      old.delete(el.dataset.key);
      if (kept === place) {
        place = place.nextElementSibling;
      } else {
        cur.insertBefore(kept, place);
      }
      morph(kept, el);
    }
    for (const el of old.values()) {
      if (!el.contains(document.activeElement)) {
        el.remove();
      }
    }
  };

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
      // What has the focus keeps the tabindex that lets it have it.
      const focused = attr.name === "tabindex" && cur === document.activeElement;
      if (!focused && !next.hasAttribute(attr.name)) {
        cur.removeAttribute(attr.name);
      }
    }
    for (const attr of Array.from(next.attributes)) {
      if (cur.getAttribute(attr.name) !== attr.value) {
        cur.setAttribute(attr.name, attr.value);
      }
    }
    if (cur.hasAttribute("data-keyed")) {
      morphKeyed(cur, next);
      return;
    }
    const a = Array.from(cur.childNodes);
    const b = Array.from(next.childNodes);
    if (a.length !== b.length) {
      cur.replaceChildren(...b.map((n) => document.importNode(n, true)));
      return;
    }
    a.forEach((n, i) => morph(n, b[i]));
  };

  // localTimes writes the times of day in root, which the server gives
  // in UTC, in the visitor's time zone.
  const localTimes = (root) => {
    for (const el of root.querySelectorAll("time[data-local]")) {
      const t = new Date(el.dateTime);
      if (!Number.isNaN(t.getTime())) {
        el.textContent = t.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
      }
    }
  };
  localTimes(document);

  // load fetches this page's newest copy from the server. It returns
  // the answer and, unless it is an error or another page, its document.
  const load = async () => {
    const res = await fetch(window.location.href, {
      credentials: "same-origin",
      cache: "no-store",
      headers: { Accept: "text/html" },
    });
    if (res.redirected || !res.ok) {
      return { res };
    }
    const doc = new DOMParser().parseFromString(await res.text(), "text/html");
    localTimes(doc);
    return { res, doc };
  };

  // update brings region up to date with doc.
  const update = (region, doc) => {
    const next = doc.querySelector('[data-refresh="' + region.dataset.refresh + '"]');
    if (next) {
      morph(region, next);
    }
  };

  return { load, update };
})();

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
        if (!region.hasAttribute("data-keyed") && region.contains(document.activeElement)) {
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

(() => {
  "use strict";

  const forms = document.querySelectorAll("[data-key-add], [data-key-step], [data-passkey]");
  if (forms.length === 0) {
    return;
  }
  const supported = window.PublicKeyCredential && navigator.credentials && window.fetch;

  // fromB64 and toB64 convert between ArrayBuffers and base64url
  // without padding, as the server writes binary fields.
  const fromB64 = (s) => {
    const b64 = s.replace(/-/g, "+").replace(/_/g, "/") + "===".slice((s.length + 3) % 4);
    const bin = atob(b64);
    const out = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) {
      out[i] = bin.charCodeAt(i);
    }
    return out.buffer;
  };
  const toB64 = (buf) => {
    const bytes = new Uint8Array(buf);
    let bin = "";
    for (const b of bytes) {
      bin += String.fromCharCode(b);
    }
    return btoa(bin).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
  };

  // decode turns the server's options into what navigator.credentials
  // takes.
  const decode = (options) => {
    const pk = options.publicKey;
    pk.challenge = fromB64(pk.challenge);
    if (pk.user) {
      pk.user.id = fromB64(pk.user.id);
    }
    for (const list of [pk.excludeCredentials, pk.allowCredentials]) {
      for (const c of list || []) {
        c.id = fromB64(c.id);
      }
    }
    return options;
  };

  // encode turns the browser's credential into JSON for the server.
  const encode = (cred) => {
    const r = cred.response;
    const response = { clientDataJSON: toB64(r.clientDataJSON) };
    if (r.attestationObject) {
      response.attestationObject = toB64(r.attestationObject);
      response.transports = r.getTransports ? r.getTransports() : [];
    }
    if (r.authenticatorData) {
      response.authenticatorData = toB64(r.authenticatorData);
      response.signature = toB64(r.signature);
      if (r.userHandle) {
        response.userHandle = toB64(r.userHandle);
      }
    }
    return {
      id: cred.id,
      rawId: toB64(cred.rawId),
      type: cred.type,
      authenticatorAttachment: cred.authenticatorAttachment || undefined,
      response,
      clientExtensionResults: cred.getClientExtensionResults ? cred.getClientExtensionResults() : {},
    };
  };

  // post sends body as JSON to path and returns the server's answer,
  // throwing its sentence when it refused.
  const post = async (path, body) => {
    const res = await fetch(path, {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    });
    let answer = {};
    try {
      answer = await res.json();
    } catch {
      throw new Error("The server's answer could not be read. Reload the page and try again.");
    }
    if (!res.ok) {
      throw new Error(answer.error || "The server refused the request. Reload the page and try again.");
    }
    return answer;
  };

  // why returns a sentence for an error the browser threw.
  const why = (err, creating) => {
    switch (err && err.name) {
      case "NotAllowedError":
        return "The key was not used, or the request was cancelled or took too long. Try again.";
      case "InvalidStateError":
        return creating ? "This key is already registered for your account." : "The key could not be used. Try another key.";
      case "SecurityError":
        return "The browser refused, because this page is not at the address the server expects for keys.";
      case "NotSupportedError":
        return "This browser or key does not support what was asked. Try another key.";
    }
    return err && err.message ? err.message : "Something went wrong. Reload the page and try again.";
  };

  for (const form of forms) {
    const status = form.querySelector("[data-key-status]");
    const button = form.querySelector("button[type=submit]");
    const say = (text, error) => {
      status.textContent = text;
      status.classList.toggle("error", Boolean(error));
    };
    if (!supported) {
      button.disabled = true;
      say("This browser cannot use security keys or passkeys.", true);
      continue;
    }
    form.addEventListener("submit", async (event) => {
      event.preventDefault();
      if (button.disabled) {
        return;
      }
      button.disabled = true;
      const creating = form.hasAttribute("data-key-add");
      try {
        let begin, finish, extra = {};
        if (creating) {
          const passkey = form.elements.kind.value === "passkey";
          const password = form.elements.password ? form.elements.password.value : "";
          extra.name = form.elements.name.value.trim();
          if (extra.name === "") {
            throw new Error("Give the key a name first.");
          }
          begin = await post("/admin/keys/begin", { password, passkey });
          finish = "/admin/keys/add";
        } else if (form.hasAttribute("data-key-step")) {
          begin = await post("/admin/sign-in/key/begin", {});
          finish = "/admin/sign-in/key";
        } else {
          begin = await post("/admin/sign-in/passkey/begin", {});
          finish = "/admin/sign-in/passkey";
          extra.next = form.elements.next.value;
        }
        say("Waiting for your key. Follow what your browser or key asks.");
        const options = decode(begin.options);
        let cred;
        try {
          cred = creating ? await navigator.credentials.create(options) : await navigator.credentials.get(options);
        } catch (err) {
          throw new Error(why(err, creating));
        }
        if (!cred) {
          throw new Error("No key was used. Try again.");
        }
        say("Checking the key.");
        const done = await post(finish, Object.assign({ ceremony: begin.ceremony, credential: encode(cred) }, extra));
        say("Done. Opening the next page.");
        window.location.assign(done.next);
      } catch (err) {
        say(err.message || String(err), true);
        button.disabled = false;
      }
    });
  }
})();

(() => {
  "use strict";

  // Cover art that cannot be loaded is hidden rather than shown broken.
  for (const img of document.querySelectorAll("img.art")) {
    const broken = () => {
      img.dataset.broken = img.getAttribute("src") || "";
      img.hidden = true;
    };
    img.addEventListener("error", broken);
    if (img.complete && img.getAttribute("src") && img.naturalWidth === 0) {
      broken();
    }
  }

  const box = document.querySelector("[data-player]");
  if (!box) {
    return;
  }
  const audio = box.querySelector("[data-audio]");
  const controls = box.querySelector("[data-controls]");
  const button = box.querySelector("[data-play]");
  const volume = box.querySelector("[data-volume]");
  const status = box.querySelector("[data-player-status]");
  const song = box.querySelector("[data-song]");
  const artist = box.querySelector("[data-artist]");
  const album = box.querySelector("[data-album]");
  const art = box.querySelector("[data-art]");
  const stream = box.dataset.stream;
  const volumeKey = "skywave.volume";
  let playing = false;

  const say = (text, error) => {
    status.textContent = text;
    status.classList.toggle("error", Boolean(error));
  };

  // show sets the button for playing or stopped.
  const show = (on) => {
    playing = on;
    button.textContent = on ? "Stop" : "Play";
    button.classList.toggle("stop", on);
  };

  const start = () => {
    // A new address each time, so that no browser plays from a cache
    // and Play always joins the live stream where it is now.
    audio.src = stream + (stream.includes("?") ? "&" : "?") + "t=" + Date.now();
    show(true);
    say("Connecting.");
    const p = audio.play();
    if (p && p.catch) {
      p.catch((err) => {
        show(false);
        say(err && err.name === "NotAllowedError"
          ? "The browser did not allow playing. Press Play again."
          : "The stream could not be played. Open the stream address in another player.", true);
      });
    }
  };

  const stop = () => {
    audio.pause();
    audio.removeAttribute("src");
    audio.load();
    show(false);
    say("Stopped.");
  };

  audio.controls = false;
  audio.removeAttribute("src");
  controls.hidden = false;
  button.addEventListener("click", () => (playing ? stop() : start()));
  audio.addEventListener("playing", () => say("Playing."));
  audio.addEventListener("waiting", () => {
    if (playing) {
      say("Waiting for the stream.");
    }
  });
  audio.addEventListener("error", () => {
    if (playing) {
      show(false);
      say("The stream stopped. Press Play to try again.", true);
    }
  });

  try {
    const saved = window.localStorage.getItem(volumeKey);
    if (saved !== null && saved !== "" && !Number.isNaN(Number(saved))) {
      volume.value = saved;
    }
  } catch (err) {
    // Storage may be disabled; the slider then starts full.
  }
  const setVolume = () => {
    audio.volume = Math.min(1, Math.max(0, Number(volume.value) / 100));
    volume.setAttribute("aria-valuetext", volume.value + " percent");
  };
  setVolume();
  volume.addEventListener("input", () => {
    setVolume();
    try {
      window.localStorage.setItem(volumeKey, volume.value);
    } catch (err) {
      // Nothing to do.
    }
  });

  const set = (el, text) => {
    el.textContent = text || "";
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
      navigator.mediaSession.setActionHandler("play", () => { if (!playing) { start(); } });
      navigator.mediaSession.setActionHandler("pause", () => { if (playing) { stop(); } });
      navigator.mediaSession.setActionHandler("stop", () => { if (playing) { stop(); } });
    } catch (err) {
      // An action this browser does not know.
    }
  }
  lockScreen(song.textContent, artist.textContent, album.textContent, art.hidden ? "" : art.src);

  if (!window.EventSource) {
    return;
  }
  const events = new EventSource(box.dataset.metadata);
  events.onmessage = (event) => {
    document.dispatchEvent(new CustomEvent("skywave:metadata"));
    let data;
    try {
      data = JSON.parse(event.data);
    } catch (err) {
      return;
    }
    const ext = data.metadata_ext || {};
    const title = ext.title || data.metadata || "No title yet";
    song.textContent = title;
    set(artist, ext.title ? ext.artist : "");
    set(album, ext.album);
    if (ext.artwork_url) {
      if (art.getAttribute("src") !== ext.artwork_url) {
        art.src = ext.artwork_url;
      }
      art.hidden = art.dataset.broken === ext.artwork_url;
    } else {
      art.hidden = true;
      art.removeAttribute("src");
    }
    lockScreen(title, ext.title ? ext.artist : "", ext.album, ext.artwork_url);
  };
})();

(() => {
  "use strict";

  const box = document.querySelector("[data-songs]");
  if (!box || !window.fetch || !window.DOMParser) {
    return;
  }
  const region = box.querySelector("[data-refresh]");
  let timer = 0;

  const refresh = async () => {
    const { doc } = await page.load();
    if (doc) {
      page.update(region, doc);
    }
  };

  // The whole log replaces the newest songs in place, since following
  // the link would stop the player. The focus, which was on the link,
  // goes to the first song that was not listed before.
  region.addEventListener("click", async (event) => {
    const link = event.target.closest("[data-more]");
    if (!link || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) {
      return;
    }
    event.preventDefault();
    const listed = region.querySelectorAll("li").length;
    window.history.replaceState(null, "", link.href);
    try {
      await refresh();
    } catch (err) {
      window.location.assign(link.href);
      return;
    }
    const first = region.querySelectorAll("li")[listed];
    if (first) {
      first.setAttribute("tabindex", "-1");
      first.focus();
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
