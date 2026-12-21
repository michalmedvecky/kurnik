#!/usr/bin/env bash
# Step 2: tools and sysctl of the management host.
set -u
. ~/kurnik-install/lib.sh
echo "host: $(uname -m), $(nproc) CPUs, $(free -g | awk '/^Mem:/{print $2}') GiB memory, $(df -h --output=avail ~ | tail -1 | tr -d ' ') free disk"

# DEVIATION: noninteractive, waits for apt's lock.
apt_update || die "apt-get update"
logged apt-install sudo DEBIAN_FRONTEND=noninteractive NEEDRESTART_MODE=a apt-get -o DPkg::Lock::Timeout=600 install -y \
  git make curl jq qemu-utils || die "packages, expected an installation without errors"

# DEVIATION: the page downloads all three; a version within its range that is present stays.
have=$(kind version 2>/dev/null | grep -oE 'v[0-9.]+' | head -n 1)
if [ -z "$have" ] || ! ver_ge "${have#v}" 0.33.0; then
  echo "kind: ${have:-none}, installing v0.33.0"
  curl -fsSLo /tmp/kind https://github.com/kubernetes-sigs/kind/releases/download/v0.33.0/kind-linux-amd64 &&
    sudo install /tmp/kind /usr/local/bin/ || die "kind not installed"
fi
have=$(clusterctl version -o short 2>/dev/null)
case $have in v1.15.*) ;; *)
  echo "clusterctl: ${have:-none}, installing v1.15.0"
  curl -fsSLo /tmp/clusterctl https://github.com/kubernetes-sigs/cluster-api/releases/download/v1.15.0/clusterctl-linux-amd64 &&
    sudo install /tmp/clusterctl /usr/local/bin/ || die "clusterctl not installed";;
esac
have=$(kubectl version --client -o json 2>/dev/null | jq -r .clientVersion.gitVersion)
case $have in v1.35.*|v1.36.*|v1.37.*) ;; *)
  echo "kubectl: ${have:-none}, installing v1.36.7"
  curl -fsSLo /tmp/kubectl https://dl.k8s.io/release/v1.36.7/bin/linux/amd64/kubectl &&
    sudo install /tmp/kubectl /usr/local/bin/ || die "kubectl not installed";;
esac
# DEVIATION: the page gives no command for Go, only a link to go.dev/doc/install.
have=$(GOTOOLCHAIN=local go version 2>/dev/null | awk '{print substr($3, 3)}')
if [ -z "$have" ] || ! ver_ge "$have" 1.26.12; then
  echo "go: ${have:-none}, installing 1.26.12"
  tgz=go1.26.12.linux-amd64.tar.gz
  curl -fsSLo /tmp/$tgz https://go.dev/dl/$tgz || die "download of $tgz"
  want=$(curl -fsSL 'https://go.dev/dl/?mode=json&include=all' | jq -r --arg f "$tgz" '.[].files[] | select(.filename == $f) | .sha256')
  [ "$want" = "$(sha256sum /tmp/$tgz | cut -d' ' -f1)" ] || die "checksum of $tgz, expected '$want'"
  sudo rm -rf /usr/local/go && sudo tar -C /usr/local -xzf /tmp/$tgz || die "go not installed"
fi
hash -r

mkdir -p ~/.local/bin
# The scripts get the same PATH, and Go's, from lib.sh.
# shellcheck disable=SC2016
echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.bashrc

i=$(sysctl -n fs.inotify.max_user_instances); w=$(sysctl -n fs.inotify.max_user_watches)
if [ "$i" -lt 512 ] || [ "$w" -lt 524288 ]; then
  # DEVIATION: a value that is already higher than the page's is kept, not lowered.
  [ "$i" -lt 512 ] && i=512
  [ "$w" -lt 524288 ] && w=524288
  printf 'fs.inotify.max_user_instances = %s\nfs.inotify.max_user_watches = %s\n' "$i" "$w" |
    sudo tee /etc/sysctl.d/90-kurnik.conf >/dev/null && logged sysctl sudo sysctl --system
fi

v=$(docker info --format '{{.ServerVersion}}' 2>&1) && [ -n "$v" ] || die "docker, expected an answer without sudo, got '$v'"
ok "docker $v without sudo"
if v=$(docker buildx version 2>&1); then ok "buildx: $v"; else bad "buildx, expected it to be installed, got '$(head -n 1 <<<"$v")'"; fi
v=$(kind version | grep -oE 'v[0-9.]+' | head -n 1)
if ver_ge "${v#v}" 0.33.0; then ok "kind $v"; else bad "kind, expected v0.33 or later, got '$v'"; fi
v=$(clusterctl version -o short 2>/dev/null)
case $v in v1.15.*) ok "clusterctl $v";; *) bad "clusterctl, expected v1.15.x, got '$v'";; esac
v=$(kubectl version --client -o json | jq -r .clientVersion.gitVersion)
case $v in v1.35.*|v1.36.*|v1.37.*) ok "kubectl $v";; *) bad "kubectl, expected 1.35 to 1.37, got '$v'";; esac
v=$(go version | awk '{print substr($3, 3)}')
if [ -n "$v" ] && ver_ge "$v" 1.26.12; then ok "go $v"; else bad "go, expected 1.26.12 or later, got '$v'"; fi
ok "$(jq --version), $(git --version), $(qemu-img --version | head -n 1)"
for p in max_user_instances:512 max_user_watches:524288; do
  v=$(sysctl -n "fs.inotify.${p%:*}")
  if [ "$v" -ge "${p#*:}" ]; then ok "${p%:*} $v"; else bad "${p%:*}, expected ${p#*:} or more, got $v"; fi
done
if kind get clusters 2>/dev/null | grep -qx kurnik; then die "kind clusters, expected no 'kurnik', got one"; else ok "no kind cluster kurnik"; fi
expect "listeners on port 30443" "" "$(ss -ltn 'sport = :30443' | tail -n +2)"
expect "containers on port 30443" "" "$(docker ps -q --filter publish=30443)"
exit 0
