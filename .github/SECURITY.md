<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Reporting a vulnerability

This page is about security problems in Skywave itself.
To protect a server you run, with HTTPS, passwords and limits, read [Securing a server](https://github.com/xogium/skywave/blob/main/docs/security.md) instead.

Please do not open a public issue for a vulnerability: everybody can read it before there is a fix.
Report it in private instead, in one of two ways:

- with GitHub's [private report form](https://github.com/xogium/skywave/security/advisories/new), which needs a GitHub account;
- by email to contact@xogium.me, with "Skywave security" in the subject.

## What to send

- The version, as skywave version prints it.
- The operating system, and the proxy in front of Skywave, if there is one.
- What someone can do with the problem, and what they need for it, such as a source password or only network access.
- The steps or the request that show it, and the part of the configuration they need.

Leave out real passwords, password hashes, keys and listeners' addresses.

## What counts

For example, report privately:

- a way past a password, a second step, a signed link, an address list or a webhook's refusal;
- a request or a stream that crashes Skywave, or makes it use memory or processor time without limit;
- a secret that appears in a log, a page or an answer;
- a way to read or write files that the configuration does not name.

A mistake in the documentation that leads to an unsafe setup counts too.
Anything else is an ordinary bug, for the [public issues](https://github.com/xogium/skywave/issues).

## Which versions get fixes

Skywave is in early development, so fixes go into the main branch and the next release only.
