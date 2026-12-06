<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Monitoring Skywave

## Logs

skywave serve writes its log to standard error, one line per event. Each line holds a UTC timestamp with milliseconds, the level, a sentence saying what happened, and then fields in key=value form. A value is quoted when it contains spaces, quotes or equals signs. For example:

```text
2026-01-02T15:04:05.123Z INFO Listening for connections. address=192.0.2.10:8000
```

The levels are DEBUG, INFO, WARN and ERROR. This version writes INFO and above.

Every WARN and ERROR line carries a message ID in its id field, such as id=SW-LISTEN-FAILED. Each ID is explained in docs/troubleshooting.md.
