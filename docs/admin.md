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
- charset is optional and names the character set of song. UTF-8 and ISO-8859-1 are accepted, in any letter case, as are utf8, latin1 and latin-1. Without it, song is read as UTF-8, or as ISO-8859-1 if it is not valid UTF-8, as some older encoders send.

The request must carry the mount's source user name and password in a Basic Authorization header: the same credentials a source uses to stream to that mount. The password is checked the same way, as docs/security.md describes.

The title belongs to the source currently streaming to the mount. It is cleared when that source disconnects or another source takes the mount over, so a new source starts without a title.

Skywave answers with a one-line plain text body and one of these statuses:

- 200 when the title was set. The body is "The title was updated." Setting the title the mount already has changes nothing for listeners.
- 400 when mount, mode or song is missing, mode is not updinfo, or charset names a character set Skywave does not support. The body says which.
- 401, with a WWW-Authenticate header, when the request has no credentials or wrong ones. This is logged as SW-METADATA-AUTH-FAILED.
- 404 when no mount exists at that path.
- 405, with an Allow header, for any method other than GET.
- 409 when the mount exists but no source is streaming to it, so there is no title to set.

Every refusal other than 401 and 405 is logged as SW-METADATA-REFUSED. A successful update is logged at info level with the new title.

For example, with curl:

```sh
curl -u source:PASSWORD 'http://localhost:8000/admin/metadata?mount=/live&mode=updinfo&song=Artist%20-%20Title'
```

Replace PASSWORD with the mount's source password. The title must be URL-encoded; curl --get with --data-urlencode song=... does this for you.
