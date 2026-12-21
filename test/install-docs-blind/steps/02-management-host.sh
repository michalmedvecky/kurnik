#!/usr/bin/env bash
# install.md step 2: prepare the management host.
set -u
. ~/kurnik-install/lib.sh
echo "host: $(nproc) CPUs, $(free -g | awk '/^Mem/{print $2}') GiB memory, $(df -BG --output=avail ~ | tail -1 | tr -d ' ') free"
for t in docker kind kubectl clusterctl go git make curl jq qemu-img; do printf '%s: %s\n' "$t" "$(command -v $t || echo missing)"; done
# DEVIATION: the page names the tools and versions; every install command below is mine.
run apt sudo sh -c 'apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y git make curl jq qemu-utils ca-certificates' || exit 1
atleast() { [ -n "$2" ] && [ "$(printf '%s\n%s\n' "$1" "$2" | sort -V | head -1)" = "$1" ]; }   # atleast <min> <have>
get() { curl -fsSL --retry 3 -o "$2" "$1" || { bad "download $1" "a file" "an error"; exit 1; }; }
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
num() { grep -oE '[0-9]+\.[0-9]+(\.[0-9]+)?' | head -1; }

if ! atleast 0.33 "$(kind version 2>/dev/null | num)"; then
  get https://github.com/kubernetes-sigs/kind/releases/download/v0.33.0/kind-linux-amd64 "$T/kind"
  get https://github.com/kubernetes-sigs/kind/releases/download/v0.33.0/kind-linux-amd64.sha256sum "$T/kind.sum"
  echo "$(cut -d' ' -f1 "$T/kind.sum")  $T/kind" | sha256sum -c --quiet || exit 1
  sudo install -m 755 "$T/kind" /usr/local/bin/kind
fi
# The page gives no kubectl version; v1.36.7 is the Kubernetes version it uses (skew rule: one minor either way).
if ! atleast 1.35 "$(kubectl version --client 2>/dev/null | num)"; then
  get https://dl.k8s.io/release/v1.36.7/bin/linux/amd64/kubectl "$T/kubectl"
  get https://dl.k8s.io/release/v1.36.7/bin/linux/amd64/kubectl.sha256 "$T/kubectl.sum"
  echo "$(cat "$T/kubectl.sum")  $T/kubectl" | sha256sum -c --quiet || exit 1
  sudo install -m 755 "$T/kubectl" /usr/local/bin/kubectl
fi
case "$(clusterctl version -o short 2>/dev/null)" in v1.15.*) ;; *)
  get https://github.com/kubernetes-sigs/cluster-api/releases/download/v1.15.1/clusterctl-linux-amd64 "$T/clusterctl"
  sudo install -m 755 "$T/clusterctl" /usr/local/bin/clusterctl ;;
esac
if ! atleast 1.26.12 "$(GOTOOLCHAIN=local go version 2>/dev/null | num)"; then
  get https://go.dev/dl/go1.26.12.linux-amd64.tar.gz "$T/go.tgz"
  get 'https://go.dev/dl/?mode=json&include=all' "$T/go.json"
  sum=$(jq -r '.[].files[] | select(.filename == "go1.26.12.linux-amd64.tar.gz") | .sha256' "$T/go.json")
  echo "$sum  $T/go.tgz" | sha256sum -c --quiet || exit 1
  sudo rm -rf /usr/local/go && sudo tar -C /usr/local -xzf "$T/go.tgz"
  # Older go or gofmt earlier on the PATH must not win.
  sudo ln -sf /usr/local/go/bin/go /usr/local/bin/go; sudo ln -sf /usr/local/go/bin/gofmt /usr/local/bin/gofmt
fi
hash -r
# DEVIATION: the page does not mention buildx; Dockerfiles often need it and Ubuntu's docker.io comes without it.
if ! docker buildx version >/dev/null 2>&1; then
  echo "note: docker buildx is missing, installing it"
  run buildx sudo sh -c 'DEBIAN_FRONTEND=noninteractive apt-get install -y docker-buildx || DEBIAN_FRONTEND=noninteractive apt-get install -y docker-buildx-plugin'
fi

printf 'fs.inotify.max_user_instances = 512\nfs.inotify.max_user_watches = 524288\n' |
  sudo tee /etc/sysctl.d/90-kurnik.conf >/dev/null && sudo sysctl --system >~/logs/sysctl.log 2>&1

echo "--- check"
d=$(docker info --format '{{.ServerVersion}}' 2>&1) && ok "docker answers without sudo: $d" || { bad "docker info" "a version" "$d"; exit 1; }
kind version; clusterctl version -o short; kubectl version --client; go version; jq --version; qemu-img --version | head -1; git --version; make --version | head -1
atleast 0.33 "$(kind version | num)" && ok "kind 0.33 or later" || bad "kind" "0.33 or later" "$(kind version)"
has "clusterctl v1.15" v1.15. "$(clusterctl version -o short 2>&1)"
atleast 1.26.12 "$(go version | num)" && ok "Go 1.26.12 or later" || bad "Go" "1.26.12 or later" "$(go version)"
eq "inotify instances" 512 "$(sysctl -n fs.inotify.max_user_instances)"
eq "inotify watches" 524288 "$(sysctl -n fs.inotify.max_user_watches)"
if kind get clusters 2>/dev/null | grep -qx kurnik; then bad "kind clusters" 'no "kurnik"' kurnik; exit 1; else ok "no kind cluster kurnik"; fi
s=$(ss -ltn 'sport = :30443' | tail -n +2); c=$(docker ps -q --filter publish=30443)
if [ -z "$s$c" ]; then ok "port 30443 is free"; else bad "port 30443" "free" "$s $c"; exit 1; fi
