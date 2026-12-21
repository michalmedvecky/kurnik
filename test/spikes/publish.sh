#!/usr/bin/env bash
# publish.sh FILE TITLE [CHUNKS]: shows the end of FILE as notices on the run.
set -uo pipefail
[ -f "$1" ] || exit 0
python3 -I - "$1" "$2" "${3:-9}" <<'PY'
import sys
text = open(sys.argv[1], errors="replace").read()
size, n = 3500, int(sys.argv[3])
chunks = [text[i:i + size] for i in range(0, len(text), size)][-n:]
for i, c in enumerate(chunks):
    c = c.replace("%", "%25").replace("\r", "%0D").replace("\n", "%0A")
    print(f"::notice title={sys.argv[2]} {i + 1}/{len(chunks)}::{c}")
PY
