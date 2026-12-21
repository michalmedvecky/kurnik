#!/usr/bin/env bash
# install.md step 4: build kurnik. Output goes to ~/logs.
set -u
. ~/kurnik-install/lib.sh
[ -e ~/src/kurnik ] && { bad "clone target src/kurnik" "not there on a fresh machine" "it exists"; exit 1; }
run clone git clone https://github.com/michalmedvecky/kurnik ~/src/kurnik && cd ~/src/kurnik || exit 1
echo "commit $(git rev-parse --short HEAD)"
run build-cli go build -o ~/.local/bin/kurnik ./cmd/kurnik || exit 1
run build-operator make docker-build IMG=kurnik-operator:dev || exit 1
run build-console docker build -t kurnik-console:dev console/ || echo "going on: only step 12 needs the console image"
run clone-capmox git clone --branch v0.9.2 https://github.com/ionos-cloud/cluster-api-provider-proxmox ~/src/capmox || exit 1
run patch-capmox git -C ~/src/capmox apply ~/src/kurnik/patches/capmox-v0.9.2/*.patch || exit 1
run build-capmox docker build -t capmox:v0.9.2-kurnik.3 ~/src/capmox || exit 1

echo "--- check"
eq "kurnik on PATH" "$HOME/.local/bin/kurnik" "$(command -v kurnik)"
# The page expects ~/.local/bin on the PATH; say whether a plain login shell would have it.
echo "a login shell finds: $(env -i HOME="$HOME" USER="$(id -un)" bash -lc 'command -v kurnik' 2>/dev/null || echo nothing)"
n=$(kurnik uninstall -h 2>&1 | grep -c -- '-all')
if [ "$n" -ge 1 ]; then ok "kurnik uninstall has --all"; else bad "kurnik uninstall -h" "1 or more lines with -all" "$n"; fi
eq "kurnik console -h" ok "$(kurnik console -h >/dev/null 2>&1 && echo ok)"
ids=$(docker image inspect --format '{{.Id}}' kurnik-operator:dev kurnik-console:dev capmox:v0.9.2-kurnik.3 2>&1); echo "$ids"
eq "image IDs" 3 "$(grep -c '^sha256:' <<<"$ids")"
