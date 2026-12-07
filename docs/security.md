<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Security

## Password hashing

Skywave stores passwords only as argon2id hashes, never as plain text. The hash-password subcommand makes a hash: it reads the password from the first line of standard input and prints the hash on standard output.

The hash is a single line in the PHC string format, for example:

```text
$argon2id$v=19$m=65536,t=3,p=4$<salt>$<hash>
```

Here m is the memory cost in KiB, t the number of passes and p the number of lanes. By default skywave hash-password uses 64 MiB, 3 passes and 4 lanes, the second recommended setting of RFC 9106, with a new random salt every time, so hashing the same password twice gives two different strings that both verify it.

Every check of a password against a hash uses the costs written in that hash, 64 MiB of memory for a fraction of a second with the defaults. Hashes made with different costs can be mixed in one configuration.

### Making a hash without showing the password

When standard input is a terminal, the password is visible as you type it. To keep it off the screen and out of your shell history, read it into a variable without echo, then pass it on standard input. In bash or zsh:

```sh
read -rs pw
printf '%s\n' "$pw" | skywave hash-password
unset pw
```

Never pass the password as a command-line argument: other users on the machine can see process arguments. skywave hash-password refuses arguments for that reason.

The password may be at most 1024 bytes. A trailing line ending, either a newline or a carriage return followed by a newline, is not part of the password.

### Choosing the costs

Three flags change the costs of a new hash:

- -memory sets the memory cost in MiB, from 1 to 1024. It must also be at least 8 KiB per lane.
- -time sets the number of passes, from 1 to 64.
- -threads sets the number of lanes, from 1 to 255.

skywave hash-password refuses values outside these bounds with a message naming the flag, and exits with status 2. For example, with the password in pw as shown above, this makes a hash that costs 128 MiB and 4 passes:

```sh
printf '%s\n' "$pw" | skywave hash-password -memory 128 -time 4
```

Raising the costs is rarely worth it. Every source connection and every metadata update checks the password against its hash, and Skywave runs at most two checks at a time. Higher costs make each check take longer and use more memory, so every connection takes longer to be accepted, and a flood of password guesses keeps both checks busy for longer, so real sources wait longer and are refused sooner once they have waited 10 seconds. With -memory 1024, two checks at once need 2 GiB of memory.

The main protection is a long random source password, not a high cost. A password of 20 or more random characters, such as one made by a password manager, cannot be guessed at any rate a network allows, whatever the costs.

## Source passwords

Every mount checks its source password against the argon2id hash in mount_defaults.source_password_hash, or in its own [[mount]] table if that sets one; docs/configuration.md describes the key. Checking a password costs the memory and time written in its hash, 64 MiB with the defaults, so Skywave checks at most two passwords at a time, and a source that waits longer than 10 seconds for its turn is refused. Every refusal is logged as SW-SOURCE-AUTH-FAILED, without the password.

The same user name and password authorize title updates for the mount through /admin/metadata, which docs/admin.md describes. Refusals there are logged as SW-METADATA-AUTH-FAILED, and are checked under the same limit of two at a time.

A source with the password in mount_defaults.source_password_hash can stream to any valid path that has no [[mount]] table, which creates a mount there. server.max_mounts limits how many such mounts exist at once, and setting it to 0 allows only the mounts listed in [[mount]] tables; docs/mounts-and-fallback.md describes this.

Sources send their password in plain text in a Basic Authorization header, and this version of Skywave does not support TLS. See docs/sources.md for how to keep it from being read on the network.
