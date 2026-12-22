#!/usr/bin/env bash
# Prints what the lab suite's log says happened: the tests' results and
# messages, without the progress lines ("... after 10s"). Of a message with
# more lines, such as a command's output, the last four stay: the error is there.
set -euo pipefail
awk '
function flush(  i) { if (keep) for (i = (n > 4 ? n - 3 : 1); i <= n; i++) print more[i]; n = 0 }
/^        / { more[++n] = $0; next }
{ flush(); keep = (/^panic: |^\t+Test.* \(.*\)$/ ||
    (/_test\.go:[0-9]+:|^--- |^ +--- (FAIL|SKIP)|^(ok|FAIL)/ && !/ after [0-9hms.]+$/)); if (keep) print }
END { flush() }' "${1:?usage: results.sh LOG}"
