// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Puts segments of packed audio in MP4 with the web pages' own code and
// writes them, one after the other, to one file. Run as:
//
//   node packmp4.js internal/admin/web/static/mp4.js TYPE OUT SEGMENT...
"use strict";

const fs = require("node:fs");
const vm = require("node:vm");

const [script, type, out, ...segments] = process.argv.slice(2);
const mp4 = vm.runInThisContext(fs.readFileSync(script, "utf8") + "\nmp4;", { filename: script });
if (!mp4.types[type]) {
  throw new Error("mp4.js has no MP4 type for " + type + ".");
}
const pack = mp4.packer(type);
fs.writeFileSync(out, Buffer.concat(segments.map((name) => pack(fs.readFileSync(name)))));
