#!/usr/bin/env bash
# install.md step 4, first line: get the repository (the build script of step 6 is in it).
set -u
export GIT_TERMINAL_PROMPT=0
mkdir -p ~/logs
[ -d ~/src/kurnik/.git ] && { echo "note: ~/src/kurnik exists already, used as it is"; exit 0; }
# DEVIATION: only the clone of step 4 here; the page does not say that step 6 on another machine needs it.
git clone https://github.com/michalmedvecky/kurnik ~/src/kurnik >~/logs/clone.log 2>&1 && cd ~/src/kurnik \
  || { echo "CHECK FAILED: clone of the repository"; tail -20 ~/logs/clone.log; exit 1; }
[ -x test/nested/node-image.sh ] && echo "CHECK OK: test/nested/node-image.sh is there, commit $(git rev-parse --short HEAD)" \
  || { echo "CHECK FAILED: test/nested/node-image.sh, expected an executable script, got none"; exit 1; }
