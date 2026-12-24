#!/bin/bash
# Runs real sessions of Claude Code, Codex, opencode, dsh and dsh-tui in runc and in gVisor, side by side, and prints a table.
#
#   sudo bash test/agents/run.sh --out DIR [--rounds N] [--long SECONDS] [--agents a,b] [--jobs N] [--keep]
#   bash test/agents/run.sh --out DIR --runc-only      (no root, nothing installed: checks the test itself)
#
# Wants one x86_64 Linux machine with systemd, Docker, python3, curl, dpkg-deb and Internet, and a checkout of this repository.
# It uses no model and no key. For gVisor it puts the runsc package that the product pins into a folder of its own, adds ONE
# entry to the runtimes in Docker's configuration and reloads Docker (no container restarts). At the end it takes back all of
# it, the containers and the image; Docker's build cache stays. --keep leaves everything, and `run.sh --undo` takes it back.
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
chart=$here/../../deploy/charts/proxcloud-sandbox/templates/node.yaml
folder=/opt/proxcloud-test-agents
runtime=proxcloud-test-runsc
config=/etc/docker/daemon.json
die() { echo "run.sh: $*" >&2; exit 2; }

out='' keep='' runc_only='' undo='' pass=()
while [ $# -gt 0 ]; do
  case $1 in
    --out) out=${2:?}; shift 2 ;;
    --keep) keep=1; pass+=(--keep); shift ;;
    --runc-only) runc_only=1; shift ;;
    --undo) undo=1; shift ;;
    --rounds | --long | --agents | --jobs | --network) pass+=("$1" "${2:?}"); shift 2 ;;
    *) sed -n '2,11s/^# \{0,1\}//p' "$0"; exit 2 ;;
  esac
done

# Docker's configuration, changed by one key and nothing else. The file as it was comes back byte for byte, unless somebody
# changed it in the meantime: then only our key goes.
docker_config() {
  python3 - "$1" "$config" "$folder" "$runtime" <<'P'
import json, os, sys
action, config, folder, name = sys.argv[1:]
before, ours = folder + "/daemon.json.before", folder + "/daemon.json.ours"
now = open(config).read() if os.path.exists(config) else None

def write(path, text):
    mode = os.stat(path).st_mode & 0o777 if os.path.exists(path) else 0o644
    with open(path + ".pc-test", "w") as f:
        f.write(text)
    os.chmod(path + ".pc-test", mode)
    os.replace(path + ".pc-test", path)

if action == "add":
    value = json.loads(now or "{}")
    if name in value.get("runtimes", {}):
        sys.exit(f"{config} has {name} already: run.sh --undo first")
    # As node-setup writes /etc/containerd/runsc.toml: platform systrap, allow-suid true, everything else runsc's default.
    value.setdefault("runtimes", {})[name] = {"path": folder + "/usr/bin/runsc", "runtimeArgs": ["--platform=systrap", "--allow-suid=true"]}
    text = json.dumps(value, indent=2) + "\n"
    if now is not None:
        write(before, now)
    write(ours, text)
    write(config, text)
elif os.path.exists(ours) and now is not None:
    if now != open(ours).read():
        value = json.loads(now)
        value.get("runtimes", {}).pop(name, None)
        if not value.get("runtimes", True):
            del value["runtimes"]
        write(config, json.dumps(value, indent=2) + "\n")
    elif os.path.exists(before):
        write(config, open(before).read())
    else:
        os.remove(config)
P
}

take_back() {
  ids=$(docker ps -aq --filter label=proxcloud.test-agents)
  [ -z "$ids" ] || docker rm -f $ids >/dev/null
  ids=$(docker images -q --filter label=proxcloud.test-agents | sort -u)
  [ -z "$ids" ] || docker rmi -f $ids >/dev/null
  [ -d "$folder" ] || return 0
  docker_config remove
  systemctl reload docker || echo "run.sh: Docker did not reload; look at $config" >&2
  [ ! -f "$folder/max_map_count" ] || sysctl -q -w "vm.max_map_count=$(cat "$folder/max_map_count")"
  rm -rf "$folder"
}

command -v docker >/dev/null && docker info >/dev/null 2>&1 || die "Docker does not answer"
command -v python3 >/dev/null || die "python3 is missing"
if [ -n "$undo" ]; then
  [ "$(id -u)" = 0 ] || die "run it as root"
  take_back
  exit 0
fi
[ -n "$out" ] || die "--out DIR is missing"
mkdir -p "$out" && out=$(cd "$out" && pwd)
{ date -u; uname -a; docker version --format 'Docker {{.Server.Version}}'; nproc; free -m; } > "$out/machine.txt"

if [ -n "$runc_only" ]; then
  exec python3 "$here/run.py" --out "$out" --runtimes runc "${pass[@]}"
fi

[ "$(id -u)" = 0 ] || die "run it as root, or with --runc-only"
[ "$(uname -m)" = x86_64 ] || die "the pinned runsc package is for x86_64"
for tool in curl dpkg-deb systemctl; do command -v $tool >/dev/null || die "$tool is missing"; done
[ -f "$chart" ] || die "run it from a checkout: the pins of runsc are read from $chart"
version=$(sed -n 's/.*name: RUNSC_VERSION, value: "\([0-9.]*\)".*/\1/p' "$chart")
sha=$(sed -n 's/.*name: RUNSC_SHA256, value: "\([0-9a-f]*\)".*/\1/p' "$chart")
[ -n "$version" ] && [ ${#sha} = 64 ] || die "no pins of runsc in $chart"
[ ! -e "$folder" ] || die "$folder is left from another run: run.sh --undo"

trap '[ -n "$keep" ] || take_back' EXIT
trap '[ -z "${child:-}" ] || { kill -TERM "$child"; wait "$child"; }; exit 130' INT TERM
mkdir -p "$folder"
curl -fsSL --retry 3 -o "$folder/runsc.deb" "https://storage.googleapis.com/gvisor/releases/pool/$version/binary-amd64/runsc.deb"
echo "$sha  $folder/runsc.deb" | sha256sum -c - >/dev/null || die "the checksum of runsc.deb is wrong"
dpkg-deb -x "$folder/runsc.deb" "$folder" # unpacked, not installed: no package, no file outside the folder
"$folder/usr/bin/runsc" --version | tee -a "$out/machine.txt"
# As node-setup does on a sandbox machine.
if [ "$(sysctl -n vm.max_map_count)" -lt 4194304 ]; then
  sysctl -n vm.max_map_count > "$folder/max_map_count"
  sysctl -q -w vm.max_map_count=4194304
fi
docker_config add
systemctl reload docker
for _ in $(seq 20); do docker info --format '{{json .Runtimes}}' | grep -q "\"$runtime\"" && break; sleep 0.5; done
docker info --format '{{json .Runtimes}}' | grep -q "\"$runtime\"" || die "Docker did not take the runtime from $config"

python3 "$here/run.py" --out "$out" --runtimes "runc=runc,runsc=$runtime" "${pass[@]}" &
child=$!
wait "$child" && code=0 || code=$?
[ -z "$keep" ] || echo "kept: $folder, the runtime $runtime, the containers and the image. 'sudo bash $0 --undo' removes them." >&2
exit "$code"
