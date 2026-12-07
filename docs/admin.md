<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Administration endpoints

Besides mount paths, Skywave answers requests on the endpoints listed here. Every other path that is not a mount is answered with status 404.

## GET /admin/metadata

Sets the title of a mount, the way Icecast-compatible sources and tools such as Liquidsoap do. docs/metadata.md describes how listeners receive the title.

The request is a GET with these query parameters:

- mount is the mount's path, such as /live, with its leading slash. It is required.
- mode must be updinfo. It is required.
- song is the new title. It is required, and may be empty to clear the title.
- charset is optional and names the character set of song. UTF-8, ISO-8859-1 and windows-1252 are accepted, in any letter case, as are utf8, latin1, latin-1 and cp1252. Without it, song is read as UTF-8, or as windows-1252 if it is not valid UTF-8, as some older encoders send.

Text labeled ISO-8859-1, latin1 or latin-1 is read as windows-1252, the way the WHATWG Encoding Standard treats the iso-8859-1 label, because encoders that say Latin-1 usually send their system's windows-1252 text. The two differ only in the bytes 0x80 to 0x9F, which windows-1252 uses for characters such as curly quotation marks, dashes, the ellipsis and the euro sign. The five bytes in that range that windows-1252 leaves undefined, 0x81, 0x8D, 0x8F, 0x90 and 0x9D, become control characters, which Skywave then turns into spaces like any other control character.

The request must carry the mount's source user name and password in a Basic Authorization header: the same credentials a source uses to stream to that mount. The password is checked the same way, as docs/security.md describes. An update with the same credentials as a successful check in the last 15 minutes is accepted without checking the password with argon2id again, as encoders send one with every song change.

The title belongs to the source currently streaming to the mount, and applies to the audio it sends from then on: listeners receive it together with that audio, as docs/metadata.md describes. Another source's stream starts without a title, so a new source has none until it sends one. While the mount waits for a source to come back, within its reconnect_grace, listeners keep the last title, but it cannot be changed, since no source is streaming.

Skywave answers with a one-line plain text body and one of these statuses:

- 200 when the title was set. The body is "The title was updated." Setting the title the mount already has changes nothing for listeners.
- 400 when mount, mode or song is missing, mode is not updinfo, or charset names a character set Skywave does not support. The body says which.
- 401, with a WWW-Authenticate header, when the request has no credentials or wrong ones. This is logged as SW-METADATA-AUTH-FAILED.
- 429, with a Retry-After header giving the seconds to wait, when too many wrong user names or passwords came from the client's address, as docs/security.md describes. The password is not checked. The start of the backoff is logged once as SW-AUTH-BACKOFF.
- 404 when no mount exists at that path.
- 405, with an Allow header, for any method other than GET.
- 409 when the mount exists but no source is streaming to it, so there is no title to set.

Every refusal other than 401, 405 and 429 is logged as SW-METADATA-REFUSED. A successful update is logged at info level with the new title.

For example, with curl:

```sh
curl -u source:PASSWORD 'http://localhost:8000/admin/metadata?mount=/live&mode=updinfo&song=Artist%20-%20Title'
```

Replace PASSWORD with the mount's source password. The title must be URL-encoded; curl --get with --data-urlencode song=... does this for you.
