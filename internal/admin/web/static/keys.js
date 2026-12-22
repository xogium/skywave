// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// This part serves the forms that add a security key or passkey, confirm
// one before another second step is added, and sign in with one. They ask
// the browser for the key, send its answer to the server, and say in a
// status line what happens. They need this script, as browsers offer
// keys only to scripts.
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
