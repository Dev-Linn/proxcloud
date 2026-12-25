#!/usr/bin/env bash
# ProxCloud portal on one host with Docker Compose: install, upgrade, status, backup, uninstall.
# Operator guide: README.md next to this file.
set -euo pipefail
umask 077
# Every check of an argument below is a bracket range ([0-9a-f], [a-z0-9]): in a UTF-8 locale those also match
# letters and digits outside ASCII (dev-éééééééé passed as a version), in C they are ASCII alone.
export LC_ALL=C

# Release pin of the proxcloud-{api,web,admin} images. Kept equal to the chart appVersion by
# .github/scripts/tests/test_release_policy.py.
DEFAULT_VERSION="v0.17.1"

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
cd "$DIR"
ENV_FILE=.env
TLS_MODES="internal acme-http acme-dns-cloudflare"
SECRET_KEYS="PG_PASSWORD KEYCLOAK_DB_PASSWORD KC_ADMIN_PASSWORD SSO_CLIENT_SECRET ENCRYPTION_KEY"
# TLS mode internal: the site CA (a secret like .env, never mounted) and Traefik's key and certificate (internal_tls).
CA_CRT=portal-ca.crt CA_KEY=portal-ca.key PORTAL_PEM=traefik-tls/portal.pem

usage() {
  cat <<'EOF'
Usage: proxcloud-up.sh [install] [options]
       proxcloud-up.sh upgrade <version> | status | backup | uninstall [--purge]

install (default) is idempotent: it asks only for what is missing, keeps the secrets already in
.env, and may be re-run to change a hostname, the TLS mode or the ports.

  --domain <d>                 base domain: app.<d>, admin.<d>, api.<d>, id.<d>
  --app-host <h> --admin-host <h> --api-host <h> --auth-host <h>
                               the four hostnames, one by one (each overrides --domain)
  --tls <mode>                 internal | acme-http | acme-dns-cloudflare
  --acme-email <e>             Let's Encrypt account email (acme modes)
  --cloudflare-token-file <f>  Cloudflare API token file, copied to ./cf-token (or CF_DNS_API_TOKEN)
  --acme-dns-disable-ans-checks
                               acme-dns-cloudflare: do not look the challenge record up at the zone's
                               authoritative name servers, for a network that answers DNS itself and
                               refuses those look-ups ("returned REFUSED"), and wait 60 s instead; off by default
  --operator-email <e>         first operator, created in Keycloak realm master
  --version <vX.Y.Z>           ProxCloud release of a first install (default: the pinned release).
                               Afterwards the release changes with: upgrade <version>.
                               dev-<sha> names a development build, not a release: for testing only
  --http-port <n> --https-port <n>   host ports (default 80 and 443)
  --project-name <n>           Compose project name (default proxcloud-prod; fixed after the first install)
  --template-updates           turn on VM template updates (import, smoke test, publish); off by default
  --scheduler                  turn on the job scheduler: resource sync, and usage is charged and bills
                               are issued and collected on a timer; off by default. Needs a release
                               after v0.6.0
  --managed-services           let the operator console provision managed Kubernetes and databases
                               on Proxmox (the platform job); off by default. Implies --template-updates
                               (the job imports the node images). Needs ProxCloud v0.8.0 or later,
                               or a dev-<sha> build. When it is turned on and no gateway address is set,
                               install asks for one (--cluster-gateway); without a terminal it takes this
                               host's own address if that is private
  --cluster-gateway <address>  serve the gateway of the managed clusters' controllers (block volumes and load
                               balancers) on <address>:8444, an IPv4 address of this host the platform
                               cluster's nodes reach; published there only, with a certificate the API makes
                               itself. Off unless managed services are turned on (above). Needs ProxCloud
                               v0.11.0 or later, or a dev-<sha> build
  --no-maintenance             stop the portal's own upkeep, which charges nothing and is on by default:
                               to start a restored database (README.md, Restore)
  --maintenance                start it again
  --no-template-updates, --no-scheduler, --no-managed-services, --no-cluster-gateway,
  --no-acme-dns-disable-ans-checks
                               turn one off again. Without its flag an option keeps the value in .env

Common:
  --yes        answer yes to confirmations (uninstall)
  --purge      uninstall only: also delete the volumes (database, Keycloak, certificates)
  --dry-run    print the docker commands and write what .env would become to .env.dry-run;
               runs nothing, checks no host state (it reads this host's own address, no more),
               leaves .env and the install untouched
  -h, --help

Environment, same meaning as the flags: PROXCLOUD_DOMAIN, PROXCLOUD_APP_HOST, PROXCLOUD_ADMIN_HOST,
PROXCLOUD_API_HOST, PROXCLOUD_AUTH_HOST, PROXCLOUD_TLS_MODE, PROXCLOUD_ACME_EMAIL,
PROXCLOUD_OPERATOR_EMAIL, PROXCLOUD_VERSION, CF_DNS_API_TOKEN. DO_NOT_TRACK=1 is written to .env and
turns the update check off. No other variable of the calling shell reaches Compose: the stack runs with
the values in .env.
EOF
}

die() { echo "error: $*" >&2; exit 1; }
warn() { echo "warning: $*" >&2; }

# ---- .env: plain KEY=VALUE lines. Every value is validated below, so none needs quoting. ----
env_get() { [ -f "$ENV_FILE" ] && sed -n "s/^$1=//p" "$ENV_FILE" | tail -n 1; return 0; }

env_set() { # KEY VALUE: replace the line or append it; every other line is kept
  local tmp
  tmp="$(mktemp "$ENV_FILE.XXXXXX")"
  awk -v k="$1" -v v="$2" '
    index($0, k "=") == 1 { print k "=" v; done = 1; next }
    { print }
    END { if (!done) print k "=" v }' "$ENV_FILE" > "$tmp"
  mv "$tmp" "$ENV_FILE"
}

env_del() { # KEY: drop its line
  local tmp
  tmp="$(mktemp "$ENV_FILE.XXXXXX")"
  grep -v "^$1=" "$ENV_FILE" > "$tmp" || true
  mv "$tmp" "$ENV_FILE"
}

gen_hex() { head -c "$1" /dev/urandom | od -An -tx1 | tr -d ' \n'; }

first() { # the first non-empty argument
  local v
  for v in "$@"; do
    if [ -n "$v" ]; then printf '%s' "$v"; return 0; fi
  done
}

ask() { # PROMPT [DEFAULT]: empty when stdin is not a terminal
  local answer=""
  [ -t 0 ] || return 0
  read -r -p "$1${2:+ [$2]}: " answer || true
  printf '%s' "${answer:-${2:-}}"
}

confirm() { # PROMPT EXPECTED: true with --yes, or when the terminal answer equals EXPECTED
  local answer=""
  [ "$ASSUME_YES" = 1 ] && return 0
  [ -t 0 ] || die "not a terminal: pass --yes to confirm"
  read -r -p "$1 " answer || true
  [ "$answer" = "$2" ]
}

lower() { printf '%s' "$1" | tr '[:upper:]' '[:lower:]'; }
is_host() { [[ "$1" =~ ^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$ ]]; }
is_email() { [[ "$1" =~ ^[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}$ ]]; }
is_port() { [[ "$1" =~ ^[0-9]{1,5}$ ]] && [ "$1" -ge 1 ] && [ "$1" -le 65535 ]; }
# A release, or a development build as CI publishes it on a push to main or a release branch (dev-<short sha>): for
# testing only.
is_dev_version() { [[ "$1" =~ ^dev-[0-9a-f]{7,40}$ ]]; }
is_version() { [[ "$1" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-rc\.(0|[1-9][0-9]*))?$ ]] || is_dev_version "$1"; }
BAD_VERSION="(vX.Y.Z or vX.Y.Z-rc.N; dev-<sha> for a pre-release test)"
warn_dev_version() { # VERSION
  if is_dev_version "$1"; then
    warn "$1 is a development build, not a release: for testing only, not for production. It has no release notes and no upgrade path is tested from it"
  fi
}
is_project() { [[ "$1" =~ ^[a-z0-9][a-z0-9_-]*$ ]]; }
is_ipv4() { # four numbers of 0-255, no leading zero, not 0.0.0.0: Docker publishes on that address only
  local IFS=. part n=0
  [[ "$1" =~ ^[0-9]{1,3}(\.[0-9]{1,3}){3}$ ]] && [ "$1" != 0.0.0.0 ] || return 1
  for part in $1; do
    [[ "$part" =~ ^(0|[1-9][0-9]*)$ ]] && [ "$part" -le 255 ] || return 1
    n=$((n + 1))
  done
  [ "$n" = 4 ]
}
is_bool() { [ "$1" = true ] || [ "$1" = false ]; }

# Up to v0.6.0 the API also mounts its unauthenticated job triggers (POST /debug/...) on the
# management port whenever the scheduler is on; later releases only with PROXCLOUD_JOBS_DEBUG_TRIGGERS,
# which this stack never sets. An -rc.N counts as its release.
# A dev build carries no release number, so the script cannot tell that it is past v0.6.0: refused as well.
check_scheduler_release() { # VERSION
  ! is_dev_version "$1" \
    || die "the job scheduler is not offered on a pre-release build: $1 has no release number, so this script cannot tell that its API is past v0.6.0, whose API also serves unauthenticated job triggers (POST /debug/...) with the scheduler on. Use a release, or turn the scheduler off (install --no-scheduler)"
  [ "$(printf '%s\n' v0.6.0 "${1%%-*}" | sort -V | tail -n 1)" != v0.6.0 ] \
    || die "the job scheduler needs a ProxCloud release after v0.6.0: with the scheduler on, the API of $1 also serves its unauthenticated job triggers (POST /debug/...) to every process on this host. Use a later release, or turn the scheduler off (install --no-scheduler)"
}

# The platform API (PROXCLOUD_PLATFORM_ENABLED and the Managed services page) arrives in v0.8.0:
# an older API ignores the switch, so it would read as on while nothing can run. A dev build is allowed: it is how
# managed services are tested ahead of a release, and a build of main older than the platform API only ignores
# the switch.
check_managed_release() { # VERSION
  ! is_dev_version "$1" || return 0
  [ "$(printf '%s\n' v0.8.0 "${1%%-*}" | sort -V | head -n 1)" = v0.8.0 ] \
    || die "managed services need ProxCloud v0.8.0 or later: the API of $1 has no platform API. Use a later release, or turn managed services off (install --no-managed-services)"
}

# The gateway listener of the clusters' controllers, with a certificate the API makes itself (PROXCLOUD_CSI_GATEWAY_SELF_SIGNED),
# arrives in v0.11.0: an older API ignores the switch and fails to start without the certificate files. A dev build is
# allowed, as for managed services.
has_cluster_gateway() { # VERSION
  is_dev_version "$1" || [ "$(printf '%s\n' v0.11.0 "${1%%-*}" | sort -V | head -n 1)" = v0.11.0 ]
}
check_cluster_gateway_release() { # VERSION
  has_cluster_gateway "$1" \
    || die "--cluster-gateway needs ProxCloud v0.11.0 or later: the API of $1 cannot make its gateway certificate. Use a later release, or install --no-cluster-gateway"
}

GATEWAY_COMMAND="./proxcloud-up.sh install --cluster-gateway <address>"

# The address this host sends from: the kernel's route look-up, which sends nothing. Empty without ip or a route.
own_address() {
  command -v ip >/dev/null || return 0
  ip -4 route get 192.0.2.1 2>/dev/null | sed -n 's/.* src \([0-9.]*\).*/\1/p' | head -n 1 || true # no route: ip exits 2
}
is_private_ipv4() { is_ipv4 "$1" && [[ "$1" =~ ^(10\.|192\.168\.|172\.(1[6-9]|2[0-9]|3[01])\.) ]]; }

# Managed services are being turned on and nobody said a word about the gateway: tenant Kubernetes clusters have no
# block volumes without it, so ask for its address, or without a terminal take this host's own. Docker publishes the
# port to everyone who can reach the address, so a public address is never taken unasked. Sets CLUSTER_GATEWAY.
choose_cluster_gateway() {
  local own answer why=""
  own="$(own_address)"
  if [ -t 0 ]; then
    is_private_ipv4 "$own" || own=""
    cat >&2 <<EOF
Tenant Kubernetes clusters get block volumes through a gateway of this portal. The API serves it on port 8444 of one
address of this host, which the nodes of the platform cluster must reach. Docker publishes the port to everyone who
can reach that address, and a host firewall such as ufw may not cover published ports: use an internal address.
EOF
    while :; do
      answer="$(ask "Address of the gateway on this host, or none" "${own:-none}")"
      [ -n "$answer" ] || answer=none # the end of the input
      if [ "$answer" = none ] || is_ipv4 "$answer"; then break; fi
      echo "'$answer' is not an IPv4 address" >&2
    done
    [ "$answer" = none ] || CLUSTER_GATEWAY="$answer"
    [ -n "$CLUSTER_GATEWAY" ] || warn "no gateway: tenant Kubernetes clusters get no block volumes. To turn it on later: $GATEWAY_COMMAND"
    return 0
  fi
  if ! is_private_ipv4 "$own"; then
    why="this host's own address (${own:-not found}) is not a private one, so it was not taken unasked"
  elif [ "$DRY_RUN" = 0 ] && port_in_use 8444 "$own"; then
    why="port 8444 is in use on $own"
  fi
  if [ -n "$why" ]; then
    warn "no gateway: $why. Tenant Kubernetes clusters get no block volumes until it is on: $GATEWAY_COMMAND"
    return 0
  fi
  CLUSTER_GATEWAY="$own"
  echo "The gateway of the tenant clusters' controllers goes on $own:8444, this host's own address (--no-cluster-gateway leaves it off, --cluster-gateway chooses another)."
}

# Docker cannot publish on an address the host does not have, and the API would not start: said before anything is
# written. Without ip the check is Docker's.
check_own_address() { # ADDRESS
  local have
  command -v ip >/dev/null || return 0
  have="$(ip -4 -o addr show 2>/dev/null | sed -n 's/.* inet \([0-9.]*\).*/\1/p' || true)"
  [ -z "$have" ] || grep -qxF "$1" <<< "$have" \
    || die "--cluster-gateway $1 is not an address of this host (it has: $(tr '\n' ' ' <<< "$have" | sed 's/ $//')). Give the one the platform cluster's nodes reach"
}

# ---- TLS mode internal ----
need_openssl() {
  local version
  command -v openssl >/dev/null || die "TLS mode internal needs openssl on this host: it makes the site CA and the portal's certificate"
  # 1.1.1 is the first that prints one extension (x509 -ext), which tells whether the certificate names the hostnames.
  version="$(openssl version 2>/dev/null || true)"
  if ! [[ "$version" =~ ^OpenSSL\ ([0-9][0-9a-z.]*) ]] \
    || [ "$(printf '%s\n' 1.1.1 "${BASH_REMATCH[1]}" | sort -V | head -n 1)" != 1.1.1 ]; then
    die "TLS mode internal needs OpenSSL 1.1.1 or later on this host (found: ${version:-no version})"
  fi
}

ossl() { # openssl, quiet unless it fails. Keys go to files only, never to its output.
  local out
  out="$(openssl "$@" 2>&1)" || die "openssl $1 failed: $out"
}

ossl_conf() { # SAN: the extensions of the CA and of the portal's certificate
  printf '%s\n' '[req]' 'distinguished_name = dn' '[dn]' \
    '[ca]' 'basicConstraints = critical, CA:TRUE, pathlen:0' 'keyUsage = critical, keyCertSign, cRLSign' \
    'subjectKeyIdentifier = hash' \
    '[portal]' 'basicConstraints = critical, CA:FALSE' 'keyUsage = critical, digitalSignature' \
    'extendedKeyUsage = serverAuth' 'subjectKeyIdentifier = hash' 'authorityKeyIdentifier = keyid' \
    "subjectAltName = $1"
}

# Traefik's own certificate changes at every restart and names none of the hostnames: nothing can trust it. So the site
# gets its own CA, made once and kept next to .env (mode 600, never printed, never mounted), and Traefik gets only a
# certificate for the four hostnames issued from it. Clients (browsers, and the sandbox proxy as its portal CA) trust
# portal-ca.crt, which stays the same across install, upgrade and restarts. The certificate (825 days, the longest
# Apple's clients accept) is issued again only when it is missing, does not verify against the CA, names other
# hostnames or ends within 90 days; PORTAL_CERT_SHA256 in .env then changes, and Compose recreates Traefik with it.
internal_tls() {
  local sans="DNS:$APP_HOST, DNS:$ADMIN_HOST, DNS:$API_HOST, DNS:$AUTH_HOST" dir=${PORTAL_PEM%/*}
  if [ "$DRY_RUN" = 1 ]; then
    echo "+ openssl: keep or issue $PORTAL_PEM from the site CA $CA_CRT (made once)"
    return 0
  fi
  need_openssl
  if [ ! -e "$CA_CRT" ] && [ ! -e "$CA_KEY" ]; then
    ossl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -sha256 -days 3650 \
      -subj "/CN=ProxCloud portal CA $PROJECT $(gen_hex 4)" -config <(ossl_conf none) -extensions ca \
      -keyout "$CA_KEY.new" -out "$CA_CRT.new"
    mv "$CA_KEY.new" "$CA_KEY"
    mv "$CA_CRT.new" "$CA_CRT"
    echo "Made the site CA $DIR/$CA_CRT: clients trust this file. Back up $CA_KEY with .env."
  fi
  if [ ! -s "$CA_CRT" ] || [ ! -s "$CA_KEY" ]; then
    die "$CA_CRT and $CA_KEY go together and one is missing or empty: restore both from a backup (backups/portal-ca-<time>.*), or move both away to make a new CA that every client must trust again"
  fi
  openssl x509 -in "$CA_CRT" -noout -checkend $((365 * 86400)) >/dev/null \
    || warn "the site CA $CA_CRT ends within a year ($(openssl x509 -in "$CA_CRT" -noout -enddate)). To replace it, move $CA_CRT and $CA_KEY away and run install again; every client must then trust the new $CA_CRT"
  if [ ! -s "$PORTAL_PEM" ] || ! openssl verify -CAfile "$CA_CRT" "$PORTAL_PEM" >/dev/null 2>&1 \
    || ! openssl x509 -in "$PORTAL_PEM" -noout -checkend $((90 * 86400)) >/dev/null \
    || [ "$(openssl x509 -in "$PORTAL_PEM" -noout -ext subjectAltName 2>/dev/null | sed -n 2p | tr -d ' ')" != "${sans// /}" ]; then
    mkdir -p "$dir"
    ossl req -new -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -subj "/CN=$API_HOST" \
      -config <(ossl_conf "$sans") -keyout "$dir/portal.key.new" -out "$dir/portal.csr.new"
    ossl x509 -req -in "$dir/portal.csr.new" -CA "$CA_CRT" -CAkey "$CA_KEY" -set_serial "0x$(gen_hex 16)" -days 825 \
      -sha256 -extfile <(ossl_conf "$sans") -extensions portal -out "$dir/portal.crt.new"
    # One file, key and certificate, replaced at once: Traefik never reads a key of another certificate.
    cat "$dir/portal.key.new" "$dir/portal.crt.new" > "$PORTAL_PEM.new"
    rm -f "$dir/portal.key.new" "$dir/portal.csr.new" "$dir/portal.crt.new"
    mv "$PORTAL_PEM.new" "$PORTAL_PEM"
    echo "Issued the portal's certificate for the four hostnames from $CA_CRT (valid 825 days)."
  fi
  env_set PORTAL_CERT_SHA256 "$(openssl x509 -in "$PORTAL_PEM" -noout -fingerprint -sha256 | sed 's/.*=//; s/://g')"
}

# ---- docker ----
# docker compose for this project. Compose lets the calling shell's environment win over .env, so
# every name .env sets (and six more that would change the model) is dropped from it first: an
# exported PROXCLOUD_VERSION or HTTP_PORT cannot start something else than .env says. The
# option keys are named here because the .env of an install older than them does not have them:
# an exported JOBS_SCHEDULER_ENABLED must not start the billing timers on "upgrade".
# PULL_VERSION is the one deliberate override (upgrade pulls before it writes .env).
compose() {
  local drop=(-u COMPOSE_FILE -u COMPOSE_ENV_FILES -u ACME_CA_SERVER -u TEMPLATE_UPDATES_VM_ENABLED
    -u JOBS_SCHEDULER_ENABLED -u JOBS_MAINTENANCE_ENABLED -u PLATFORM_ENABLED -u CLUSTER_GATEWAY_ADDRESS -u ACME_DNS_DISABLE_ANS_CHECKS
    -u ACME_DNS_DELAY_BEFORE_CHECKS -u UPDATE_CHECK -u TEMPLATE_UPDATES_CATALOG -u TEMPLATE_UPDATES_CATALOG_DIGEST -u TEMPLATE_UPDATES_CATALOG_REGISTRY) key
  while IFS= read -r key; do
    drop+=(-u "$key")
  done < <(sed -n 's/^\([A-Za-z_][A-Za-z0-9_]*\)=.*/\1/p' "$ENV_FILE")
  env "${drop[@]}" ${PULL_VERSION:+"PROXCLOUD_VERSION=$PULL_VERSION"} docker compose -p "$PROJECT" "$@"
}

dc() { # compose; printed, not run, with --dry-run
  if [ "$DRY_RUN" = 1 ]; then echo "+ docker compose -p $PROJECT $*"; return 0; fi
  compose "$@"
}

preflight() {
  local engine compose major minor
  command -v docker >/dev/null || die "docker is not installed"
  engine="$(docker version --format '{{.Server.Version}}' 2>/dev/null)" \
    || die "cannot reach the Docker daemon: is it running, and may this user use it?"
  compose="$(docker compose version --short 2>/dev/null)" \
    || die "the Docker Compose plugin (docker compose, v2 or later) is not installed"
  compose="${compose#v}"
  IFS=. read -r major minor _ <<< "$engine"
  if ! [[ "$major" =~ ^[0-9]+$ && "$minor" =~ ^[0-9]+$ ]] || [ $((10#$major * 100 + 10#$minor)) -lt 2010 ]; then
    die "Docker Engine 20.10 or later is required (found $engine)"
  fi
  if ! [[ "${compose%%.*}" =~ ^[0-9]+$ ]] || [ "${compose%%.*}" -lt 2 ]; then
    die "Docker Compose v2 or later is required (found $compose)"
  fi
}

# ponytail: probes 127.0.0.1 unless told otherwise; a listener bound to one other address shows up as Docker's own
# bind error.
port_in_use() { (exec 3<>"/dev/tcp/${2:-127.0.0.1}/$1") 2>/dev/null; } # PORT [ADDRESS]

# Never take over what something else owns. The development stack (docker-compose.yml in the
# repository root) has the same service and volume names, and its project is named after the
# checkout directory: under one project name each side would recreate, and with "down -v" delete,
# the other's database.
guard_project() {
  local other
  if [ -f ../../docker-compose.yml ] && [ "$PROJECT" = "$(basename "$(cd ../.. && pwd -P)")" ]; then
    die "'$PROJECT' is the Compose project of the development stack of this checkout (docker-compose.yml in its root); choose another --project-name"
  fi
  other="$(docker ps -a --filter "label=com.docker.compose.project=$PROJECT" \
    --format '{{.Label "com.docker.compose.project.working_dir"}}' | grep -vxF "$DIR" | head -n 1 || true)"
  [ -z "$other" ] || die "Compose project '$PROJECT' already has containers, created from '$other' and not from $DIR. Another stack: choose another --project-name. This checkout, moved: run ./proxcloud-up.sh uninstall first (the data is kept)."
  # The volume outlives "uninstall" and a deleted checkout; its database only opens with the
  # passwords, and its content only decrypts with the key, of the .env it was created with.
  if [ -z "$(env_get PG_PASSWORD)" ] && docker volume inspect "${PROJECT}_postgres-data" >/dev/null 2>&1; then
    die "the volume ${PROJECT}_postgres-data exists, but there is no .env with its passwords here. Restore your .env (backups/env-<time>) and run install again; or, for another install on this host, choose another --project-name."
  fi
}

load_env() { # for every command but install
  [ -f "$ENV_FILE" ] || die "no .env here: run ./proxcloud-up.sh install first"
  PROJECT="$(env_get COMPOSE_PROJECT_NAME)"
  is_project "$PROJECT" || die "COMPOSE_PROJECT_NAME is missing or invalid in .env"
  TLS_MODE="$(env_get COMPOSE_PROFILES)"
  HTTPS_PORT="$(env_get HTTPS_PORT)" URL_PORT="$(env_get URL_PORT)"
  APP_HOST="$(env_get APP_HOST)" ADMIN_HOST="$(env_get ADMIN_HOST)"
  API_HOST="$(env_get API_HOST)" AUTH_HOST="$(env_get AUTH_HOST)"
}

wait_for() { # SECONDS LABEL COMMAND...: false when the time is up
  local deadline=$((SECONDS + $1)) label=$2
  shift 2
  printf 'Waiting for %s ' "$label"
  until "$@" >/dev/null 2>&1; do
    if [ "$SECONDS" -ge "$deadline" ]; then
      echo ' not ready'
      return 1
    fi
    printf '.'
    sleep 5
  done
  echo ' ok'
}

wait_oneshot() { # SECONDS SERVICE LABEL: until its container ends; a failed run is fatal at once
  local deadline=$((SECONDS + $1)) service=$2 label=$3 id state
  [ "$DRY_RUN" = 1 ] && return 0
  printf 'Waiting for %s ' "$label"
  while :; do
    id="$(compose ps -aq "$service")"
    state="$(docker inspect -f '{{.State.Status}}:{{.State.ExitCode}}' "$id" 2>/dev/null || true)"
    case "$state" in
      exited:0) echo ' ok'; return 0 ;;
      exited:*)
        echo
        die "$service failed. Look at: docker compose -p $PROJECT logs $service (README.md, Troubleshooting)"
        ;;
    esac
    if [ "$SECONDS" -ge "$deadline" ]; then
      echo
      die "$label is not ready. Look at: docker compose -p $PROJECT logs $service"
    fi
    printf '.'
    sleep 5
  done
}

# The container health check (compose.yaml) asks the API's readiness endpoint; Traefik routes to the
# API only once Docker reports it healthy, so that is the state to wait for.
api_ready() {
  local id
  id="$(compose ps -q api)"
  [ -n "$id" ] && [ "$(docker inspect -f '{{.State.Health.Status}}' "$id")" = healthy ]
}

# Traefik takes a container up a moment after Docker reports it healthy: ask at the front door,
# on this host, whatever DNS says. Its own answer for an unknown route is 404.
api_routed() {
  local code
  code="$(curl -sk -o /dev/null -w '%{http_code}' --max-time 5 --resolve "$API_HOST:$HTTPS_PORT:127.0.0.1" \
    "https://$API_HOST:$HTTPS_PORT/api/v1/user")"
  case "$code" in 000|404|502|503|504) return 1 ;; esac
}

# Start or update the stack. Keycloak and its realms come first: the API reads their OIDC metadata
# when it starts, and a failed realm import stops here, before any running service is replaced.
bring_up() {
  local mode others=()
  dc up -d keycloak-config
  wait_oneshot 600 keycloak-config "Keycloak and its realms"
  # Each TLS mode is its own Traefik service and all three publish the same ports: one of another
  # mode has to give them back. Only now, so that a failed realm import leaves it serving.
  for mode in $TLS_MODES; do
    [ "$mode" = "$TLS_MODE" ] || others+=("traefik-$mode")
  done
  dc rm -sf "${others[@]}"
  dc up -d --remove-orphans
  [ "$DRY_RUN" = 1 ] && return 0
  wait_oneshot 300 seed "the first-run seed"
  wait_for 300 "the API" api_ready \
    || die "the API is not ready. Look at: docker compose -p $PROJECT ps -a, and: docker compose -p $PROJECT logs api"
  # Not fatal: where Docker publishes ports on one address only, 127.0.0.1 does not answer.
  if command -v curl >/dev/null && ! wait_for 120 "the API through Traefik" api_routed; then
    warn "no answer from the API at https://$API_HOST:$HTTPS_PORT on 127.0.0.1. Expected if Docker publishes ports on another address only; otherwise look at: docker compose -p $PROJECT logs traefik-$TLS_MODE"
  fi
}

print_urls() {
  cat <<EOF
  Customer console  https://$APP_HOST$URL_PORT    customers register themselves (realm clients)
  Operator console  https://$ADMIN_HOST$URL_PORT  operators only (realm master)
  API               https://$API_HOST$URL_PORT
  Keycloak          https://$AUTH_HOST$URL_PORT   user admin, password KC_ADMIN_PASSWORD in $DIR/.env
EOF
}

# The first operator: a plain user of realm master with a temporary password. Any user of realm
# master that signs in to the operator console is a ProxCloud super admin; no role is needed.
create_operator() {
  local email=$1 password result
  if [ "$DRY_RUN" = 1 ]; then
    echo "+ docker compose -p $PROJECT exec -T keycloak kcadm.sh (create user $email in realm master, temporary password)"
    return 0
  fi
  password="$(gen_hex 10)"
  # No password is ever a command argument, here or in the container (whose processes any local
  # user of this host can list): the admin password reaches kcadm in its environment, and the user
  # with its password as one JSON document on stdin. One call creates both, so a failure cannot
  # leave an operator without a password. The email is validated: it needs no JSON escaping.
  # The quoted script is expanded by the shell in the container, not by this one:
  # shellcheck disable=SC2016
  result="$(printf '%s\n{"username":"%s","email":"%s","emailVerified":true,"enabled":true,"credentials":[{"type":"password","value":"%s","temporary":true}]}\n' \
      "$email" "$email" "$email" "$password" | compose exec -T keycloak sh -c '
    set -e
    read -r email
    kcadm=/opt/keycloak/bin/kcadm.sh
    config=/tmp/pc-kcadm.config
    trap "rm -f $config" EXIT
    KC_CLI_PASSWORD="$KC_BOOTSTRAP_ADMIN_PASSWORD" "$kcadm" config credentials --config "$config" \
      --server http://localhost:8080 --realm master --user "$KC_BOOTSTRAP_ADMIN_USERNAME" </dev/null >/dev/null 2>&1
    if "$kcadm" get users --config "$config" -r master -q "username=$email" -q exact=true --fields username </dev/null \
        | grep -qF "\"$email\""; then
      echo exists
      exit 0
    fi
    "$kcadm" create users --config "$config" -r master -f - >/dev/null 2>&1
    echo created
  ')" || die "could not create the operator in Keycloak. If the admin password was changed in Keycloak, add the operator there (realm master)."
  case "$result" in
    *created)
      printf '%s\n' "$password" > operator-password
      chmod 600 operator-password
      echo "Operator $email created. Temporary password: $DIR/operator-password (Keycloak asks for a new one at first login; delete the file then)."
      ;;
    *) echo "Operator $email already exists in realm master: password left unchanged." ;;
  esac
  env_set OPERATOR_EMAIL "$email"
}

# ---- the update check (docs/update-check.md) ----
# A value as Compose reads it from a line written by hand: "export", quotes, blanks and a comment are not part of it.
# Lower case. What only Compose can work out ($NAME) stays as it is.
hand_value() { # KEY
  lower "$(sed -nE "s/^[[:space:]]*(export[[:space:]]+)?$1[[:space:]]*[=:]//p" "$ENV_FILE" | tail -n 1 \
    | sed -E "s/[[:space:]]+#.*//; s/^[[:space:]]+//; s/[[:space:]]+$//; s/^\"(.*)\"$/\\1/; s/^'(.*)'$/\\1/")"
}

# DO_NOT_TRACK exported in the calling shell is an opt-out for good: in .env it also holds for the next run, whose shell
# may not have it.
keep_do_not_track() {
  case "$(lower "${DO_NOT_TRACK:-}")" in ""|0|false) return 0 ;; esac
  case "$(hand_value DO_NOT_TRACK)" in ""|0|false) ;; *) return 0 ;; esac
  env_set DO_NOT_TRACK 1
  echo "DO_NOT_TRACK is set in this shell: written to $DIR/.env. The update check is off."
}

# Said before a new installation starts the API, unless it is sure that nothing will be asked: the check is turned off, or
# the images have no key (a dev build, a release before v0.17.1).
say_update_check() {
  local value when="when it first starts"
  value="$(hand_value UPDATE_CHECK)"
  case "$value" in ""|on|true|1|yes|*[!a-z0-9_-]*) ;; *) return 0 ;; esac
  value="$(hand_value DO_NOT_TRACK)"
  case "$value" in ""|0|false|*[!a-z0-9_-]*) ;; *) return 0 ;; esac
  ! is_dev_version "$VERSION" && [ "$(printf '%s\n' v0.17.1 "${VERSION%%-*}" | sort -V | head -n 1)" = v0.17.1 ] || return 0
  [ "$(printf '%s\n' v0.18.0 "${VERSION%%-*}" | sort -V | head -n 1)" = v0.18.0 ] || when="24 hours after its first start"
  echo "Update check: the portal asks the ProxCloud project for the newest version $when and then once a day, and the project counts installations by it. To turn it off before the first request, press Ctrl-C now, add the line UPDATE_CHECK=off to $DIR/.env and run install again; later, use the operator console (System, Platform)."
}

cmd_install() {
  local domain missing="" key value previous_project previous_version recorded_operator token="" operator_email
  local previous_gateway

  # Nothing is written before every input is validated and guard_project has passed: a run that
  # stops early leaves no .env behind.
  [ "$DRY_RUN" = 1 ] || preflight

  previous_project="$(env_get COMPOSE_PROJECT_NAME)"
  PROJECT="$(first "$F_PROJECT" "$previous_project" proxcloud-prod)"
  is_project "$PROJECT" || die "invalid --project-name '$PROJECT' (lowercase letters, digits, - and _)"
  [ -z "$previous_project" ] || [ "$PROJECT" = "$previous_project" ] \
    || die "this install is Compose project '$previous_project': the project name cannot change (its volumes carry that name)"

  TLS_MODE="$(first "$F_TLS" "${PROXCLOUD_TLS_MODE:-}" "$(env_get COMPOSE_PROFILES)")"
  [ -n "$TLS_MODE" ] || TLS_MODE="$(ask "TLS mode (${TLS_MODES// / | })" acme-http)"

  domain="$(lower "$(first "$F_DOMAIN" "${PROXCLOUD_DOMAIN:-}")")"
  resolve_hosts() {
    APP_HOST="$(lower "$(first "$F_APP_HOST" "${PROXCLOUD_APP_HOST:-}" "${domain:+app.$domain}" "$(env_get APP_HOST)")")"
    ADMIN_HOST="$(lower "$(first "$F_ADMIN_HOST" "${PROXCLOUD_ADMIN_HOST:-}" "${domain:+admin.$domain}" "$(env_get ADMIN_HOST)")")"
    API_HOST="$(lower "$(first "$F_API_HOST" "${PROXCLOUD_API_HOST:-}" "${domain:+api.$domain}" "$(env_get API_HOST)")")"
    AUTH_HOST="$(lower "$(first "$F_AUTH_HOST" "${PROXCLOUD_AUTH_HOST:-}" "${domain:+id.$domain}" "$(env_get AUTH_HOST)")")"
  }
  resolve_hosts
  if [ -z "$APP_HOST" ] || [ -z "$ADMIN_HOST" ] || [ -z "$API_HOST" ] || [ -z "$AUTH_HOST" ]; then
    domain="$(lower "$(ask "Base domain (hosts app., admin., api. and id. under it; empty to type each hostname)")")"
    resolve_hosts
  fi
  [ -n "$APP_HOST" ] || APP_HOST="$(lower "$(ask "Customer console hostname")")"
  [ -n "$ADMIN_HOST" ] || ADMIN_HOST="$(lower "$(ask "Operator console hostname")")"
  [ -n "$API_HOST" ] || API_HOST="$(lower "$(ask "API hostname")")"
  [ -n "$AUTH_HOST" ] || AUTH_HOST="$(lower "$(ask "Keycloak hostname")")"

  HTTP_PORT="$(first "$F_HTTP_PORT" "$(env_get HTTP_PORT)" 80)"
  HTTPS_PORT="$(first "$F_HTTPS_PORT" "$(env_get HTTPS_PORT)" 443)"
  previous_version="$(env_get PROXCLOUD_VERSION)"
  VERSION="$(first "$F_VERSION" "${PROXCLOUD_VERSION:-}" "$previous_version" "$DEFAULT_VERSION")"
  # Opt-in features: a flag sets one, and a run without the flag keeps what .env has. Only the
  # --no- flag turns one off again.
  TEMPLATE_UPDATES="$(first "$F_TEMPLATE_UPDATES" "$(env_get TEMPLATE_UPDATES_VM_ENABLED)" false)"
  SCHEDULER="$(first "$F_SCHEDULER" "$(env_get JOBS_SCHEDULER_ENABLED)" false)"
  MAINTENANCE="$(first "$F_MAINTENANCE" "$(env_get JOBS_MAINTENANCE_ENABLED)" true)"
  MANAGED="$(first "$F_MANAGED" "$(env_get PLATFORM_ENABLED)" false)"
  # The gateway: an address sets it, --no-cluster-gateway ("off") clears it, nothing keeps .env's.
  previous_gateway="$(env_get CLUSTER_GATEWAY_ADDRESS)"
  CLUSTER_GATEWAY="$(first "$F_CLUSTER_GATEWAY" "$previous_gateway")"
  [ "$CLUSTER_GATEWAY" != off ] || CLUSTER_GATEWAY=""
  NO_ANS_CHECKS="$(first "$F_NO_ANS_CHECKS" "$(env_get ACME_DNS_DISABLE_ANS_CHECKS)" false)"

  ACME_EMAIL="$(first "$F_ACME_EMAIL" "${PROXCLOUD_ACME_EMAIL:-}" "$(env_get ACME_EMAIL)")"
  case "$TLS_MODE" in
    acme-*) [ -n "$ACME_EMAIL" ] || ACME_EMAIL="$(ask "Let's Encrypt account email")" ;;
  esac

  # Once created, the operator is not asked for again; more operators are added in Keycloak.
  # Lower case, as Keycloak stores a username.
  recorded_operator="$(env_get OPERATOR_EMAIL)"
  operator_email="$recorded_operator"
  if [ -z "$operator_email" ]; then
    operator_email="$(lower "$(first "$F_OPERATOR_EMAIL" "${PROXCLOUD_OPERATOR_EMAIL:-}")")"
    [ -n "$operator_email" ] || operator_email="$(lower "$(ask "Email of the first operator")")"
  elif [ -n "$F_OPERATOR_EMAIL" ] && [ "$(lower "$F_OPERATOR_EMAIL")" != "$operator_email" ]; then
    warn "the first operator ($operator_email) already exists; add more operators in Keycloak, realm master"
  fi

  [ -n "$TLS_MODE" ] || missing="$missing --tls"
  [ -n "$APP_HOST" ] || missing="$missing --app-host"
  [ -n "$ADMIN_HOST" ] || missing="$missing --admin-host"
  [ -n "$API_HOST" ] || missing="$missing --api-host"
  [ -n "$AUTH_HOST" ] || missing="$missing --auth-host"
  [ -n "$operator_email" ] || missing="$missing --operator-email"
  case "$TLS_MODE" in
    acme-*) [ -n "$ACME_EMAIL" ] || missing="$missing --acme-email" ;;
  esac
  [ -z "$missing" ] || die "missing:$missing (the four hostnames may come from --domain). See --help."

  case " $TLS_MODES " in
    *" $TLS_MODE "*) ;;
    *) die "invalid TLS mode '$TLS_MODE' (one of: $TLS_MODES)" ;;
  esac
  for value in "$APP_HOST" "$ADMIN_HOST" "$API_HOST" "$AUTH_HOST"; do
    is_host "$value" || die "invalid hostname '$value' (a full DNS name, for example app.example.com)"
  done
  [ "$(printf '%s\n' "$APP_HOST" "$ADMIN_HOST" "$API_HOST" "$AUTH_HOST" | sort -u | wc -l)" -eq 4 ] \
    || die "the four hostnames must differ"
  is_port "$HTTP_PORT" || die "invalid --http-port '$HTTP_PORT'"
  is_port "$HTTPS_PORT" || die "invalid --https-port '$HTTPS_PORT'"
  [ "$HTTP_PORT" != "$HTTPS_PORT" ] || die "--http-port and --https-port must differ"
  is_version "$VERSION" || die "invalid version '$VERSION' $BAD_VERSION"
  warn_dev_version "$VERSION"
  is_bool "$TEMPLATE_UPDATES" \
    || die "invalid TEMPLATE_UPDATES_VM_ENABLED '$TEMPLATE_UPDATES' in .env (true or false): pass --template-updates or --no-template-updates"
  is_bool "$SCHEDULER" \
    || die "invalid JOBS_SCHEDULER_ENABLED '$SCHEDULER' in .env (true or false): pass --scheduler or --no-scheduler"
  [ "$SCHEDULER" = false ] || check_scheduler_release "$VERSION"
  is_bool "$MAINTENANCE" \
    || die "invalid JOBS_MAINTENANCE_ENABLED '$MAINTENANCE' in .env (true or false): pass --maintenance or --no-maintenance"
  is_bool "$MANAGED" \
    || die "invalid PLATFORM_ENABLED '$MANAGED' in .env (true or false): pass --managed-services or --no-managed-services"
  # The platform job imports the node images through template updates: on with managed services,
  # and not turned off under them.
  if [ "$MANAGED" = true ]; then
    check_managed_release "$VERSION"
    [ "$F_TEMPLATE_UPDATES" != false ] \
      || die "managed services need template updates (the platform job imports the node images): pass --no-managed-services as well, or drop --no-template-updates"
    TEMPLATE_UPDATES=true
    # Only when this run turns them on: a site that runs without a gateway keeps its choice.
    if [ -z "$CLUSTER_GATEWAY" ] && [ -z "$F_CLUSTER_GATEWAY" ] && [ "$(env_get PLATFORM_ENABLED)" != true ] \
      && has_cluster_gateway "$VERSION"; then
      choose_cluster_gateway
    fi
  fi
  if [ -n "$CLUSTER_GATEWAY" ]; then
    is_ipv4 "$CLUSTER_GATEWAY" || die "invalid --cluster-gateway '$CLUSTER_GATEWAY' (an IPv4 address of this host, for example 10.20.0.5)"
    check_cluster_gateway_release "$VERSION"
    if [ "$DRY_RUN" = 0 ] && [ "$CLUSTER_GATEWAY" != "$previous_gateway" ]; then
      check_own_address "$CLUSTER_GATEWAY"
    fi
  fi
  if [ -n "$previous_gateway" ] && [ "$CLUSTER_GATEWAY" != "$previous_gateway" ]; then
    warn "the clusters made so far keep calling https://$previous_gateway:8444, where nothing answers after this run: their volumes stay mounted, but attach, detach and delete stop${CLUSTER_GATEWAY:+ until the gateway Secret of each cluster names the new address} (docs/managed-k8s.md, \"When the gateway's address changes\")"
  fi
  # An install that completed (its operator exists) changes release with "upgrade": backup, then pull.
  if [ -n "$recorded_operator" ] && [ -n "$previous_version" ] && [ "$VERSION" != "$previous_version" ]; then
    die "this install runs $previous_version: change the release with ./proxcloud-up.sh upgrade $VERSION (it takes a backup first)"
  fi
  is_email "$operator_email" || die "invalid operator email '$operator_email'"
  case "$TLS_MODE" in
    acme-*) is_email "$ACME_EMAIL" || die "invalid ACME email '$ACME_EMAIL'" ;;
  esac
  if [ "$TLS_MODE" = acme-http ] && [ "$HTTP_PORT" != 80 ]; then
    warn "acme-http: Let's Encrypt validates on public port 80. Forward it to this host's port $HTTP_PORT, or no certificate is issued."
  fi

  [ -z "$F_CF_TOKEN_FILE" ] || [ "$TLS_MODE" = acme-dns-cloudflare ] \
    || die "--cloudflare-token-file belongs to --tls acme-dns-cloudflare"
  is_bool "$NO_ANS_CHECKS" \
    || die "invalid ACME_DNS_DISABLE_ANS_CHECKS '$NO_ANS_CHECKS' in .env (true or false): pass --acme-dns-disable-ans-checks or --no-acme-dns-disable-ans-checks"
  [ "$F_NO_ANS_CHECKS" != true ] || [ "$TLS_MODE" = acme-dns-cloudflare ] \
    || die "--acme-dns-disable-ans-checks belongs to --tls acme-dns-cloudflare"
  if [ "$TLS_MODE" = acme-dns-cloudflare ]; then
    if [ -n "$F_CF_TOKEN_FILE" ]; then
      [ -r "$F_CF_TOKEN_FILE" ] || die "cannot read --cloudflare-token-file $F_CF_TOKEN_FILE"
      token="$(tr -d '[:space:]' < "$F_CF_TOKEN_FILE")"
    elif [ -n "${CF_DNS_API_TOKEN:-}" ]; then
      token="$CF_DNS_API_TOKEN"
    elif [ ! -s cf-token ] && [ -t 0 ]; then
      read -r -s -p "Cloudflare API token (Zone:DNS:Edit on the zone; not shown): " token || true
      echo >&2
    fi
    [ -z "$token" ] || [[ "$token" =~ ^[A-Za-z0-9_-]+$ ]] || die "the Cloudflare API token has unexpected characters"
    [ -n "$token" ] || [ -s cf-token ] || die "missing: --cloudflare-token-file (or CF_DNS_API_TOKEN)"
  fi

  if [ "$DRY_RUN" = 0 ]; then
    guard_project
    [ "$TLS_MODE" != internal ] || need_openssl
    case "$TLS_MODE" in
      acme-*)
        if command -v getent >/dev/null; then
          for value in "$APP_HOST" "$ADMIN_HOST" "$API_HOST" "$AUTH_HOST"; do
            getent hosts "$value" >/dev/null \
              || warn "$value does not resolve on this host. Without its DNS record no certificate is issued for it, and failed attempts count against the Let's Encrypt rate limits (README.md, Troubleshooting)."
          done
        fi
        ;;
    esac
    if [ "$TLS_MODE" = acme-dns-cloudflare ]; then
      [ -z "$token" ] || printf '%s' "$token" > cf-token
      chmod 600 cf-token
    fi
    # A checkout made under umask 077 is unreadable to the containers' own users, and PostgreSQL
    # would skip its init script without a word. These three directories hold no secret.
    chmod -R a+rX postgres-init keycloak-config seed
  fi

  if [ ! -f "$ENV_FILE" ]; then
    cat > "$ENV_FILE" <<'EOF'
# Written by proxcloud-up.sh. Keep it mode 600 and BACK IT UP together with the database:
# ENCRYPTION_KEY decrypts the provider secrets stored there and cannot be recovered.
# Change settings by re-running ./proxcloud-up.sh install with flags, not by hand.
EOF
  fi
  chmod 600 "$ENV_FILE"
  env_set COMPOSE_PROJECT_NAME "$PROJECT"
  env_set COMPOSE_PROFILES "$TLS_MODE"
  env_set PROXCLOUD_VERSION "$VERSION"
  env_set APP_HOST "$APP_HOST"
  env_set ADMIN_HOST "$ADMIN_HOST"
  env_set API_HOST "$API_HOST"
  env_set AUTH_HOST "$AUTH_HOST"
  env_set HTTP_PORT "$HTTP_PORT"
  env_set HTTPS_PORT "$HTTPS_PORT"
  # Suffix of every public URL: empty on 443, else ":<https port>". Derived, do not edit.
  URL_PORT=""
  [ "$HTTPS_PORT" = 443 ] || URL_PORT=":$HTTPS_PORT"
  env_set URL_PORT "$URL_PORT"
  [ -z "$ACME_EMAIL" ] || env_set ACME_EMAIL "$ACME_EMAIL"
  env_set TEMPLATE_UPDATES_VM_ENABLED "$TEMPLATE_UPDATES"
  env_set JOBS_SCHEDULER_ENABLED "$SCHEDULER"
  env_set JOBS_MAINTENANCE_ENABLED "$MAINTENANCE"
  env_set PLATFORM_ENABLED "$MANAGED"
  env_set ACME_DNS_DISABLE_ANS_CHECKS "$NO_ANS_CHECKS"
  # Without the look-up lego asks Let's Encrypt at once and Let's Encrypt finds no record yet (NXDOMAIN): wait instead.
  local delay=0s
  [ "$NO_ANS_CHECKS" != true ] || delay=60s
  env_set ACME_DNS_DELAY_BEFORE_CHECKS "$delay"
  # The gateway's publish, environment and certificate volume are one more Compose file; COMPOSE_FILE in .env
  # names the model's files, so every command of this script and a plain "docker compose" here agree.
  if [ -n "$CLUSTER_GATEWAY" ]; then
    env_set CLUSTER_GATEWAY_ADDRESS "$CLUSTER_GATEWAY"
    env_set COMPOSE_FILE compose.yaml:compose.cluster-gateway.yaml
  else
    env_del CLUSTER_GATEWAY_ADDRESS
    env_set COMPOSE_FILE compose.yaml
  fi

  # Secrets: generated once, never regenerated, never printed.
  for key in $SECRET_KEYS; do
    if [ -z "$(env_get "$key")" ]; then
      case "$key" in
        ENCRYPTION_KEY)
          env_set "$key" "$(gen_hex 32)"
          [ "$DRY_RUN" = 1 ] \
            || warn "new ENCRYPTION_KEY written to $DIR/.env. Back that file up now: without the key, stored provider secrets are lost."
          ;;
        *) env_set "$key" "$(gen_hex 24)" ;;
      esac
    fi
  done

  # Our own running stack already holds the ports on a re-run.
  if [ "$DRY_RUN" = 0 ] && [ -z "$(compose ps -q 2>/dev/null)" ]; then
    for value in "$HTTP_PORT" "$HTTPS_PORT"; do
      ! port_in_use "$value" || die "port $value is in use on this host; free it or pass --http-port / --https-port"
    done
  fi

  [ "$TLS_MODE" != internal ] || internal_tls
  keep_do_not_track
  [ -n "$recorded_operator" ] || say_update_check
  bring_up
  [ -n "$recorded_operator" ] || create_operator "$operator_email"

  echo
  echo "ProxCloud $VERSION is installed (TLS mode $TLS_MODE)."
  print_urls
  if [ "$SCHEDULER" = true ]; then
    echo "  Job scheduler     on: usage is charged and bills are issued on a timer (--no-scheduler turns it off)"
  else
    echo "  Job scheduler     off: no resource sync and no charge on a timer (--scheduler turns it on)"
  fi
  [ "$MAINTENANCE" = true ] \
    || echo "  Maintenance jobs  OFF: the portal does no upkeep of its own (--maintenance turns them on again)"
  if [ "$MANAGED" = true ]; then
    echo "  Template updates  on (needed by managed services)"
  elif [ "$TEMPLATE_UPDATES" = true ]; then
    echo "  Template updates  on (--no-template-updates turns them off)"
  else
    echo "  Template updates  off (--template-updates turns them on)"
  fi
  if [ "$MANAGED" = true ]; then
    echo "  Managed services  on (--no-managed-services turns them off; template updates stay on)"
  else
    echo "  Managed services  off (--managed-services turns them on)"
  fi
  if [ -n "$CLUSTER_GATEWAY" ]; then
    echo "  Cluster gateway   on: https://$CLUSTER_GATEWAY:8444 for the platform cluster's nodes (--no-cluster-gateway turns it off)."
    echo "                    Everyone who can reach that address can reach the port; a host firewall such as ufw may not cover it."
  elif [ "$MANAGED" = true ]; then
    echo "  Cluster gateway   off: tenant Kubernetes clusters get no block volumes ($GATEWAY_COMMAND turns it on)"
  else
    echo "  Cluster gateway   off (--cluster-gateway <address> turns it on)"
  fi
  if [ "$TLS_MODE" = acme-dns-cloudflare ] && [ "$NO_ANS_CHECKS" = true ]; then
    echo "  DNS-01 check      not at the authoritative name servers, a 60 s wait instead (--no-acme-dns-disable-ans-checks checks there again)"
  elif [ "$TLS_MODE" = acme-dns-cloudflare ]; then
    echo "  DNS-01 check      at the authoritative name servers (--acme-dns-disable-ans-checks skips it)"
  fi
  cat <<EOF

Next steps:
  1. Sign in to the operator console as $operator_email.
  2. Operator console -> System -> Platform setup: connect your Proxmox cluster and walk to Go live.
  3. Back up $DIR/.env off this host, and schedule: ./proxcloud-up.sh backup
EOF
  if [ "$TLS_MODE" = internal ]; then
    echo "  TLS mode internal: the certificate comes from this site's own CA, $DIR/$CA_CRT. Trust that file once in each"
    echo "  browser (it covers the four hostnames), and give it as the portal CA to what calls the portal over HTTPS."
    echo "  Tenant servers do not trust it, so they cannot fetch seeds over HTTPS: choose \"On an ISO\" in Platform setup -> Network."
  fi
}

cmd_backup() {
  local stamp out
  load_env
  stamp="$(date -u +%Y%m%dT%H%M%SZ)"
  out="backups/proxcloud-$stamp.sql.gz"
  if [ "$DRY_RUN" = 1 ]; then
    echo "+ docker compose -p $PROJECT exec -T postgres pg_dumpall -U proxcloud | gzip > $out"
    return 0
  fi
  mkdir -p backups
  # pipefail: a failed dump fails the pipe, and the partial file is not kept under the final name.
  if ! compose exec -T postgres pg_dumpall -U proxcloud | gzip > "$out.partial"; then
    rm -f "$out.partial"
    die "the database dump failed; nothing was written"
  fi
  mv "$out.partial" "$out"
  cp -p "$ENV_FILE" "backups/env-$stamp"
  if [ -f "$CA_KEY" ]; then # TLS mode internal: the CA the clients trust
    cp -p "$CA_KEY" "backups/portal-ca-$stamp.key"
    cp -p "$CA_CRT" "backups/portal-ca-$stamp.crt"
    echo "Backup written: $DIR/$out, $DIR/backups/env-$stamp and the site CA $DIR/backups/portal-ca-$stamp.* (secrets: keep them together, off this host)."
  else
    echo "Backup written: $DIR/$out and $DIR/backups/env-$stamp (secrets: keep both together, off this host)."
  fi
}

# Before the backup and the pull, so that there is time to stop the upgrade. Always said: the count is of this moment, and
# a create can start until the API stops. What runs inside a request (a rebuild, an image, a load balancer) is on no
# record this script could count, and holds the stop (compose.yaml, stop_grace_period).
warn_running_builds() {
  local count=unknown
  if [ "$DRY_RUN" = 1 ]; then
    echo "+ docker compose -p $PROJECT exec -T postgres psql (count the servers that are being created)"
  else
    count="$(compose exec -T postgres psql -U proxcloud -d proxcloud -Atc \
      "SELECT count(*) FROM durable_job WHERE kind = 'pve.server.create/v1' AND state = 'running'" 2>/dev/null)" || count=unknown
  fi
  warn "the API stops after the backup and the image download. A server that is being created then is interrupted: the new release takes it up again, unless it was on its last try. A server rebuild, an image or a load balancer that is being made holds the stop for up to 16 minutes, and the portal is away until then. Servers being created at this moment: $count; the others are not counted. To let running work finish, press Ctrl-C now and upgrade later"
}

cmd_upgrade() {
  local version=${1:-}
  [ -n "$version" ] || die "usage: proxcloud-up.sh upgrade <version>"
  is_version "$version" || die "invalid version '$version' $BAD_VERSION"
  warn_dev_version "$version"
  load_env
  [ "$(env_get JOBS_SCHEDULER_ENABLED)" != true ] || check_scheduler_release "$version"
  [ "$(env_get PLATFORM_ENABLED)" != true ] || check_managed_release "$version"
  # Before the backup, which then holds a CA made now (the first upgrade of an internal site to this script).
  [ "$TLS_MODE" != internal ] || internal_tls
  echo "Upgrading $(env_get PROXCLOUD_VERSION) -> $version (read the release notes first)."
  warn_running_builds
  cmd_backup
  # Pull before .env changes, so a release that cannot be pulled leaves the running install as it is.
  PULL_VERSION="$version" dc pull
  env_set PROXCLOUD_VERSION "$version"
  keep_do_not_track
  bring_up
  echo "ProxCloud is now $version."
  if [ "$(env_get PLATFORM_ENABLED)" = true ] && [ -z "$(env_get CLUSTER_GATEWAY_ADDRESS)" ]; then
    echo "The cluster gateway is off, as before: tenant Kubernetes clusters get no block volumes ($GATEWAY_COMMAND turns it on)."
  fi
}

cmd_status() {
  load_env
  dc ps
  [ "$DRY_RUN" = 1 ] && return 0
  if api_ready; then echo "API: ready"; else echo "API: NOT ready"; fi
  echo "ProxCloud $(env_get PROXCLOUD_VERSION), TLS mode $(env_get COMPOSE_PROFILES):"
  print_urls
}

cmd_uninstall() {
  load_env
  if [ "$PURGE" = 1 ]; then
    confirm "This DELETES the database, Keycloak and the certificates of project '$PROJECT'. Type the project name to confirm:" "$PROJECT" \
      || die "not confirmed: nothing was removed"
    dc --profile setup down -v --remove-orphans
    # The first operator went with the Keycloak database: the next install creates it again.
    env_del OPERATOR_EMAIL
    [ "$DRY_RUN" = 1 ] || rm -f operator-password
    echo "Removed the containers and volumes. .env (the secrets) and backups/ are kept: delete them by hand."
  else
    confirm "Remove the containers of project '$PROJECT'? The volumes (database, certificates) are kept. Type yes:" yes \
      || die "not confirmed: nothing was removed"
    dc --profile setup down --remove-orphans
    echo "Removed the containers. The volumes are kept: ./proxcloud-up.sh install starts it again, uninstall --purge deletes them."
  fi
}

# ---- arguments ----
COMMAND=install
case "${1:-}" in
  install|upgrade|status|backup|uninstall) COMMAND=$1; shift ;;
  help) usage; exit 0 ;;
esac

DRY_RUN=0 ASSUME_YES=0 PURGE=0 POSITIONAL=""
F_DOMAIN="" F_APP_HOST="" F_ADMIN_HOST="" F_API_HOST="" F_AUTH_HOST="" F_TLS="" F_ACME_EMAIL=""
F_CF_TOKEN_FILE="" F_OPERATOR_EMAIL="" F_VERSION="" F_HTTP_PORT="" F_HTTPS_PORT="" F_PROJECT=""
F_TEMPLATE_UPDATES="" F_SCHEDULER="" F_MAINTENANCE="" F_MANAGED="" F_CLUSTER_GATEWAY="" F_NO_ANS_CHECKS=""
PROJECT="" URL_PORT="" TLS_MODE="" PULL_VERSION="" INSTALL_OPTIONS=""

while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run) DRY_RUN=1; shift; continue ;;
    --yes|-y) ASSUME_YES=1; shift; continue ;;
    --purge) PURGE=1; shift; continue ;;
    -h|--help) usage; exit 0 ;;
    # Install options without a value.
    --template-updates) F_TEMPLATE_UPDATES=true; INSTALL_OPTIONS="$INSTALL_OPTIONS $1"; shift; continue ;;
    --no-template-updates) F_TEMPLATE_UPDATES=false; INSTALL_OPTIONS="$INSTALL_OPTIONS $1"; shift; continue ;;
    --scheduler) F_SCHEDULER=true; INSTALL_OPTIONS="$INSTALL_OPTIONS $1"; shift; continue ;;
    --no-scheduler) F_SCHEDULER=false; INSTALL_OPTIONS="$INSTALL_OPTIONS $1"; shift; continue ;;
    --maintenance) F_MAINTENANCE=true; INSTALL_OPTIONS="$INSTALL_OPTIONS $1"; shift; continue ;;
    --no-maintenance) F_MAINTENANCE=false; INSTALL_OPTIONS="$INSTALL_OPTIONS $1"; shift; continue ;;
    --managed-services) F_MANAGED=true; INSTALL_OPTIONS="$INSTALL_OPTIONS $1"; shift; continue ;;
    --no-managed-services) F_MANAGED=false; INSTALL_OPTIONS="$INSTALL_OPTIONS $1"; shift; continue ;;
    --no-cluster-gateway) F_CLUSTER_GATEWAY=off; INSTALL_OPTIONS="$INSTALL_OPTIONS $1"; shift; continue ;;
    --acme-dns-disable-ans-checks) F_NO_ANS_CHECKS=true; INSTALL_OPTIONS="$INSTALL_OPTIONS $1"; shift; continue ;;
    --no-acme-dns-disable-ans-checks) F_NO_ANS_CHECKS=false; INSTALL_OPTIONS="$INSTALL_OPTIONS $1"; shift; continue ;;
    --*=*) set -- "${1%%=*}" "${1#*=}" "${@:2}"; continue ;;
    --*) [ $# -ge 2 ] || die "$1 needs a value" ;;
    *)
      [ -z "$POSITIONAL" ] || die "unexpected argument '$1'"
      POSITIONAL=$1; shift; continue ;;
  esac
  case "$1" in
    --domain) F_DOMAIN=$2 ;;
    --app-host) F_APP_HOST=$2 ;;
    --admin-host) F_ADMIN_HOST=$2 ;;
    --api-host) F_API_HOST=$2 ;;
    --auth-host) F_AUTH_HOST=$2 ;;
    --tls) F_TLS=$2 ;;
    --acme-email) F_ACME_EMAIL=$2 ;;
    --cloudflare-token-file) F_CF_TOKEN_FILE=$2 ;;
    --operator-email) F_OPERATOR_EMAIL=$2 ;;
    --version) F_VERSION=$2 ;;
    --http-port) F_HTTP_PORT=$2 ;;
    --https-port) F_HTTPS_PORT=$2 ;;
    --project-name) F_PROJECT=$2 ;;
    --cluster-gateway) F_CLUSTER_GATEWAY=$2 ;;
    *) die "unknown option '$1' (see --help)" ;;
  esac
  INSTALL_OPTIONS="$INSTALL_OPTIONS $1"
  shift 2
done

[ "$PURGE" = 0 ] || [ "$COMMAND" = uninstall ] || die "--purge belongs to uninstall"
[ -z "$POSITIONAL" ] || [ "$COMMAND" = upgrade ] || die "unexpected argument '$POSITIONAL'"
[ -z "$INSTALL_OPTIONS" ] || [ "$COMMAND" = install ] || die "$COMMAND does not take$INSTALL_OPTIONS (install only)"

# A dry run works on a copy of .env, left behind as the preview of what the real run would write.
if [ "$DRY_RUN" = 1 ]; then
  rm -f .env.dry-run
  [ ! -f .env ] || cp -p .env .env.dry-run
  ENV_FILE=.env.dry-run
fi

case "$COMMAND" in
  install) cmd_install ;;
  upgrade) cmd_upgrade "$POSITIONAL" ;;
  status) cmd_status ;;
  backup) cmd_backup ;;
  uninstall) cmd_uninstall ;;
esac
