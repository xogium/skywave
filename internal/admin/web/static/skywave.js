// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Skywave web admin. Every page works without this script, except
// security keys and passkeys, which browsers offer only to scripts. It
// adds six things:
//
// - After an action, it moves focus to the notice saying what happened,
//   so that a screen reader reads it first.
// - On pages that offer it, a checkbox turns on quiet updates of the
//   figures every 10 seconds. Updates change only what differs, in
//   place, leave alone any region that holds the keyboard focus, are
//   never announced, and stop when the session ends. The choice is
//   remembered in this browser.
// - The forms that add a security key or passkey, confirm one before
//   another second step is added, and sign in with one ask the browser
//   for the key, send its answer to the server, and say in a status
//   line what happens.
// - On a station's public page, a Play/Stop button and a volume slider
//   replace the browser's own audio controls, the song, artist, album
//   and cover art follow the mount's metadata events, and the phone's
//   lock screen shows them. Stop drops the connection, so Play always
//   rejoins the live stream. Changes of song are not announced. Where
//   the browser leaves the volume alone, as on iPhones, decoded.js
//   plays MP3 and AAC instead of the audio element.
// - On a mount with an HLS rewind, each song of the list on that page
//   that the rewind holds gets a button that plays from its start, or
//   from what is left of it, and the player one that goes back to the
//   live stream.
// - The list of songs on that page follows them too, shows the time of
//   day in the visitor's time zone, and grows to the whole song log in
//   place, so that what plays goes on. Songs that leave the newest 10
//   stay listed, and their buttons are brought up to date with the rest
//   of the list, at most once a minute, and at once after a replay that
//   failed.

// page holds what several parts of this script use to bring a page up to
// date with a newer copy of it.
const page = (() => {
  "use strict";

  // setText makes text the text of el by changing the text node it has,
  // because a screen reader loses its place on a node that is replaced.
  const setText = (el, text) => {
    const node = el.firstChild;
    if (!node || node !== el.lastChild || node.nodeType !== Node.TEXT_NODE) {
      el.textContent = text;
    } else if (node.data !== text) {
      node.data = text;
    }
  };

  // nameOf returns what tells a node from the others beside it: its
  // kind, with its data-key or, for a figure, its term.
  const nameOf = (node) => {
    if (node.nodeType !== Node.ELEMENT_NODE) {
      return node.nodeName;
    }
    const term = node.firstElementChild;
    return node.nodeName + " " + (node.dataset.key || (term && term.nodeName === "DT" ? term.textContent : ""));
  };

  // drop removes node, unless it has the focus.
  const drop = (node) => {
    if (!node.contains(document.activeElement)) {
      node.remove();
    }
  };

  // morphChildren makes the children of cur those of next. Each child
  // of next takes the first child of cur of its name that is left, so
  // that what stays is the same node; both list what they share in the
  // same order. What leaves the end of a list with data-keep stays, so
  // that a list that shows the newest items never drops one being read.
  const morphChildren = (cur, next) => {
    const old = Array.from(cur.childNodes);
    const places = new Map();
    old.forEach((node, i) => {
      const name = nameOf(node);
      if (places.has(name)) {
        places.get(name).push(i);
      } else {
        places.set(name, [i]);
      }
    });
    // taken counts, by name, the places that are passed already.
    const taken = new Map();
    let at = 0;
    for (const node of Array.from(next.childNodes)) {
      const name = nameOf(node);
      const same = places.get(name) || [];
      let k = taken.get(name) || 0;
      while (k < same.length && same[k] < at) {
        k++;
      }
      taken.set(name, k);
      // Text is told apart by its place alone, so it matches only here.
      if (k === same.length || (node.nodeType !== Node.ELEMENT_NODE && same[k] !== at)) {
        cur.insertBefore(document.importNode(node, true), old[at] || null);
        continue;
      }
      for (; at < same[k]; at++) {
        drop(old[at]);
      }
      morph(old[at], node);
      at++;
    }
    if (!cur.hasAttribute("data-keep")) {
      old.slice(at).forEach(drop);
    }
  };

  // morph makes the node cur look like next, a node of the same name,
  // changing as little as it can so that the focus and a screen
  // reader's place on the page are kept.
  const morph = (cur, next) => {
    if (cur.nodeType === Node.TEXT_NODE && cur.data !== next.data) {
      cur.data = next.data;
    }
    if (cur.nodeType !== Node.ELEMENT_NODE) {
      return;
    }
    // Cover art that could not be loaded stays hidden until there is
    // another: the same address gives no new error.
    const broken = cur.hasAttribute("data-broken") && cur.dataset.broken === next.getAttribute("src");
    for (const attr of Array.from(cur.attributes)) {
      // What has the focus keeps the tabindex that lets it have it.
      const focused = attr.name === "tabindex" && cur === document.activeElement;
      if (broken && (attr.name === "hidden" || attr.name === "data-broken")) {
        continue;
      }
      if (!focused && !next.hasAttribute(attr.name)) {
        cur.removeAttribute(attr.name);
      }
    }
    for (const attr of Array.from(next.attributes)) {
      if (cur.getAttribute(attr.name) !== attr.value) {
        cur.setAttribute(attr.name, attr.value);
      }
    }
    morphChildren(cur, next);
  };

  // localTimes writes the times of day in root, which the server gives
  // in UTC, in the visitor's time zone.
  const localTimes = (root) => {
    for (const el of root.querySelectorAll("time[data-local]")) {
      const t = new Date(el.dateTime);
      if (!Number.isNaN(t.getTime())) {
        setText(el, t.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" }));
      }
    }
  };
  localTimes(document);

  // load fetches the newest copy of this page, or of the page at
  // address, from the server. It returns the answer and, unless it is an
  // error or another page, its document.
  const load = async (address) => {
    const res = await fetch(address || window.location.href, {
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

  // update brings region up to date with doc, and then tells the region
  // with the event skywave:updated, whose detail is doc.
  const update = (region, doc) => {
    const next = doc.querySelector('[data-refresh="' + region.dataset.refresh + '"]');
    if (next) {
      morph(region, next);
      region.dispatchEvent(new CustomEvent("skywave:updated", { detail: doc }));
    }
  };

  return { load, update, morph, setText };
})();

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

(() => {
  "use strict";

  const forms = document.querySelectorAll("[data-key-add], [data-key-confirm], [data-key-step], [data-passkey]");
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
    // A disabled button would lose the focus, and with it the place of
    // whoever pressed it, so a busy one only says that it is.
    let busy = false;
    const setBusy = (on) => {
      busy = on;
      button.setAttribute("aria-disabled", String(on));
    };
    form.addEventListener("submit", async (event) => {
      event.preventDefault();
      if (busy) {
        return;
      }
      setBusy(true);
      const creating = form.hasAttribute("data-key-add");
      try {
        let begin, finish, extra = {};
        if (creating) {
          const passkey = form.elements.kind.value === "passkey";
          const password = form.elements.password ? form.elements.password.value : "";
          const code = form.elements.code ? form.elements.code.value : "";
          extra.name = form.elements.name.value.trim();
          if (extra.name === "") {
            throw new Error("Give the key a name first.");
          }
          begin = await post("/admin/keys/begin", { password, code, passkey });
          finish = "/admin/keys/add";
          if (form.elements.code) {
            form.elements.code.value = ""; // It works only once.
          }
        } else if (form.hasAttribute("data-key-confirm")) {
          begin = await post("/admin/keys/confirm/begin", {});
          finish = "/admin/keys/confirm";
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
        if (done.next) {
          window.location.assign(done.next);
        } else {
          window.location.reload();
        }
      } catch (err) {
        say(err.message || String(err), true);
        setBusy(false);
      }
    });
  }
})();

(() => {
  "use strict";

  // Cover art that cannot be loaded is hidden rather than shown broken,
  // also when an update of the page brought it.
  const broken = (img) => {
    img.dataset.broken = img.getAttribute("src") || "";
    img.hidden = true;
  };
  document.addEventListener("error", (event) => {
    if (event.target instanceof HTMLImageElement && event.target.matches(".art")) {
      broken(event.target);
    }
  }, true); // An image's error event does not bubble.
  for (const img of document.querySelectorAll("img.art")) {
    if (img.complete && img.getAttribute("src") && img.naturalWidth === 0) {
      broken(img);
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
  const volumeKey = "skywave.volume";
  const announceKey = "skywave.announce";
  let playing = false;
  // replay is the replay of an earlier song that is under way, or null
  // while the player is stopped or plays the live stream.
  let replay = null;
  // attempt numbers what the player was last asked to play, so that the
  // answer to an earlier request, which the browser refuses once it is
  // replaced, changes nothing. heard says whether the live stream has
  // been heard since Play was pressed.
  let attempt = 0;
  let heard = false;
  // rejoin is the timer that joins a cut live stream again.
  let rejoin = 0;
  // maxHeld is how much of the live stream, in seconds, decoded.js keeps
  // that it has not played.
  const maxHeld = 30;
  const pause = (ms) => new Promise((resolve) => window.setTimeout(resolve, ms));
  // stalls holds when the live stream ran out of sound within the last
  // steadyAfter milliseconds. slow says that the listener was told that
  // the connection may be too slow, which stays in the status line until
  // the stream has played that long without a stall, rather than change
  // at each of them. late and steady are the timers that say so and take
  // it back.
  const lateAfter = 15000;
  const steadyAfter = 60000;
  const tooManyStalls = 3;
  let stalls = [];
  let slow = false;
  let late = 0;
  let steady = 0;

  // muted is what the listener chose with Mute, and seeking says that a
  // replay looks for its place, which is not to be heard either.
  let muted = false;
  let seeking = false;
  // voice plays what decoded.js decodes, or is null while the browser's
  // own player does. dropped ends its download.
  let voice = null;
  let dropped = null;
  const setMuted = () => {
    audio.muted = muted || seeking;
    setLevel();
  };
  const loudness = () => Math.min(1, Math.max(0, Number(volume.value) / 100));
  const setLevel = () => decoded.setLevel(muted ? 0 : loudness());

  // say puts text in the status line, which screen readers announce; the
  // same text again would be announced again.
  const say = (text, error) => {
    if (status.textContent !== text) {
      status.textContent = text;
    }
    status.classList.toggle("error", Boolean(error));
  };

  // show sets the button for playing or stopped.
  const show = (on) => {
    playing = on;
    page.setText(button, on ? "Stop" : "Play");
    button.classList.toggle("stop", on);
  };

  // forgetStalls starts anew, for another stream or none.
  const forgetStalls = () => {
    window.clearTimeout(late);
    window.clearTimeout(steady);
    stalls = [];
    slow = false;
  };

  // tooSlow says that the live stream arrives too slowly to play.
  const tooSlow = () => {
    if (playing && !replay) {
      slow = true;
      say("Your connection may be too slow for this stream. Still trying.");
    }
  };

  // awaitSound says so when the live stream has not played for lateAfter.
  const awaitSound = () => {
    window.clearTimeout(late);
    window.clearTimeout(steady);
    late = window.setTimeout(tooSlow, lateAfter);
  };

  // lost says that the live stream cannot be played, or no longer.
  const lost = () => {
    attempt++;
    forgetStalls();
    endVoice();
    decoded.rest();
    show(false);
    say(heard
      ? "The stream stopped. Press Play to try again."
      : "The stream could not be played. Press Play to try again, or open the stream address in another player.", true);
  };

  // start plays the live stream from now on.
  const start = () => {
    window.clearTimeout(rejoin);
    endReplay();
    const mine = ++attempt;
    // A new address each time, so that no browser plays from a cache
    // and Play always joins the live stream where it is now.
    const address = stream + (stream.includes("?") ? "&" : "?") + "t=" + Date.now();
    show(true);
    say("Connecting.");
    forgetStalls();
    awaitSound();
    let p;
    if (decoded.plays(box.dataset.type)) {
      p = decoded.open(Number(box.dataset.rate));
      playDecoded(mine, address);
    } else {
      audio.src = address;
      p = audio.play();
    }
    if (p && p.catch) {
      p.catch((err) => {
        if (mine !== attempt) {
          return;
        }
        if (err && err.name === "NotAllowedError") {
          halt();
          say("The browser did not allow playing. Press Play again.", true);
          return;
        }
        lost();
      });
    }
  };

  // endVoice ends what decoded.js plays, and its download.
  const endVoice = () => {
    if (voice) {
      voice.stop();
      voice = null;
    }
    if (dropped) {
      dropped.abort();
      dropped = null;
    }
  };

  // playDecoded plays the live stream at address through decoded.js. A
  // stream that it cannot play after all is left to the browser.
  const playDecoded = async (mine, address) => {
    endVoice();
    dropped = new AbortController();
    const { signal } = dropped;
    const type = box.dataset.type;
    const undecodable = () => {
      if (mine === attempt) {
        endVoice();
        decoded.rest();
        decoded.refuse(type);
        start();
      }
    };
    try {
      const res = await fetch(address, { cache: "no-store", signal });
      if (mine !== attempt) {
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
      const playing = decoded.play(kind, { playing: onPlaying, waiting: onWaiting, ended: onEnded, error: undecodable });
      voice = playing;
      const reader = res.body.getReader();
      for (;;) {
        const { done, value } = await reader.read();
        if (mine !== attempt) {
          return;
        }
        if (done) {
          break;
        }
        try {
          playing.append(value);
        } catch (err) {
          undecodable();
          return;
        }
        // While the browser holds the sound, as during a phone call, no
        // more than this is kept for after.
        while (mine === attempt && playing.end() - playing.now() > maxHeld) {
          await pause(500);
        }
      }
      playing.finish();
    } catch (err) {
      if (mine !== attempt) {
        return;
      }
      if (voice) {
        voice.finish(); // What came before the cut is played.
      } else {
        onError();
      }
    }
  };

  // halt stops the audio and drops its connection.
  const halt = () => {
    window.clearTimeout(rejoin);
    forgetStalls();
    attempt++;
    endVoice();
    decoded.rest();
    audio.pause();
    audio.removeAttribute("src");
    audio.load();
    show(false);
  };

  const stop = () => {
    endReplay();
    halt();
    say("Stopped.");
  };

  audio.controls = false;
  audio.removeAttribute("src");
  controls.hidden = false;
  button.addEventListener("click", () => {
    if (playing) {
      stop();
      return;
    }
    heard = false;
    start();
  });
  back.addEventListener("click", () => {
    button.focus();
    heard = false;
    start();
  });
  const onPlaying = () => {
    if (!replay) {
      heard = true;
      window.clearTimeout(late);
      if (!slow) {
        say("Playing.");
        return;
      }
      window.clearTimeout(steady);
      steady = window.setTimeout(() => {
        forgetStalls();
        say("Playing.");
      }, steadyAfter);
    } else if (replay.ready) {
      window.clearTimeout(replay.waiting);
      say(replay.message);
    }
  };
  const onWaiting = () => {
    if (replay && !replay.ready) {
      return;
    }
    if (playing && !slow) {
      say("Waiting for the stream.");
    }
    if (playing && !replay) {
      awaitSound();
      if (heard) {
        const now = Date.now();
        stalls = stalls.filter((at) => now - at < steadyAfter).concat(now);
        if (stalls.length >= tooManyStalls) {
          tooSlow();
        }
      }
    }
    if (replay) {
      const mine = replay;
      mine.message = "Playing from earlier.";
      window.clearTimeout(mine.waiting);
      mine.waiting = window.setTimeout(() => failed(mine), giveUpAfter);
    }
  };
  // A live stream has no end: one that ends was cut, as when the
  // server restarts. The player joins it again once, after 3 seconds
  // that let the server and the station come back, and says that it
  // stopped when it is cut again within 10 seconds, rather than show
  // Stop while nothing plays.
  let rejoined = 0;
  const onEnded = () => {
    if (!playing || replay) {
      return;
    }
    if (Date.now() - rejoined > 10000) {
      say("The stream was cut. Connecting again.");
      rejoin = window.setTimeout(() => {
        rejoined = Date.now();
        if (playing) {
          start();
        }
      }, 3000);
      return;
    }
    halt();
    say("The stream stopped. Press Play to try again.", true);
  };
  const onError = () => {
    if (playing) {
      heard = heard || replay !== null;
      endReplay();
      lost();
    }
  };
  audio.addEventListener("playing", onPlaying);
  audio.addEventListener("waiting", onWaiting);
  audio.addEventListener("ended", onEnded);
  audio.addEventListener("error", onError);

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
    if (!playing || replay || choice.value === "off") {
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
      navigator.mediaSession.setActionHandler("play", () => { if (!playing) { button.click(); } });
      navigator.mediaSession.setActionHandler("pause", () => { if (playing) { stop(); } });
      navigator.mediaSession.setActionHandler("stop", () => { if (playing) { stop(); } });
    } catch (err) {
      // An action this browser does not know.
    }
  }

  // showSong says which song plays, with the cover art at cover.
  const showSong = ({ title, by, from, cover }) => {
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

  // live is the song the live stream plays, also during a replay.
  let live = {
    title: song.textContent,
    by: artist.textContent,
    from: album.textContent,
    cover: art.getAttribute("src"),
  };
  lockScreen(live.title, live.by, live.from, live.cover);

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
      const before = live;
      live = songOf(data.metadata, data.metadata_ext || {});
      if (!replay) {
        showSong(live);
      }
      if (live.title !== before.title || live.by !== before.by) {
        announce(live);
      }
    };
    listen();
  }

  // Replay plays the mount's HLS rewind from the start of an earlier
  // song. WebKit's browsers play it with their own HLS player, which
  // can seek in it. For the others, which cannot, this script loads the
  // segments and gives them to the browser through Media Source
  // Extensions, in MP4 when the browser does not take MP3 or AAC
  // without it, as Firefox may not. What decoded.js plays goes to it
  // instead.

  const list = document.querySelector("[data-songs]");
  const region = list && list.querySelector("[data-rewind]");
  const hlsType = "application/vnd.apple.mpegurl";
  const seeks = "getStartDate" in audio && audio.canPlayType(hlsType) !== "";
  // aheadSeconds is how much audio is loaded before it is played, and
  // behindSeconds how much is kept after.
  const aheadSeconds = 30;
  const behindSeconds = 30;
  // songSlack is how far apart, in milliseconds, the song log and the
  // playlist may date the start of the same song before the playlist is
  // taken to have only its end.
  const songSlack = 10000;
  // giveUpAfter is how long, in milliseconds, a replay that has run out
  // of audio waits for more, such as from a source that reconnects.
  const giveUpAfter = 30000;

  // sourceFor returns how this browser's Media Source Extensions play
  // segments of type, or null when they do not: the type they know it
  // by, and how to make each segment what that type says.
  const sourceFor = (type) => {
    if (!window.MediaSource || !type) {
      return null;
    }
    const plays = (t) => window.MediaSource.isTypeSupported(t);
    const known = [type, type.toLowerCase()].find(plays);
    if (known) {
      return { type: known, pack: (segment) => segment };
    }
    const packed = mp4.types[type];
    return packed && plays(packed) ? { type: packed, pack: mp4.packer(type) } : null;
  };

  // endReplay ends the replay under way, if any, and shows the song of
  // the live stream again.
  const endReplay = () => {
    if (!replay) {
      return;
    }
    window.clearTimeout(replay.waiting);
    if (replay.object) {
      URL.revokeObjectURL(replay.object);
    }
    replay = null;
    seeking = false;
    setMuted();
    back.hidden = true;
    page.setText(label, "Now playing");
    showSong(live);
  };

  // loadPlaylist loads the media playlist at url, or the one that the
  // multivariant playlist at url names. It returns the playlist's
  // address, its target duration in seconds and its segments; with
  // newest, those may be only the latest of them.
  const loadPlaylist = async (url, newest) => {
    const address = new URL(url, window.location.href);
    if (newest) {
      address.searchParams.set("_HLS_skip", "YES");
    }
    const res = await fetch(address, { cache: "no-store" });
    if (!res.ok) {
      throw new Error("The playlist was answered with status " + res.status + ".");
    }
    const lines = (await res.text()).split("\n");
    if (lines.some((l) => l.startsWith("#EXT-X-STREAM-INF:"))) {
      return loadPlaylist(new URL(lines.find((l) => l && !l.startsWith("#")), res.url).href, newest);
    }
    const out = { url: res.url, target: 4, segments: [] };
    let seq = 0;
    let next = {};
    let init = "";
    for (const l of lines) {
      const colon = l.indexOf(":");
      const value = l.slice(colon + 1);
      switch (l.startsWith("#") ? l.slice(0, colon) : "") {
        case "#EXT-X-TARGETDURATION":
          out.target = Number(value);
          break;
        case "#EXT-X-MEDIA-SEQUENCE":
          seq += Number(value);
          break;
        case "#EXT-X-SKIP":
          seq += Number(value.split("=")[1]);
          break;
        case "#EXT-X-PROGRAM-DATE-TIME":
          next.date = Date.parse(value);
          break;
        case "#EXT-X-MAP":
          init = new URL(value.split('"')[1], res.url).href;
          break;
        case "#EXTINF": {
          const comma = value.indexOf(",");
          next.length = Number(value.slice(0, comma));
          next.song = value.slice(comma + 1);
          break;
        }
        case "":
          if (l && !l.startsWith("#")) {
            out.segments.push(Object.assign(next, { seq: seq++, init, url: new URL(l, res.url).href }));
            next = {};
          }
          break;
      }
    }
    return out;
  };

  // loadLog loads the songs of the mount's song log.
  const loadLog = async () => {
    const res = await fetch(stream + "/song-log", { cache: "no-store" });
    return res.ok ? (await res.json()).songs : [];
  };

  // findSong returns the index in segments where the song name that
  // started at the time at, in milliseconds, begins, or -1.
  const findSong = (segments, name, at) => {
    let best = -1;
    segments.forEach((s, i) => {
      const begins = s.song === name && (i === 0 || segments[i - 1].song !== name);
      if (begins && (best < 0 || Math.abs(s.date - at) < Math.abs(segments[best].date - at))) {
        best = i;
      }
    });
    return best;
  };

  // event waits for target's event name, or throws what went wrong.
  const event = (target, name) => new Promise((resolve, reject) => {
    const settled = new AbortController();
    const settle = (then, value) => () => {
      settled.abort();
      then(value);
    };
    target.addEventListener(name, settle(resolve), { signal: settled.signal });
    target.addEventListener("error", settle(reject, new Error("The browser could not play the audio.")), { signal: settled.signal });
  });

  // sinkFor returns what feed gives the segments to: source, in the way
  // how that sourceFor returned. Its end and now are the times up to
  // which it has audio and has played it, append takes a segment, and
  // trim drops what was played long ago.
  const sinkFor = (source, how) => {
    const buffer = source.addSourceBuffer(how.type);
    buffer.mode = "sequence";
    return {
      end: () => (buffer.buffered.length ? buffer.buffered.end(buffer.buffered.length - 1) : 0),
      now: () => audio.currentTime,
      append: async (loaded) => {
        const data = how.pack(loaded);
        const done = event(buffer, "updateend");
        buffer.appendBuffer(data);
        await done;
      },
      trim: async () => {
        if (audio.currentTime > 2 * behindSeconds) {
          const done = event(buffer, "updateend");
          buffer.remove(0, audio.currentTime - behindSeconds);
          await done;
        }
      },
    };
  };

  // voiceSink is sinkFor for a voice of decoded.js, which keeps nothing
  // of what it played.
  const voiceSink = (to) => ({
    end: to.end,
    now: to.now,
    append: async (loaded) => to.append(new Uint8Array(loaded)),
    trim: async () => {},
  });

  // feed plays playlist from its segment i on through sink until the
  // replay mine ends.
  const feed = async (mine, sink, playlist, i) => {
    let init = "";
    let segments = playlist.segments;
    let last = segments[segments.length - 1].seq;
    let checked = performance.now();
    let failures = 0;
    // songs says from which time of the audio element each song plays.
    const songs = [];
    const append = async (url) => {
      const res = await fetch(url);
      if (!res.ok) {
        throw new Error("A segment was answered with status " + res.status + ".");
      }
      const loaded = await res.arrayBuffer();
      if (mine !== replay) {
        return;
      }
      await sink.append(loaded);
    };
    mine.songNow = () => {
      const now = songs.filter((s) => s.from <= sink.now() + 0.1).pop();
      return now && now.segment;
    };
    while (mine === replay) {
      try {
        // Loading the playlist also tells the server that this listener
        // is still here.
        if (performance.now() - checked > playlist.target * 1000) {
          checked = performance.now();
          const fresh = await loadPlaylist(playlist.url, true);
          playlist.url = fresh.url;
          const added = fresh.segments.filter((s) => s.seq > last);
          segments = segments.slice(i).concat(added);
          i = 0;
          if (added.length > 0) {
            last = added[added.length - 1].seq;
          }
        }
        if (mine !== replay) {
          return;
        }
        if (i >= segments.length || sink.end() - sink.now() > aheadSeconds) {
          await pause(500);
          continue;
        }
        const next = segments[i];
        if (next.init && next.init !== init) {
          await append(next.init);
          init = next.init;
        }
        const from = sink.end();
        await append(next.url);
        if (mine !== replay) {
          return;
        }
        if (songs.length === 0 || songs[songs.length - 1].segment.song !== next.song) {
          songs.push({ from, segment: next });
        }
        i++;
        failures = 0;
        await sink.trim();
      } catch (err) {
        if (mine !== replay || ++failures > 5) {
          throw err;
        }
        await pause(2000);
      }
    }
  };

  // playedDate returns the date of the audio that the browser's own
  // player plays now, in milliseconds, or NaN while it knows none. The
  // date getStartDate returns is the one that fits the place being
  // played, so it changes with it on a stream that had gaps.
  const playedDate = () => audio.getStartDate().getTime() + audio.currentTime * 1000;

  // nearest returns the index in segments of the one whose date is
  // nearest to date.
  const nearest = (segments, date) => segments.reduce(
    (best, s, k) => (Math.abs(s.date - date) < Math.abs(segments[best].date - date) ? k : best), 0);

  // between returns the length of the audio from the start of segment
  // from to that of segment to, below 0 when to is the earlier one. The
  // lengths are exact where the dates are smoothed.
  const between = (segments, from, to) => {
    const sum = (i, j) => segments.slice(i, j).reduce((all, s) => all + s.length, 0);
    return from <= to ? sum(from, to) : -sum(to, from);
  };

  // firstHeld returns the index in segments of the first segment that
  // the browser's own player found, where its time starts: the one from
  // which the audio up to the date it plays now is as long as its time.
  const firstHeld = (segments) => {
    const date = playedDate();
    const k = nearest(segments, date);
    const past = audio.currentTime - (date - segments[k].date) / 1000;
    const apart = (f) => Math.abs(between(segments, f, k) - past);
    return segments.reduce((best, s, f) => (apart(f) < apart(best) ? f : best), 0);
  };

  // seek makes the browser's own player, which loads the rewind, go to
  // segment i of playlist.
  const seek = async (mine, playlist, i) => {
    const segments = playlist.segments;
    // The player joins at the live end, and forgets a place it was sent
    // to before it had audio there to play, though it says that it went.
    const joined = () => audio.readyState >= HTMLMediaElement.HAVE_CURRENT_DATA &&
      audio.seekable.length > 0 && Number.isFinite(audio.seekable.end(0)) && !Number.isNaN(playedDate());
    for (let waited = 0; !joined(); waited += 100) {
      if (mine !== replay) {
        return;
      }
      if (waited > 15000) {
        throw new Error("The browser did not load the rewind.");
      }
      await pause(100);
    }
    // A song that only just began may start closer to the live end than
    // the player goes.
    const at = Math.min(between(segments, firstHeld(segments), i) + 0.01, audio.seekable.end(0));
    for (let tries = 0; tries < 3; tries++) {
      const done = event(audio, "seeked").then(() => true);
      audio.currentTime = at;
      // The player may never answer, and then takes a second request.
      const went = await Promise.race([done, pause(5000)]);
      if (mine !== replay || (went && Math.abs(audio.currentTime - at) < 2)) {
        return;
      }
    }
    throw new Error("The browser did not go back to it.");
  };

  // replayFrom plays the mount's rewind from the start of the song of
  // the list's item on, or from the rewind's own start when rest says
  // that the song began before it.
  const replayFrom = async (item, rest) => {
    const name = item.dataset.song;
    const at = Number(item.dataset.key);
    const title = item.querySelector(".song-name").textContent;
    endReplay();
    halt();
    const mine = { ready: false, item, message: "Playing from the start of " + title + "." };
    replay = mine;
    show(true);
    back.hidden = false;
    page.setText(label, "Playing from earlier");
    say("Going back to " + title + ".");
    const address = stream + "/hls-rewind.m3u8";
    try {
      // The browser allows playing only while it handles the press, so
      // play is called before anything is loaded.
      const type = region.dataset.rewind;
      const decodes = decoded.plays(type);
      const how = decodes || seeks ? null : sourceFor(type);
      let source;
      let opened;
      let allowed;
      let sounds;
      if (decodes) {
        allowed = decoded.open(Number(box.dataset.rate));
        sounds = new Promise((resolve, reject) => {
          voice = decoded.play(decoded.kindOf(type), {
            playing: () => {
              resolve();
              onPlaying();
            },
            waiting: onWaiting,
            ended: () => {},
            error: reject,
            tick: showReplayed,
          });
        });
        sounds.catch((err) => failed(mine, err));
      } else if (seeks) {
        seeking = true;
        setMuted();
        audio.src = address;
      } else {
        source = new MediaSource();
        mine.object = URL.createObjectURL(source);
        opened = event(source, "sourceopen");
        audio.src = mine.object;
      }
      const started = decodes ? allowed.then(() => sounds) : audio.play();
      started.catch(() => {}); // Awaited below, once there is audio.
      const [playlist, log] = await Promise.all([
        loadPlaylist(address),
        loadLog(),
      ]);
      const cut = rest && playlist.segments.length > 0 && playlist.segments[0].song === name;
      let i = cut ? 0 : findSong(playlist.segments, name, at);
      // The playlist lists a song that only just began once its first
      // segment is complete, which the log does not wait for.
      const begun = log.some((s) => s.song === name && s.timestamp === at && s.rewind === "full");
      for (let waited = 0; i < 0 && begun && waited < 3 * playlist.target && mine === replay; waited++) {
        await pause(1000);
        playlist.segments = (await loadPlaylist(playlist.url)).segments;
        i = findSong(playlist.segments, name, at);
      }
      if (mine !== replay) {
        return;
      }
      if (i < 0) {
        mine.lost = true;
        throw new Error("That song is no longer kept.");
      }
      if (cut || playlist.segments[i].date - at > songSlack) {
        mine.message = "Playing the rest of " + title + ", whose start is no longer kept.";
      }
      mine.songs = log;
      if (seeks && !decodes) {
        await seek(mine, playlist, i);
        await started;
      } else {
        await opened;
        const fed = feed(mine, decodes ? voiceSink(voice) : sinkFor(source, how), playlist, i);
        await Promise.race([started, fed]);
        fed.catch((err) => failed(mine, err));
      }
      if (mine === replay) {
        seeking = false;
        setMuted();
        mine.ready = true;
        mine.first = playlist.segments[i];
        say(mine.message);
        showReplayed();
      }
    } catch (err) {
      failed(mine, err);
    }
  };

  // failed ends the replay mine because of err, or because its audio
  // ended.
  const failed = (mine, err) => {
    if (mine !== replay) {
      return;
    }
    endReplay();
    halt();
    if (mine.ready) {
      say("The stream stopped. Press Play to try again.", true);
      return;
    }
    say("The song could not be played from its start. " + (err && err.message ? err.message : "") + " Press Play for the live stream.", true);
    // The list may offer songs that the rewind no longer holds.
    document.dispatchEvent(new CustomEvent("skywave:replay-failed", { detail: mine.lost ? mine.item : null }));
  };

  // tagsNow returns the metadata, by ID3 frame, that the browser's own
  // player finds in the rewind's audio where it plays.
  const tagsNow = () => {
    const now = {};
    for (const track of audio.textTracks) {
      for (const cue of (track.kind === "metadata" && track.activeCues) || []) {
        if (cue.value && cue.value.key) {
          now[cue.value.key] = cue.value.data;
        }
      }
    }
    return now;
  };

  // showReplayed shows the song that the replay plays now.
  const showReplayed = () => {
    if (!replay || !replay.ready) {
      return;
    }
    const mine = replay;
    let found;
    // unknown returns what is known of the song name without the song
    // log, and loads the log again, once for each such song: it started
    // after the log was loaded.
    const unknown = (name, ext) => {
      if (mine.unknown !== name) {
        mine.unknown = name;
        mine.guess = { song: name, metadata_ext: ext };
        loadLog().then((songs) => {
          mine.songs = songs;
          showReplayed();
        }).catch(() => {}); // What is known is shown.
      }
      return mine.guess;
    };
    if (replay.songNow) {
      const segment = replay.songNow() || replay.first;
      for (const s of replay.songs) {
        if (s.song === segment.song && (!found || Math.abs(s.timestamp - segment.date) < Math.abs(found.timestamp - segment.date))) {
          found = s;
        }
      }
      found = found || unknown(segment.song, {});
    } else if (seeks) {
      const tags = tagsNow();
      if (!tags.TIT2) {
        return;
      }
      found = replay.songs.find((s) => (s.metadata_ext.title || s.song) === tags.TIT2 && (s.metadata_ext.artist || "") === (tags.TPE1 || ""));
      found = found || unknown(tags.TIT2, { title: tags.TIT2, artist: tags.TPE1, album: tags.TALB });
    }
    if (found && found !== replay.shown) {
      replay.shown = found;
      showSong(songOf(found.song, found.metadata_ext));
    }
  };
  audio.addEventListener("timeupdate", showReplayed);
  if (seeks) {
    audio.textTracks.addEventListener("addtrack", (added) => {
      if (added.track.kind === "metadata") {
        added.track.mode = "hidden";
        added.track.addEventListener("cuechange", showReplayed);
      }
    });
  }

  if (region) {
    // The rewind's type is known once it holds audio, which can be
    // after the page was loaded.
    const offer = () => {
      const type = region.dataset.rewind;
      list.classList.toggle("can-replay", Boolean(type && (seeks || decoded.plays(type) || sourceFor(type))));
    };
    offer();
    new MutationObserver(offer).observe(region, { attributes: true, attributeFilter: ["data-rewind"] });
    region.addEventListener("click", (pressed) => {
      const from = pressed.target.closest("[data-replay]");
      if (from) {
        replayFrom(from.closest("li"), from.dataset.replay === "rest");
      }
    });
  }
})();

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
  // the link would stop the player. The focus, which was on the link,
  // goes to the first song that was not listed before. When the server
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
    if (!(await refresh().catch(() => false))) {
      window.history.replaceState(null, "", before);
      note.textContent = "The songs could not be loaded. Try again in a moment.";
      return;
    }
    // The list may have grown to all the songs already.
    const items = Array.from(region.querySelectorAll("li"));
    const first = items.find((item) => !listed.has(item)) || items.pop();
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
