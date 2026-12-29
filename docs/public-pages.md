<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Public pages

Skywave serves two kinds of page for listeners, which need no sign-in: a station index at /, and a page with a player for each mount at /{mount}/listen.
They share the look of the web admin: they work on a phone and with a screen reader, follow the light or dark appearance the device asks for, and work without JavaScript, which only adds a nicer player and live updates of what plays.
At the top of every page are Skywave's logo, which is described to screen readers, and a link named Skywave to the station index.
The logo is also the pages' icon, which browsers show on their tabs and in their bookmarks.

## Which mounts have a page

A mount has a public page when all of these hold:

- Its public_page key is true, as it is by default; see the [configuration reference](configuration.md#mount_defaultspublic_page).
- Its listeners need no login, signed link or webhook approval: a mount that sets listener_users_file, listener_url_key_file or listener_webhook_url has no public page, whatever public_page says, since a web page's player cannot give those.
- Its listener_allow_from and listener_deny_from admit the address the page is asked from; to another address the mount has no page, as if it did not exist.

The station index lists only those that are on air: they have a source, or play their fallback.
A mount that is off air keeps its page, which then says so and offers no player.

## What the pages show

Each station shows its name, description and genre, and on its own page its website, as listeners receive them: the mount's stream_name, stream_description, stream_genre and stream_url keys, or what its source declares.
While a mount plays its fallback, the pages show only what those keys set, never the name or details of the fallback, which may have no public page itself; what plays is still the fallback's.
A mount without a name is shown by its path.
Both pages also show what plays, with the cover art of the artwork_url field that [Cover art](metadata.md#cover-art) describes.
Cover art that Skywave stores is loaded from the address the page was opened at, even when server.public_url gives artwork_url another port or name, unless server.public_url ends in a path.
The index gives the song on one line; the page of a mount gives the title, the artist and the album when the source sends them separately, or the song otherwise.
On the index, an icon before a station's name, a clock whose rim ends in an arrow pointing back, marks the stations whose earlier songs can be replayed, as [Playing an earlier song](#playing-an-earlier-song) describes.
Screen readers read it before the name, as Rewind icon: earlier songs can be replayed.
Cover art at an http address of another server is not shown, since the pages load images only from Skywave itself or over https.
The page of a mount also gives the stream's format and bit rate, and the stream's address, for players other than the browser.
Both show how many listeners are connected, as /status-json.xsl does; neither shows anything else about the source or the listeners, such as their addresses.

## Links to the web admin, documentation and source code

Every public page ends with three links.
Sign in to manage this server leads to /admin/, the [web admin](web-admin.md), which asks for a user name and password, or opens at once for someone already signed in.
The other two lead to Skywave's documentation, at https://xogium.github.io/skywave/, and its source code, at https://github.com/xogium/skywave.
The links do not say which version of Skywave the server runs.
Following one of them in the same tab stops the player.

## The player

Without JavaScript, the page shows the browser's own audio controls, which play the mount's stream.
With JavaScript, they are replaced by a Play button, a Volume slider and a Mute button.
Play connects to the stream and Stop disconnects from it, so Play always joins the stream live rather than where it was stopped.

Play plays the mount's [HLS](hls.md) when the mount has it and the browser can play it, and the classic stream, at the mount's own path, otherwise.
Over HLS, listeners hear the station about three segments behind the source, 12 seconds with the default hls_segment, where the classic stream follows it more closely.
The song, artist, album and cover art that the page shows are then those of the song that is heard, not of the one the source plays at that moment; Opus and FLAC in browsers made with WebKit, such as Safari, are an exception, and show the source's.
The player goes to the classic stream by itself, without another press, when the HLS playlist cannot be loaded, when the browser cannot play its segments, and when there is no sound after 8 seconds.
In the last two cases, it stays with the classic stream until the page is loaded again.
It plays the classic stream from the start when the mount's hls is false, when its format has no HLS, when the page was loaded before the mount had cut its first segment, and when the mount has a preroll_file or a postroll_file, which [HLS listeners do not hear](limitations.md#listening-over-hls).

A status line under the controls says what happens, such as Connecting, Playing or Stopped, and a screen reader announces it.
When the live stream has not played for 15 seconds, or has run out of sound three times within a minute, it says that the connection may be too slow for the stream, and the player goes on trying.
It says so once, not at each interruption, until the stream has played for a minute without one.
When the stream is cut, as when the server restarts, the player connects again once, 3 seconds later, and stops and says so when the stream is cut again within 10 seconds.
The volume is remembered in the browser.
Mute silences the player without stopping it until it is pressed again, and is not remembered, so that a visit never starts silent.
On a phone, the lock screen's media controls show what plays and can play and stop.

The formats that play are the browser's: MP3 and AAC play everywhere, and Ogg and FLAC in most browsers.
On iPhones and iPads, browsers do not let a page change the volume of what they play themselves.
There, the page's script decodes MP3 and AAC streams with the browser's WebCodecs and plays the sound at the volume of the slider, with the screen locked too.
Browsers offer WebCodecs only to pages opened over HTTPS, so on an iPhone or iPad the Volume slider has no effect on a page opened over plain HTTP, in a browser without a WebCodecs audio decoder, or for a stream in another format.
The browser then plays the stream itself, Mute still works, and the device's own buttons change the volume.
The player counts as a listener of the mount while it plays, like any other; over HLS it does until its session ends, a little after Stop, as [Sessions and access](hls.md#sessions-and-access) describes, and an administrator cannot move it to another mount.

While the page is open, it follows the mount's metadata with the Server-Sent Events of GET /{mount}/metadata, so the song, artist, album and cover art change as the station's do; [Metadata](metadata.md#get-mountmetadata) describes those events.
A page loaded while the mount was off air does not: load it again once the station is back.
While the player plays the station live, a screen reader announces each new song, without the songs played before, as the menu Announce new songs under the player chooses: the title and artist, the default, the title only, or nothing.
The choice is remembered in the browser.
Nothing is announced while the player is stopped or plays an earlier song.
The cover art is described as cover art of the song's album, or of the song when it has no album.
Cover art that cannot be loaded is left out rather than shown broken.
The checkbox Update the figures every 10 seconds, the same as in the web admin, also keeps the listener counts and the list of stations up to date.

## The songs played

Under the player, Recently played lists the songs of the mount's song log, newest first, starting with the one that plays now.
Each has its title and artist, or its song when the source does not send them separately, its album, when it started and how long it lasted; for the song that plays, the length its source declared, if any.
The page shows the newest 10 songs, and a link to all of them when there are more.
How far back the list goes is set by song_log, 6 hours by default, as the [configuration reference](configuration.md#mount_defaultssong_log) describes.
The list stays on the page while the mount is off air.

Without JavaScript the list is as it was when the page was loaded, and times are in UTC.
With it, times are in the visitor's time zone, the list follows the changes of song while the page is open, and the link to all the songs extends the list in place, without stopping the player, and moves the focus to the first song added, unless you have moved it from the link meanwhile.
Changes of the list are not announced and do not move the focus, and each song listed keeps its place on the page.
A new song therefore takes none off the end of the list while the page is open; loading the page again shows the newest 10.

A mount whose public_songs is false, or whose song_log is 0s, has no list on its page.
The songs can still be read at /{mount}/song-log unless song_log is 0s.

## Playing an earlier song

On a mount with hls_rewind set, which [Rewind](hls.md#rewind) describes, listeners can go back to the start of a song they missed.
While the mount is on air, each song of Recently played that the rewind still holds from its start then has a button, Play from here.
Its name for screen readers also gives the song's title and artist, and when it started if the song log has the same song more than once, so that the buttons can be told apart in a list of buttons.
It plays the station's audio from the start of that song on, through the songs that followed it.
A song that has only just begun may start a few seconds after the button is used, once its first HLS segment is complete.
A song whose start is no longer kept has the button Play what is left instead, and one that the rewind does not hold at all says Audio no longer available.
The list follows what is kept as the page updates itself.
Songs that leave the newest 10 while the page is open stay on it, and their buttons are brought up to date with the rest of the list at most once a minute.
When a song could not be played, the whole list is brought up to date at once, and a song that turned out not to be kept any more says Audio no longer available.
When a song's button has the focus as the song leaves the rewind, Audio no longer available takes the button's place and the focus, so that a screen reader reads it.
Meanwhile the player shows the song it plays rather than the one on air, under Playing from earlier, and has a second button, Back to live, which returns to the live stream.
Stop ends the replay, and Play then joins the stream live as usual.

The station index marks such a mount with this icon when its page lists its songs and its stream's format can be sent over HLS.
The icon says nothing about the visitor's browser or about which songs are kept at that moment; the mount's page does.

A song starts where the source changed the title, which can be a moment before or after the music changes, such as during a crossfade.
When a song's start has left the rewind, the player plays what is left of it and says so; when the whole song left it after the list was last updated, the player says that the song is no longer kept.
When the mount goes off air during a replay, it plays the audio that is kept, then stops after waiting 30 seconds for more.

These buttons need JavaScript and a browser that can play the mount's HLS segments; another browser shows the list without them and without saying which songs are no longer available.
On an iPhone or iPad where the page's script decodes the live stream, it also loads and decodes the segments, so the Volume slider works for earlier songs too.
Other browsers made with WebKit, such as Safari on a Mac, play the rewind themselves.
They join it at its live end and go to the song from there, so on a slow connection it takes a few seconds until the song starts.
For others, the page's script loads the segments and gives them to the browser through Media Source Extensions, when the browser supports those for the mount's format.
Some browsers, such as Firefox, take MP3 and AAC there only in an MP4 container, so for those the script puts the audio in one, without changing the audio itself.
An AAC stream whose ADTS frames hold several blocks each cannot be put in MP4, and the player then says so.

A replay is an HLS session, so it counts as a listener until that session ends, which is a little after the replay does, as [Sessions and access](hls.md#sessions-and-access) describes.
In a WebKit browser it first counts as two, since the script and the browser each load the playlist, until the script's session ends.
The pages of mounts whose player may play HLS, live or for earlier songs, have blob: in the media-src of their Content-Security-Policy, which lets the script play the audio it loaded.

## GET /

The station index: a list of the mounts with a public page that are on air, in order of path, each with its cover art, an icon when its earlier songs can be replayed, its name linking to its page, what plays, its description and genre, and how many listeners it has.
When none is on air it says so.
HEAD gets the same response without the page; other methods are answered with status 405.

## GET /{mount}/listen

The public page of the mount at {mount}, such as /live/listen for /live: the player and what plays while the mount is on air, the songs it played, then the station's details.
With the query songs=all it lists every song of the mount's song log rather than the newest 10.
A path whose mount does not exist or has no public page is answered with status 404 and a page that says so.
HEAD gets the same response without the page; other methods are answered with status 405.
Since listen is the last segment of these pages, no segment of a mount path after the first may be listen.
