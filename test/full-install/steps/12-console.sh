#!/usr/bin/env bash
# Step 12: the web console.
set -u
. ~/kurnik-install/lib.sh
image=(--image kurnik-console:dev); [ -z "${RELEASE:-}" ] || image=()
logged console kurnik console "${image[@]}" || skip "kurnik console, expected it to start"
url=$(console_url console)
[ -n "$url" ] || skip "kurnik console, expected its address, got none"
# The address is a secret: on standard input, not on the command line or in the log.
code() { printf 'url = "%s"\n' "$1" | curl -s -o /dev/null -w '%{http_code}' -K -; }
expect "the console at its address" 200 "$(code "$url")"
expect "the console without the random path" 404 "$(code http://127.0.0.1:4466/)"
l=$(ss -ltnH 'sport = :4466' | awk '{print $4}' | paste -sd' ')
expect "listens only on" 127.0.0.1:4466 "$l"
exit 0
