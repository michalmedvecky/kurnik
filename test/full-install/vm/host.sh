#!/usr/bin/env bash
# In a fresh Ubuntu 24.04: steps 2 to 4 as the page says, with Docker and Go
# from their own sites, then a console; and what is left of it after a reboot.
# Usage: host.sh before | tools REPOSITORY COMMIT | after
set -u
KUBE=$(grep -oE '^KUBERNETES_VERSION=v[0-9.]+' ~/install.md | head -n 1 | cut -d= -f2)
CAPMOX_IMAGE=$(grep -oE 'capmox:v[0-9.]+-kurnik\.[0-9]+' ~/install.md | head -n 1)
tag=${CAPMOX_IMAGE#*:} tag=${tag%-kurnik*}
F=0; ok() { echo "CHECK OK: $*"; }; bad() { echo "CHECK FAILED: $*"; F=$((F+1)); }
export DEBIAN_FRONTEND=noninteractive NEEDRESTART_MODE=a
case $1 in
before)
  cloud-init status --wait >/dev/null
  echo "have: $(command -v docker go kind kubectl git make jq curl | paste -sd' ')"
  # docs.docker.com/engine/install/ubuntu
  sudo apt-get update -q >/dev/null; sudo apt-get install -yq ca-certificates curl >/dev/null
  sudo install -m 0755 -d /etc/apt/keyrings
  sudo curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc; sudo chmod a+r /etc/apt/keyrings/docker.asc
  echo "deb [arch=amd64 signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu noble stable" | sudo tee /etc/apt/sources.list.d/docker.list >/dev/null
  sudo apt-get update -q >/dev/null; sudo apt-get install -yq docker-ce docker-ce-cli containerd.io docker-buildx-plugin >/tmp/docker.log 2>&1 || tail /tmp/docker.log
  sudo usermod -aG docker "$USER"
  # go.dev/doc/install
  curl -fsSLo /tmp/go.tgz https://go.dev/dl/go1.26.12.linux-amd64.tar.gz && sudo rm -rf /usr/local/go && sudo tar -C /usr/local -xzf /tmp/go.tgz
  exit $F;;
tools) # a new login, as the page asks
  export PATH=$HOME/.local/bin:$PATH:/usr/local/go/bin
  set -e
  sudo apt-get update -q >/dev/null && sudo apt-get install -yq git make curl jq qemu-utils >/dev/null
  curl -fsSLo /tmp/kind https://github.com/kubernetes-sigs/kind/releases/download/v0.33.0/kind-linux-amd64
  curl -fsSLo /tmp/clusterctl https://github.com/kubernetes-sigs/cluster-api/releases/download/v1.15.0/clusterctl-linux-amd64
  curl -fsSLo /tmp/kubectl https://dl.k8s.io/release/$KUBE/bin/linux/amd64/kubectl
  # The page's line, as it is.
  if sudo install /tmp/kind /tmp/clusterctl /tmp/kubectl /usr/local/bin/; then ok "tools installed"; fi
  mkdir -p ~/.local/bin
  echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.bashrc
  for kv in max_user_instances=512 max_user_watches=524288; do
    k=fs.inotify.${kv%=*}; want=${kv#*=}; now=$(sysctl -n "$k")
    echo "$k = $(( now > want ? now : want ))"
  done | sudo tee /etc/sysctl.d/90-kurnik.conf && sudo sysctl --system >/dev/null
  set +e
  docker info --format '{{.ServerVersion}}'; kind version; clusterctl version; kubectl version --client; go version; jq --version
  sysctl fs.inotify.max_user_instances; docker buildx version
  sed -n '/^sudo tee .*kurnik-routes.service/,/^sudo systemctl daemon-reload/p' ~/install.md > /tmp/routes.sh
  bash -e /tmp/routes.sh && ok "routes unit installed from the page's block"
  git clone -q "https://github.com/$2" ~/src/kurnik && cd ~/src/kurnik && git checkout -q "$3" || exit 1
  go build -o ~/.local/bin/kurnik ./cmd/kurnik && ok "CLI built" || bad "go build"
  make docker-build IMG=kurnik-operator:dev >/tmp/op.log 2>&1 && ok "operator image" || { bad "operator image"; tail /tmp/op.log; }
  docker build -t kurnik-console:dev console/ >/tmp/con.log 2>&1 && ok "console image" || { bad "console image"; tail /tmp/con.log; }
  git clone -q --branch "$tag" https://github.com/ionos-cloud/cluster-api-provider-proxmox ~/src/capmox 2>/dev/null
  git -C ~/src/capmox apply ~/src/kurnik/patches/capmox-"$tag"/*.patch && docker build -t "$CAPMOX_IMAGE" ~/src/capmox >/tmp/capmox.log 2>&1 && ok "CAPMOX image" || { bad "CAPMOX image"; tail /tmp/capmox.log; }
  docker image inspect --format '{{.Id}}' kurnik-operator:dev kurnik-console:dev "$CAPMOX_IMAGE"
  kind create cluster --name host-test --wait 180s >/tmp/kind.log 2>&1 && ok "kind cluster" || { bad "kind"; tail /tmp/kind.log; }
  kurnik console --image kurnik-console:dev >/dev/null && ok "console started" || bad "console"
  df -h / | tail -1; free -g | sed -n 2p
  exit $F;;
after)
  export PATH=$HOME/.local/bin:$PATH
  echo "up since $(uptime -s)"
  for a in 198.51.100.20 203.0.113.20; do r=$(ip route get $a | head -1); case $r in *"via 192.0.2.11"*) ok "after the reboot: $r";; *) bad "route after the reboot: $r";; esac; done
  systemctl status kurnik-routes --no-pager | head -6
  v=$(sysctl -n fs.inotify.max_user_instances); [ "$v" -ge 512 ] && ok "inotify instances $v" || bad "inotify $v"
  for _ in $(seq 60); do kubectl --context kind-host-test get nodes 2>/dev/null | grep -q ' Ready' && break; sleep 5; done
  kubectl --context kind-host-test get nodes | grep -q ' Ready' && ok "kind cluster is back" || bad "kind cluster after the reboot"
  # The page: after a reboot, run it again.
  kurnik console --image kurnik-console:dev >/dev/null && ok "the console starts again" || bad "kurnik console after the reboot"
  exit $F;;
esac
