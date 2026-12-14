<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Getting started

This page goes from nothing to a stream that plays in a browser, on one computer, and then says where to go next.
It needs no experience with streaming servers, only a terminal in which you can type commands.

## Three words to know

A streaming server stands between the program that makes the audio and the people who hear it.
These pages use three words for that:

- a source is the program that sends audio to Skywave, such as ffmpeg, a DJ program or radio automation software;
- a mount is the path of one stream on the server, such as /live, and a server can have many;
- a listener is anyone who plays a mount, in a browser, a media player or an app.

A source sends its audio once, and Skywave passes it on to every listener of the mount.

## Step 1: get Skywave

Skywave is a single program that needs nothing else installed.

If the [releases page](https://github.com/xogium/skywave/releases) has a file for your system, [Installing Skywave](installation.md#downloading-a-release) says which one to choose and how to install it.

Otherwise, build it yourself, which needs Git and [Go](https://go.dev/dl/):

```sh
git clone https://github.com/xogium/skywave.git
cd skywave
CGO_ENABLED=0 go build -o skywave ./cmd/skywave
```

Check that the program runs:

```sh
./skywave version
```

The commands on this page start with ./skywave, which runs the program from the current directory.
If you installed a package, or copied the program to a directory such as /usr/local/bin, type skywave instead.

## Step 2: make a configuration

Skywave reads its settings from a file.
This command asks a few questions and writes the file for you:

```sh
./skywave config -config skywave.toml
```

Press Return to accept the answer in square brackets.
For a first try, you can press Return at every question; you then get:

- a server on port 8000 that other computers on your network can reach too;
- an administrator named admin, for the web admin;
- a user name for sources, which is source;
- a mount at /live.

When you leave a password empty, Skywave makes a random one.
It shows the administrator's password and the source password once, at the end, so copy both before you go on.
The file keeps only a hash of each, from which the password cannot be read back.

## Step 3: start the server

```sh
./skywave serve -config skywave.toml
```

Skywave writes a line that says "Listening for connections." for each address, and keeps running in this terminal.
Leave it open, and type the next commands in a second one.
To stop Skywave later, press Control-C in the first terminal.

## Step 4: send some audio

Skywave has no audio of its own, so a source has to send it some.
The quickest to try is [ffmpeg](https://ffmpeg.org/download.html), which can make a test tone.
Replace PASSWORD with the source password from step 2:

```sh
ffmpeg -re -f lavfi -i sine=frequency=440 -c:a libmp3lame -b:a 128k \
  -content_type audio/mpeg -f mp3 icecast://source:PASSWORD@localhost:8000/live
```

To send a music file instead, replace the part from -f lavfi to frequency=440 with -i and the file's name, and add -vn to leave out its cover picture:

```sh
ffmpeg -re -i music.mp3 -vn -c:a libmp3lame -b:a 128k \
  -content_type audio/mpeg -f mp3 icecast://source:PASSWORD@localhost:8000/live
```

In the first terminal, Skywave says "A source connected." with the name of the mount.

Programs with a window, such as DJ software, ask for the same things under names like these:

- the server type is Icecast 2, or Icecast;
- the server or address is localhost, or the name or address of the computer that runs Skywave;
- the port is 8000;
- the mount, or mount point, is /live;
- the user name is source, and the password is the source password.

## Step 5: listen

While the source is sending, open this address in a browser:

```text
http://localhost:8000/live/listen
```

The page has a Play button, the name of the station and what is playing.
The page at http://localhost:8000/ lists every mount on air.

Media players take the address of the mount itself:

```text
http://localhost:8000/live
```

From another computer or a phone on the same network, use the address of the computer that runs Skywave in place of localhost.

## Step 6: look at the web admin

The web admin shows the sources and the listeners, and can disconnect them, move listeners and change titles.
Open this address, and sign in as admin with the administrator's password from step 2:

```text
http://localhost:8000/admin/
```

[The web admin](web-admin.md) describes what it offers.

## If something does not work

- ffmpeg says "401 Unauthorized": the source's user name or password is wrong.
  The password is the source password, not the administrator's.
- ffmpeg says "Connection refused": Skywave is not running, or it listens on another port.
- The listening page or the player gets "Not found" or status 404: no source is sending to that mount at the moment.
  Check that ffmpeg is still running and that both use the same path.
- Skywave stops at once and says that an address is in use: another program has port 8000.
  Choose another port in server.listen, in skywave.toml.
- Another computer cannot connect: a firewall on the computer that runs Skywave may be blocking port 8000.
- You lost a password: [set the administrator's again](web-admin.md#setting-the-administrators-password), or [make a new hash](security.md#password-hashing) for the source password and put it in the file.

[Troubleshooting](troubleshooting.md) goes further: it starts from what goes wrong, then explains each message that Skywave logs.

## Where to go next

To run a real station:

- [run Skywave as a service](installation.md#running-as-a-systemd-service), so that it starts with the computer;
- [add HTTPS](security.md#tls), so that browsers trust the pages and passwords are not sent in the clear;
- [give listeners something to hear](mounts-and-fallback.md#fallbacks) while your source is away;
- [describe each mount](configuration.md#the-mount-table), with its name, genre and website.

[The documentation's front page](README.md) lists every page by what you want to do.
If you already run Icecast, [Moving from Icecast](migrating.md) converts its configuration file.
