<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Public pages

Skywave serves two kinds of page for listeners, which need no sign-in: a station index at /, and a page with a player for each mount at /{mount}/listen.
They share the look of the web admin: they work on a phone and with a screen reader, follow the light or dark appearance the device asks for, and work without JavaScript, which only adds a nicer player and live updates of what plays.

## Which mounts have a page

A mount has a public page when all of these hold:

- Its public_page key is true, as it is by default; see docs/configuration.md.
- Its listeners need no login, signed link or webhook approval: a mount that sets listener_users_file, listener_url_key_file or listener_webhook_url has no public page, whatever public_page says, since a web page's player cannot give those.
- Its listener_allow_from and listener_deny_from admit the address the page is asked from; to another address the mount has no page, as if it did not exist.

The station index lists only those that are on air: they have a source, or play their fallback.
A mount that is off air keeps its page, which then says so and offers no player.

## What the pages show

Each station shows its name, description, genre and website, as listeners receive them: the mount's stream_name, stream_description, stream_genre and stream_url keys, or what its source declares.
A mount without a name is shown by its path.
They also show what plays: the metadata's title and artist when the source sends them separately, or its song otherwise, the album, and the cover art of the artwork_url field, from docs/metadata.md.
The page of a mount also gives the stream's format and bit rate, and the stream's address, for players other than the browser.
Both show how many listeners are connected, as /status-json.xsl does; neither shows anything else about the source or the listeners, such as their addresses.

## The player

Without JavaScript, the page shows the browser's own audio controls, which play the mount's stream.
With JavaScript, they are replaced by a Play button and a Volume slider.
Play connects to the stream and Stop disconnects from it, so Play always joins the stream live rather than where it was stopped.
A status line under the controls says what happens, such as Connecting, Playing or Stopped, and a screen reader announces it.
The volume is remembered in the browser.
On a phone, the lock screen's media controls show what plays and can play and stop.

The browser plays the stream itself, so the formats it plays are the browser's: MP3 and AAC play everywhere, and Ogg and FLAC in most browsers.
The player counts as a listener of the mount while it plays, like any other.

While the page is open, it follows the mount's metadata with the Server-Sent Events of GET /{mount}/metadata, so the song, artist, album and cover art change as the station's do; docs/metadata.md describes those events.
These changes are not announced, so they do not interrupt a screen reader.
Cover art that cannot be loaded is left out rather than shown broken.
The checkbox Update the figures every 10 seconds, the same as in the web admin, also keeps the listener counts and the list of stations up to date.

## GET /

The station index: a list of the mounts with a public page that are on air, in order of path, each with its cover art, its name linking to its page, what plays, its description and genre, and how many listeners it has.
When none is on air it says so.
Other methods are answered with status 405.

## GET /{mount}/listen

The public page of the mount at {mount}, such as /live/listen for /live: the player and what plays while the mount is on air, then the station's details.
A path whose mount does not exist or has no public page is answered with status 404 and a page that says so.
Other methods are answered with status 405.
Since listen is the last segment of these pages, no segment of a mount path after the first may be listen.
