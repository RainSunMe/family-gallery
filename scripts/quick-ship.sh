#!/usr/bin/env bash
# Fast iteration channel: build here, ship directly to the machines.
#
# Why this exists
# ---------------
# A release tag goes through GitHub Actions, which builds three images on
# multi-arch runners: roughly ten minutes per round trip. While iterating on the
# analysis module that is the bottleneck, because most changes touch one small
# Go image that takes seconds to build here.
#
# The published tags are NOT touched. This is a side channel for a working
# machine, and the two properties that make it safe are:
#
#   1. It pushes nothing to a registry. Pushing a single-arch image to a tag that
#      CI also publishes (latest, 0.11.2) would replace a multi-arch manifest
#      with an amd64-only one and silently break arm64 for everyone else.
#   2. It uses the -local suffix, so a machine upgraded this way is visibly not
#      running a release.
#
# Usage:
#   scripts/quick-ship.sh app                    # build + ship the album
#   scripts/quick-ship.sh worker                 # build + ship the worker
#   scripts/quick-ship.sh face                   # build + ship the face service
#   scripts/quick-ship.sh all
#   scripts/quick-ship.sh app --no-deploy        # transfer only
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# Targets are ssh host aliases from your own ~/.ssh/config, not addresses. Set
# them here or in the environment; the defaults are deliberately generic so this
# file stays useful to anyone who clones the repository.
TARGET_APP="${TARGET_APP:-gallery-host}"
# A machine that is only reachable through a bastion can be shipped to as
# `jump -> host`; scp -J and ssh handle the hop. Leave TARGET_HOME_VIA empty when
# the target is directly reachable.
TARGET_HOME_VIA="${TARGET_HOME_VIA:-}"
TARGET_HOME="${TARGET_HOME:-analysis-host}"
# The deployment paths match compose.yaml and compose.worker.yaml. Override them
# when your layout differs.
REMOTE_APP_DIR="${REMOTE_APP_DIR:-/opt/family-gallery}"
REMOTE_WORKER_DIR="${REMOTE_WORKER_DIR:-/opt/family-gallery-analysis}"
TAG="${TAG:-local}"
what="${1:-all}"

log() { printf '\033[1;36m==>\033[0m %s\n' "$*"; }
now() { date +%s; }

# SSH_JUMP is either an ssh destination to hop through, or nothing. Keeping it as
# a separate word means the direct case does not need a second code path.
SSH_JUMP=""
if [ -n "$TARGET_HOME_VIA" ]; then
  SSH_JUMP="$TARGET_HOME_VIA"
fi

# reach_home runs a command on the analyst machine, going through the bastion when
# one is configured. 'bash -s' is how the callers feed a script over stdin.
reach_home() {
  if [ -n "$SSH_JUMP" ]; then
    ssh -o BatchMode=yes "$SSH_JUMP" "ssh -o BatchMode=yes $TARGET_HOME '$1'"
  else
    ssh -o BatchMode=yes "$TARGET_HOME" "$1"
  fi
}

build_app() {
  log "building app image"
  docker build -q -f "$REPO_ROOT/Dockerfile" -t "family-gallery:$TAG" "$REPO_ROOT" >/dev/null
}

build_worker() {
  log "building worker image"
  docker build -q -f "$REPO_ROOT/Dockerfile.worker" -t "family-gallery-worker:$TAG" "$REPO_ROOT" >/dev/null
}

build_face() {
  log "building face image"
  docker build -q -f "$REPO_ROOT/face/Dockerfile" -t "family-gallery-face:$TAG" "$REPO_ROOT/face" >/dev/null
}

# ship <image> <host> [jump]
#
# Save, compress and copy rather than piping through two ssh hops. A pipe through
# `ssh a ssh b 'gunzip | docker load'` loses the image's tags: the remote docker
# receives a stream with no repository name and stores it as <none>, after which
# compose cannot find the tag it was told to run.
ship() {
  local image="$1" host="$2" jump="${3:-}"
  local archive
  archive="$(mktemp -d)/image.tar"
  log "packing $(basename "$image")"
  docker save "$image" -o "$archive"
  gzip -1 -f "$archive"
  log "copying $(basename "$image") ($(du -h "$archive.gz" | cut -f1)) -> $host${jump:+ via $jump}"
  if [ -n "$jump" ]; then
    scp -q -o BatchMode=yes -J "$jump" "$archive.gz" "$host:/tmp/quick-ship.tar.gz"
  else
    scp -q -o BatchMode=yes "$archive.gz" "$host:/tmp/quick-ship.tar.gz"
  fi
  ssh -o BatchMode=yes "$host" 'gunzip -f /tmp/quick-ship.tar.gz 2>/dev/null || true; docker load -i /tmp/quick-ship.tar; rm -f /tmp/quick-ship.tar' | tail -1
  rm -rf "$(dirname "$archive")"
}

receive_worker() { ship "family-gallery-worker:$TAG" "$TARGET_HOME" "$TARGET_HOME_VIA"; }
receive_face()   { ship "family-gallery-face:$TAG"   "$TARGET_HOME" "$TARGET_HOME_VIA"; }

deploy_app() {
  log "restarting the album on $TARGET_APP"
  ssh -o BatchMode=yes "$TARGET_APP" 'bash -s' <<REMOTE
cd "$REMOTE_APP_DIR"
printf 'services:\n  gallery:\n    image: family-gallery:$TAG\n    pull_policy: never\n' > compose.local.yaml
if ! docker compose -f compose.yaml -f compose.local.yaml up -d --no-build >/tmp/up.log 2>&1; then
  tail -5 /tmp/up.log
  exit 1
fi
sleep 10
docker ps --filter name=gallery --format '{{.Image}} {{.Status}}'
REMOTE
}

# deploy_home <service>...
#
# The override names only the services just shipped. Listing one whose image is
# not on the machine makes compose try to pull it, and `family-gallery-face:local`
# does not exist in any registry — the failure reads like a login problem.
deploy_home() {
  local services=("$@")
  [ ${#services[@]} -gt 0 ] || return 0
  log "restarting ${services[*]} on $TARGET_HOME"
  local override='services:'
  local name
  for name in "${services[@]}"; do
    override+="
  $name:
    image: family-gallery-$name:$TAG
    pull_policy: never"
  done
  # Two paths, not one with an empty host in the middle: `ssh "" ssh b ...` fails
  # in a way that looks like an auth problem.
  if [ -n "$SSH_JUMP" ]; then
    printf '%s\n' "$override" | ssh -o BatchMode=yes "$SSH_JUMP" "ssh -o BatchMode=yes $TARGET_HOME 'cat > $REMOTE_WORKER_DIR/compose.local.yaml'"
    # The remote steps go over stdin as a script. Nesting three levels of quotes
    # to pass a --format string through `ssh a ssh b` is how the previous version
    # ended up running `docker ps` with an argument it does not accept.
    ssh -o BatchMode=yes "$SSH_JUMP" "ssh -o BatchMode=yes $TARGET_HOME 'bash -s'" <<REMOTE
cd "$REMOTE_WORKER_DIR"
if ! docker compose -f compose.worker.yaml -f compose.local.yaml up -d --remove-orphans >/tmp/up.log 2>&1; then
  tail -5 /tmp/up.log
  exit 1
fi
sleep 12
docker ps --filter name=gallery- --format '{{.Names}} {{.Image}}'
REMOTE
  else
    printf '%s\n' "$override" | ssh -o BatchMode=yes "$TARGET_HOME" "cat > $REMOTE_WORKER_DIR/compose.local.yaml"
    ssh -o BatchMode=yes "$TARGET_HOME" 'bash -s' <<REMOTE
cd "$REMOTE_WORKER_DIR"
if ! docker compose -f compose.worker.yaml -f compose.local.yaml up -d --remove-orphans >/tmp/up.log 2>&1; then
  tail -5 /tmp/up.log
  exit 1
fi
sleep 12
docker ps --filter name=gallery- --format '{{.Names}} {{.Image}}'
REMOTE
  fi
}

ship_app() {
  ship "family-gallery:$TAG" "$TARGET_APP"
  [ "${NO_DEPLOY:-0}" = 1 ] || deploy_app
}

ship_worker() {
  receive_worker
  [ "${NO_DEPLOY:-0}" = 1 ] || deploy_home worker
}

ship_face() {
  receive_face
  [ "${NO_DEPLOY:-0}" = 1 ] || deploy_home face
}

# --no-deploy is accepted anywhere in the arguments for convenience.
for arg in "$@"; do
  [ "$arg" = "--no-deploy" ] && NO_DEPLOY=1
done

start=$(now)
case "$what" in
  app)    build_app;    ship_app ;;
  worker) build_worker; ship_worker ;;
  face)   build_face;   ship_face ;;
  all)    build_app; build_worker; build_face
          ship_app
          receive_worker; receive_face
          [ "${NO_DEPLOY:-0}" = 1 ] || deploy_home worker face ;;
  *) echo "usage: $0 {app|worker|face|all} [--no-deploy]" >&2; exit 2 ;;
esac
log "done in $(( $(now) - start ))s"
