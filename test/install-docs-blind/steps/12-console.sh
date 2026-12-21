#!/usr/bin/env bash
# Step 12: the web console.
set -u
. ~/kurnik-install/lib.sh
logged console kurnik console --image kurnik-console:dev || skip "kurnik console, expected it to start"
tail -n 3 ~/logs/console.log
code() { curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:4466/; }
c=$(code)
if [ "$c" != 200 ]; then
  # DEVIATION: the page asks once; give the container a minute.
  echo "first answer: $c, trying for a minute"
  is200() { [ "$(code)" = 200 ]; }
  until_ok 60 is200; c=$(code)
fi
expect "http://127.0.0.1:4466/" 200 "$c"
[ "$c" = 200 ] || docker logs --tail 10 kurnik-console 2>&1 | cut -c1-200
l=$(ss -ltnH 'sport = :4466' | awk '{print $4}' | paste -sd' ')
expect "listens only on" 127.0.0.1:4466 "$l"
echo "not checked: the pages in the browser (tenant team-a, its quota, cluster web)"
# The skill: stop it after the check unless told to keep it.
if logged console-stop kurnik console --stop; then
  expect "containers after --stop" "" "$(docker ps -aq --filter name=kurnik-console)"
else bad "kurnik console --stop"; fi
exit 0
