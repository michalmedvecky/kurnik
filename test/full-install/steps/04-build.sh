#!/usr/bin/env bash
# Step 4: the CLI and three images. Any failure here ends the installation.
set -u
. ~/kurnik-install/lib.sh
# DEVIATION: the commit under test, not the newest one.
logged clone-kurnik git clone "https://github.com/${GITHUB_REPOSITORY:-michalmedvecky/kurnik}" ~/src/kurnik || die "git clone of kurnik"
if [ -n "${GITHUB_SHA:-}" ]; then
  logged fetch git -C ~/src/kurnik fetch origin "$GITHUB_SHA" && logged checkout git -C ~/src/kurnik checkout FETCH_HEAD || die "git checkout of $GITHUB_SHA"
fi
cd ~/src/kurnik || exit 1
git log -1 --format='kurnik at %h, %cs'
logged go-build go build -o ~/.local/bin/kurnik ./cmd/kurnik || die "go build of the CLI"
logged operator-image make docker-build IMG=kurnik-operator:dev || die "operator image"
logged console-image docker build -t kurnik-console:dev console/ || die "console image"
tag=${CAPMOX_IMAGE#*:} tag=${tag%-kurnik*}
logged clone-capmox git clone --branch "$tag" https://github.com/ionos-cloud/cluster-api-provider-proxmox ~/src/capmox || die "git clone of CAPMOX"
logged capmox-patches git -C ~/src/capmox apply ~/src/kurnik/patches/capmox-"$tag"/*.patch || die "CAPMOX patches"
logged capmox-image docker build -t "$CAPMOX_IMAGE" ~/src/capmox || die "CAPMOX image"

expect "command -v kurnik" "$HOME/.local/bin/kurnik" "$(command -v kurnik)"
n=$(kurnik uninstall -h 2>&1 | grep -c -- '-all')
if [ "$n" -ge 1 ]; then ok "kurnik uninstall has --all ($n)"; else bad "kurnik uninstall -h, expected 1 or more lines with -all, got $n"; fi
expect "kurnik console -h" ok "$(kurnik console -h >/dev/null 2>&1 && echo ok)"
ids=$(docker image inspect --format '{{.Id}}' kurnik-operator:dev kurnik-console:dev "$CAPMOX_IMAGE")
[ "$(grep -c '^sha256:' <<<"$ids")" = 3 ] || die "images, expected three IDs, got '$ids'"
ok "three image IDs:"; echo "$ids"
# DEVIATION: the runner's disk is small.
docker builder prune -af | tail -n 1
exit 0
