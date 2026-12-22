<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# The web admin

The web admin is a set of pages for a web browser, on a computer or a phone, to watch and manage a running server.
It shows the mounts, their sources and their listeners, and can disconnect them, move listeners to another mount, play mid-roll files, update titles and cover art, and reload or change the configuration.

## Signing in

Open /admin/ on your server, for example http://localhost:8000/admin/ on the computer that runs it, and sign in.
The [public pages](public-pages.md) also link to it, at their end.
Two kinds of user can:

- The administrator, with the administrator's user name and password, leaving the mount field empty.
  The administrator sees the server and every mount, and may use every action.
- A mount's source user, with the user name and password that its source streams with, and the mount's path, such as /live, in the mount field.
  A source user sees only that mount, and may disconnect its listeners and its source, play its mid-roll files and update its metadata, but not move its listeners, or see, change or reload the configuration.

A user who has turned on an authenticator app or added a security key is then asked for a second step.
A passkey signs in without the password.

From another computer, use https, so that the password does not cross the network in the clear; [TLS](security.md#tls) describes how to set it up.

The pages work without JavaScript, except for security keys and passkeys, which browsers offer only to scripts.
They work with a keyboard, and with screen readers such as VoiceOver: every page has one first-level heading naming it, sections with headings, figures as lists of labels and values, listeners as a table with column and row headers, and forms whose every field has a label.
They follow the light or dark appearance the device asks for, and keep their boundaries when the system forces its own colours.
At the top of every page are Skywave's logo, which is described to screen readers and is also the icon browsers show on the page's tab, and a link named Skywave to the overview.

## Setting the administrator's password

skywave config sets up the administrator of a new configuration, as [Creating a configuration](configuration.md#creating-a-configuration) describes.
In a configuration file that exists, skywave set-admin-password sets the password, and adds the administrator if there is none:

```sh
sudo -u skywave -- skywave set-admin-password -config /etc/skywave/skywave.toml
sudo systemctl reload skywave
```

It reads the password from the first line of standard input, where it is visible as you type it; when standard input is a terminal, it asks for it a second time and changes nothing when the two differ.
With -random, it makes a random password and prints it instead.
-user also changes the administrator's user name, which is otherwise kept, or admin when the file sets none.
-config names the configuration file, skywave.toml by default.
It runs only as the user that the directory holding the file belongs to, and otherwise writes nothing and says which user to run it as: someone else who could change the directory could otherwise put a link there that leads the command to write to another file.
For the same reason, it refuses a configuration file that is a link to a file in another directory, and asks for that file's own path with -config.

Only admin.password_hash, and admin.user with -user, change in the file: comments and every other setting stay as they are, and the file keeps its group and mode.
If the file is changed while the command waits for the password, the change stays too.
The command changes nothing in a file that skywave check -no-files refuses, or when the [admin] table is written as an inline table, which has to be changed by hand.
Skywave uses the new password once it has reloaded its configuration, which ends the administrator's sessions in the web admin.
It does not remove the administrator's [security keys and passkeys](#security-keys-and-passkeys), as the command says when server.state_dir is set.

## Managing a mount

The overview lists the mounts, and each links to a page of its own, which shows:

- what the mount plays now, with its cover art and extended metadata fields;
- its format, its fallback, its mid-roll files, the audio it has published and whether the configuration lists it;
- its source's address, program and connection time, and how steadily it sends;
- its listeners, with the address, the player, the connection time and the data sent to each;
- the songs it played, newest first, unless its song_log is 0s.

On the overview, an icon before a mount's path, a clock whose rim ends in an arrow pointing back, marks the mounts that keep an HLS rewind, as hls_rewind sets and [Rewind](hls.md#rewind) describes; screen readers read it as Rewind icon: earlier songs can be replayed.
A mount that is off air has it too, but one whose stream is in a format that HLS cannot carry does not.
The station index shows it only for mounts whose public page also lists their songs, since listeners replay them from that list.

The cover art is the image at the address in the mount's artwork_url field, which the browser loads as it shows the page.
A source may set that field to any https address, so the server there learns the address of whoever opens the page, and when; the pages send no referrer to other sites, so it does not learn which page asked.
Cover art sent with a metadata update is stored by Skywave, which then serves it itself, from the address the page was opened at, as [Public pages](public-pages.md#what-the-pages-show) describes.

Actions are forms on the pages, sent with POST: disconnecting a listener or the source, playing a mid-roll, moving listeners and updating metadata on a mount's page, and reloading the configuration on the overview.
When a metadata update is refused, or made without its cover art because the image cannot be used, the form comes back with what you typed, and a problem with one of its fields stands beside that field, which the result at the top links to.
Only a chosen file has to be chosen again, since browsers do not let a page fill that in.
Disconnecting asks first, on a page that says what will be disconnected, with a button that confirms and a link that cancels, so that a stray press of a button changes nothing.
Play a mid-roll now starts the next of the mount's [midroll_files](rolls.md#mid-rolls) at once, for every listener; it is there while the mount has such files and a source.
After an action, the browser is sent back to the page the action was on, which says at the top what was done or why nothing was, and whose title starts with "Done:" or "Not done:" so that a screen reader says the result as the page opens.
Each result is shown once.
Actions log as their JSON API counterparts do.

## Updating the figures

When the browser runs JavaScript, the overview and each mount's page offer a checkbox, Update the figures every 10 seconds, which is off until it is ticked; the browser remembers the choice.
While it is on, the page fetches itself again every 10 seconds and changes only what differs, in place: a mount, listener or song that is still there keeps its place on the page when others come and go.
Updates are not announced, never move the keyboard focus, leave alone any part of the page that holds the focus, and leave the metadata and move forms alone, so that a screen reader's place on the page and anything typed are kept.
They pause while the page is hidden, and keep the session in use, up to its twelve hours.
If the session ends or the server answers with an error, updates stop and the page says so once.
After an action, the script also moves the focus to the result at the top of the page.
A link to a place on the same page, such as one from the list of errors of a form to the field at fault, moves the focus there too, which Safari does not do by itself.

## Changing the configuration

The Configuration page, for the administrator only, shows what the configuration file holds: the mounts, the settings of every mount, the server's own settings, the addresses for HTTPS, PROXY headers or Shoutcast sources, the addresses for SRT sources, the TLS certificates and the event webhooks.
Each has a page with its basic settings, and mounts, the settings of every mount and the server have their advanced settings on a second page.
A listed mount's own page links to its settings, and the page of a mount that the configuration does not list links to a form that adds it.

The settings can be changed once these two things are so; until then the pages only show them, and say why:

- admin.edit_config is true, which can only be set in the file itself.
- Skywave can make files in the directory of the configuration file; [Running as a systemd service](installation.md#running-as-a-systemd-service) describes how to allow that under systemd.

To change settings, fill in the form and choose Review changes.
A setting left empty, or left at its first choice, is not in the file and has the value that its description or that choice gives: its default or, for a mount, the setting for every mount.
When the file itself gives a setting an empty value, such as listener_allow_from = [], which switches the setting for every mount off for one mount, its description says so; such a value can only be written or removed in the file.
Settings that hold a list, such as addresses, take one on each line.
Source passwords are never shown; typing one in the form sets a new one, of which only the hash is stored.
The form asks for the new password twice, and refuses to go on when the two differ, so that a typing mistake does not lock the sources out.
When a value cannot be used, the form comes back with what you typed, a list of the problems at the top that links to the fields, and each problem beside its field.

Otherwise a page lists the changes and asks for the administrator's password, and nothing is saved until you give it.
The files that the settings name, such as users files and certificates, are looked at only then; when one cannot be used, the form comes back as above.
Skywave then writes the file, changing only those settings, so that comments and everything else stay as they are, and reloads it without closing any connection.
A changed list is written anew on one line, so comments between its items are removed.
The reload takes in the whole file, so changes made to it by hand and not reloaded yet take effect as well.
The page then says that the configuration is in use, and lists the settings that wait: a new buffer_size for the mount's next stream, and a new server.cache_dir or SRT latency for the next start of Skywave.
If the reload is rejected, for example because an address is in use, the file is put back as it was and the page lists the problems.
If the file was changed by hand or by someone else after you opened the form, nothing is saved, and you have to start from the new file.

Adding a mount, address, certificate or webhook asks for its basic settings, and removing one asks first, in the same way.
Removing a mount also removes the comments directly above its table in the file and directly below its last key; comments that a blank line sets apart from it stay.

These are left to the file, and the pages do not show them: the [admin] table, server.state_dir, which holds the second steps of the sign-in, and the headers of event webhooks, which can hold credentials.
A file other than audio that the pages name for the first time, such as a relay's password file, a file of listener accounts or a TLS key, must be in the configuration's directory or below it; the pages refuse another place, so that someone who has the administrator's password cannot make Skywave send or show any file it can read.
Nor may a setting name a file that another setting already names, such as one mount's relay password file for another mount or as a file of listener accounts.
A relay's password goes only where the configuration file sends it: the pages refuse to change the scheme, host or port of the relay_url of a mount with a relay_password_file, or to give a relay a password file, so set those two together in the configuration file itself.
Likewise, the headers of an event webhook go only where the configuration file sends them: the pages refuse to change the scheme, host or port of the url of a webhook that has headers, so change it in the configuration file itself.
A file the configuration file already names under the same setting stays as it is, and audio files may be anywhere.
A table written as an inline table or an inline array has to be changed by hand.
While the file on disk has problems of its own, the Configuration page lists them instead, and the file has to be corrected by hand first.

A change is logged at info level with the names of the changed settings, never their values.

## Authenticator apps

Each user of the web admin may add a second step to signing in: after the password, a six-digit code from an authenticator app, which makes a new one every 30 seconds (TOTP, RFC 6238, with SHA-1).
Most password managers make such codes too.
TOTP needs server.state_dir in the configuration, where Skywave keeps each user's secret in state.json; without it, the Authenticator app page says so and offers nothing.
The administrator's setup is kept under that role, and a source user's under the mount's path, so a new source user name or password keeps the mount's TOTP.

To turn it on, open Authenticator app in the navigation.
The page shows a new secret three ways: as a link that opens an authenticator app on the same device, as a QR code for a phone to scan, and as a key to type, in groups of four characters.
A phone cannot read a QR code that is partly covered, for example by the caption panel VoiceOver can show at the bottom of the screen.
The link to move the QR code to the top of the window scrolls the page so that the code clears that panel.
The same secret is offered for ten minutes, then a new one.
Giving the code the app then shows turns TOTP on, and the page that follows shows ten recovery codes, once.
The form asks for the password again too, so that someone who took over a signed-in browser cannot turn TOTP on with an app of their own and lock the owner out; an administrator made to set up a second step, who has just given it, is not asked.
A user whose only second steps are keys confirms one of them first, as for adding a key.
Each recovery code, two groups of five letters and digits such as abcde-fghij, signs in once in place of a code from the app; letter case, spaces and dashes do not matter.
Skywave keeps only their SHA-256 hashes.

From then on, a right password leads to a page that asks for a code: the one the app shows now, or a recovery code.
A code from the app is accepted from 30 seconds before to 30 seconds after its time, to allow for clocks that differ a little, and never twice.
The code must be given within ten minutes of the password; the session that waits for the code reaches no other page, and a new session token is made once the code is right.
After signing in with a recovery code, the page says how many are left.

While TOTP is on, the Authenticator app page says since when and how many recovery codes are left, and has two forms, each of which asks for a code from the app or a recovery code, so that someone who took over a signed-in browser cannot change them: one makes ten new recovery codes, shown once, in place of the old ones, and one turns TOTP off.
When admin.require_two_step is set, the administrator can turn TOTP off only while they have a security key or passkey.
An administrator who signs in with neither can then open only the Authenticator app and Security keys pages, until one of them is set up.

TOTP guards the web admin only.
The JSON API, skywave ctl and the Icecast-compatible endpoints take the password alone, since encoders and scripts cannot give a code; [Securing a server](security.md) says what that means.

## Security keys and passkeys

Each user of the web admin may also add security keys and passkeys (WebAuthn), on the Security keys page in the navigation.
Two kinds can be added:

- A passkey signs in alone, from the sign-in page, without the user name or password.
  It is kept by a phone, a computer, a password manager, or a security key with a PIN, which must check that it is its owner, with a fingerprint, a face or a PIN, every time it is used.
- A security key for the second step is asked for after the password, in place of a code from an authenticator app.
  Any FIDO security key works, including older ones without a PIN.

A passkey can also be used as the second step.
Like TOTP, a source user's keys are kept under the mount's path, so a new source user name or password keeps them; since a passkey signs in without the password, whoever added one can go on signing in to the mount after its password changes.
When a mount passes to someone else, turn its source user's second step off, as [Getting back in](#getting-back-in) describes, so that the former user's passkeys stop working.
A reload that changes the password of an account with keys logs [SW-WEB-KEYS-KEPT](troubleshooting.md#sw-web-keys-kept) as a reminder.
A user may have up to 20 keys, each with a name of up to 64 bytes, and may have TOTP and keys at once; after the password, the page then offers both.

Keys need server.state_dir, where Skywave keeps each key's ID and public key, never a secret, and server.public_url set to the address users open the web admin at: browsers allow keys only on an https address, or on http at localhost, and only with a domain name, not an IP address.
A key works only at the host of server.public_url, such as radio.example.com, and only from pages at its origin, or at an origin listed in server.trusted_origins with the same host; changing that host makes every key stop working.
When Skywave also serves the web admin on another TLS port of that host, such as https://radio.example.com:8443, list that origin in server.trusted_origins, and keys work there too: a key belongs to the host, not the port, so one added at either address works at both.
The Security keys page names every address keys work at.
Without either setting, the Security keys page says what is missing and the sign-in page offers no passkey.
When server.public_url is removed, or changed to an address keys cannot work at, a user whose only second step is a key cannot sign in: the password alone is never enough, and the page that follows it says what to do, as [SW-WEB-KEYS-UNUSABLE](troubleshooting.md#sw-web-keys-unusable) describes.
Adding a key and using one need JavaScript; with it off, the page says so, and a password with an authenticator app still works.

Adding a key asks for the password again, and for a code when TOTP is on, so that someone who took over a signed-in browser cannot add a key of their own; an administrator made to set up a second step, who has just given it, is not asked.
A user whose only second steps are keys has no code to give, so the page first asks to confirm one of those keys with the Confirm with a key button, which works for 5 minutes and for one change.
The key is then registered for the host of server.public_url, without asking which model it is.
Skywave asks the browser for no attestation, the statement of a key's make and model, and refuses an answer that carries one of another format than none, logging it as [SW-WEB-KEY-FAILED](troubleshooting.md#sw-web-key-failed); browsers send none when asked to, so every key they offer can be added.
Removing a key asks first, and for the same proof as adding one: the password, and a code when TOTP is on, or else one of the keys, confirmed with the Confirm with a key button.
A lost key is removed with another key or a code; without either, [skywave reset-two-step](#getting-back-in) or the administrator's reset of a source user's second step removes every key.
It removes the key from Skywave only: the device or password manager that holds a passkey keeps it and goes on offering it, until you delete it there.
Skywave refuses it then, and says on the sign-in page that it is not registered any more.
A passkey added again to the same device for the same account replaces the old one there.

When admin.require_two_step is set, the administrator may use a key instead of TOTP: TOTP can be turned off while a key is left, and the last key cannot be removed while TOTP is off.

## Getting back in

The administrator can turn off a source user's second step, TOTP and keys together, on the mount's page, after a page that asks first and asks for the administrator's password again.
That also signs the source user out everywhere.
Someone who has lost the app, the recovery codes and every key, including the administrator, gets back in with skywave reset-two-step, run on the server as the user Skywave runs as, which is skywave when it runs under the systemd unit:

```sh
sudo -u skywave -- skywave reset-two-step -config /etc/skywave/skywave.toml -admin
sudo -u skywave -- skywave reset-two-step -config /etc/skywave/skywave.toml -mount /live
```

-admin turns off the administrator's TOTP and removes their keys, and -mount does so for the source user of the mount it names; exactly one is needed, and -config names the configuration file, skywave.toml by default.
The command changes state.json in server.state_dir, and a running Skywave sees the change at the next sign-in, without a reload.
It takes turns with a running Skywave through the state directory's lock, so neither undoes a change the other is making; if Skywave held the lock for more than 10 seconds, the command fails and can be run again.
It refuses to run as another user than the one that owns the state directory, since the server could then no longer read the file.
The user then signs in with the password alone and can set TOTP and keys up again.

## Sessions

A successful sign-in opens a session, kept in memory, and sets a cookie named skywave-session that holds only a random token naming it.
The cookie is limited to /admin/, cannot be read by scripts, is not sent with requests that other sites start, and is sent only over TLS when the sign-in came over TLS or server.public_url is an https address, as when a proxy in front of Skywave ends TLS.
A session ends when its user signs out, after an hour without a request, twelve hours after the sign-in in any case, when Skywave restarts, and when a configuration reload changes the password hash or user name it signed in with, or removes its mount.
A form sent after that is not carried out; the sign-in page says so, and leads back to the form's page.
Adding a second step, TOTP, a security key or a passkey, also ends every other session of the same user, since those were opened without it.
Removing a key ends every other session of the same user as well, since that key may have opened them, and so does the administrator turning off a source user's second step on the mount's page.
skywave reset-two-step does not: sessions already open stay until they end as above.
At most 1000 sessions are kept, and at most 100 of one user; signing in once more ends that user's session used least recently when it is their limit, and otherwise, when all 1000 are open, the session used least recently of the user who has the most, so that the source users of many mounts cannot end the administrator's sessions.
Sign-ins and sign-outs are logged at info level with the user name, the mount of a source user, the client's address and, for a sign-in, a with field that says how the user signed in: a password, TOTP, a recovery code, a security key, or a passkey.

Every page is sent with Cache-Control no-store and headers that forbid showing it in a frame of another page and running any script but the web admin's own.
Every form uses POST, so forms that a page of another site makes a browser send are refused with status 403, as [Credentials](admin.md#credentials) describes.

## Limits on wrong passwords, codes and keys

Passwords are checked as for the JSON API, with the same backoff after repeated failures; a wrong one is logged as [SW-ADMIN-AUTH-FAILED](troubleshooting.md#sw-admin-auth-failed).

A wrong code is logged as [SW-WEB-TOTP-FAILED](troubleshooting.md#sw-web-totp-failed) and counts toward the same backoff per address as a wrong password.
Because the right password can lift that backoff, wrong codes are also counted per account: after five wrong codes in a row, codes for that account are refused for 15 minutes, logged as [SW-WEB-TOTP-LOCKED](troubleshooting.md#sw-web-totp-locked), and each further lock lasts twice as long as the one before, up to 24 hours, until a right code.
Wrong codes and locks are also forgotten once 24 hours have passed with no wrong code and no lock, so that occasional typos never add up to a lock.
Codes checked at the same moment count together: once the wrong codes so far and the codes being checked reach five, further codes for the account are refused until those checks end, so sending many codes at once gets no more of them checked.
The count is kept in memory and starts again when Skywave restarts.
The lock also keeps the account's real user out, and it can only happen to someone who knows the password or holds a signed-in session, since turning TOTP off and making new recovery codes ask for a code too: if it happens unexpectedly, change the password, which ends the account's sessions once Skywave has reloaded its configuration.

Each request to use a key carries a new random challenge, valid once and for five minutes.
Skywave keeps at most 1000 challenges started by signed-in sessions or waiting second steps, and apart from them at most 1000 for passkey sign-ins, which anyone may start, at most 16 of those for one address or IPv6 /64; starting one more drops the oldest of the same kind, or of the same address, so that passkey sign-ins never drop someone else's key registration or second step.
A session may have at most 4 challenges waiting and the sessions of one user at most 16; starting one more drops the oldest of that session or user, so that one user, however many challenges they start, never drops another user's.
A key that is not accepted is logged as [SW-WEB-KEY-FAILED](troubleshooting.md#sw-web-key-failed) and counts as a wrong code does, toward the backoff per address and, when it names an account, toward that account's lock.
A passkey answer whose signature or origin is wrong counts only toward the backoff per address: the account it names is not secret, so anyone could send one, and counting it would let them lock the owner out.
Skywave keeps each key's signature counter, and refuses a key whose counter goes backwards, a sign that it was copied.
A passkey signs in only while the account it belongs to can sign in with a password: while admin.password_hash is set for the administrator, and while the mount exists and has a source password for a source user.
