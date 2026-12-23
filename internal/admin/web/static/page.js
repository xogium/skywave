// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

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

// Cover art that cannot be loaded is hidden rather than shown broken,
// also when an update of the page brought it.
(() => {
  "use strict";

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
})();
