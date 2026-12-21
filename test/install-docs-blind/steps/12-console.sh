#!/usr/bin/env bash
# install.md step 12: the web console.
set -u
. ~/kurnik-install/lib.sh
kurnik console --image kurnik-console:dev >~/logs/console.log 2>&1 </dev/null; rc=$?
tail -10 ~/logs/console.log | cut -c1-300
[ $rc = 0 ] || bad "kurnik console" "exit 0" "exit $rc"
code=$(curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:4466/)
if [ "$code" != 200 ]; then   # DEVIATION: the page does not say that it may need a moment
  echo "the first answer was $code, trying for a minute"
  for _ in $(seq 20); do sleep 3; code=$(curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:4466/); [ "$code" = 200 ] && break; done
fi
eq "console" 200 "$code"
[ "$code" = 200 ] || docker logs --tail 10 kurnik-console 2>&1 | cut -c1-200
l=$(ss -ltnH 'sport = :4466' | awk '{print $4}' | tr '\n' ' ')
eq "listens on 127.0.0.1 only" "127.0.0.1:4466 " "$l"
echo "NOT CHECKED, needs a browser: the kurnik entry in the sidebar, tenant team-a with its quota, the cluster web"
# SKILL.md: stop the console after its check unless told to keep it.
kurnik console --stop 2>&1 | tail -3
eq "console container after --stop" "" "$(docker ps -aq --filter name=kurnik-console)"
