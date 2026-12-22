#!/usr/bin/env bash
# Step 4: the CLI and three images. Any failure here ends the installation.
set -u
. ~/kurnik-install/lib.sh
logged clone-kurnik git clone https://github.com/michalmedvecky/kurnik ~/src/kurnik || die "git clone of kurnik"
cd ~/src/kurnik || exit 1
git log -1 --format='kurnik at %h, %cs'
logged go-build go build -o ~/.local/bin/kurnik ./cmd/kurnik || die "go build of the CLI"
logged operator-image make docker-build IMG=kurnik-operator:dev || die "operator image"
# The console as it will be: with the fixes of what the first run showed.
git fetch -q origin claude/console-real-install && git checkout -q FETCH_HEAD -- console
logged console-image docker build -t kurnik-console:dev console/ || die "console image"
logged clone-capmox git clone --branch v0.9.2 https://github.com/ionos-cloud/cluster-api-provider-proxmox ~/src/capmox || die "git clone of CAPMOX"
logged capmox-patches git -C ~/src/capmox apply ~/src/kurnik/patches/capmox-v0.9.2/*.patch || die "CAPMOX patches"
logged capmox-image docker build -t capmox:v0.9.2-kurnik.3 ~/src/capmox || die "CAPMOX image"

expect "command -v kurnik" "$HOME/.local/bin/kurnik" "$(command -v kurnik)"
n=$(kurnik uninstall -h 2>&1 | grep -c -- '-all')
if [ "$n" -ge 1 ]; then ok "kurnik uninstall has --all ($n)"; else bad "kurnik uninstall -h, expected 1 or more lines with -all, got $n"; fi
expect "kurnik console -h" ok "$(kurnik console -h >/dev/null 2>&1 && echo ok)"
ids=$(docker image inspect --format '{{.Id}}' kurnik-operator:dev kurnik-console:dev capmox:v0.9.2-kurnik.3)
[ "$(grep -c '^sha256:' <<<"$ids")" = 3 ] || die "images, expected three IDs, got '$ids'"
ok "three image IDs:"; echo "$ids"
exit 0
