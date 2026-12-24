#!/usr/bin/env bash
# The sign-in drill: the product's sign-in flows against a real Keycloak (docs/ci-release.md, "The sign-in drill").
# Starts the Compose install's PostgreSQL, Keycloak, realm job and seed with compose.yaml's changes, the fake identity
# providers and DNS, then drill.py, which adds the providers an operator adds by hand, starts the API and runs every
# scenario. Throwaway secrets, everything removed at the end. Needs Docker with Compose, Go, openssl and python3.
#   bash test/sso-drill/run.sh            build the API of this tree and run the drill
#   DRILL_KEEP=1 bash test/sso-drill/run.sh    leave the stack up for a look (docker compose -p proxcloud-sso-drill ...)
set -euo pipefail

root="$(cd "$(dirname "$0")/../.." && pwd)"
export DRILL_SRC="$root/test/sso-drill"
export DRILL_DIR="$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/sso-drill.XXXXXX")"
compose=(docker compose -p proxcloud-sso-drill --project-directory "$root/deploy/compose"
         -f "$root/deploy/compose/compose.yaml" -f "$DRILL_SRC/compose.yaml")

finish() {
  local status=$?
  if [ "$status" -ne 0 ]; then
    echo "== the drill failed: the last lines of each service"
    "${compose[@]}" logs --no-color --tail 80 keycloak api fake-idp fake-dns fake-smtp 2>&1 || true
  fi
  if [ -z "${DRILL_KEEP:-}" ]; then
    "${compose[@]}" --profile setup down -v --remove-orphans >/dev/null 2>&1 || true
    rm -rf "$DRILL_DIR"
  fi
  exit "$status"
}
trap finish EXIT

secret() { openssl rand -hex 24; }
# The Compose file's required settings. Only Keycloak, the realm job, the seed and the API start: the Traefik and
# console settings only have to be present.
export PG_PASSWORD="$(secret)" KEYCLOAK_DB_PASSWORD="$(secret)" KC_ADMIN_PASSWORD="$(secret)"
export SSO_CLIENT_SECRET="$(secret)" ENCRYPTION_KEY="$(secret)" PROXCLOUD_VERSION=drill
export AUTH_HOST=localhost APP_HOST=app.drill.test ADMIN_HOST=admin.drill.test API_HOST=api.drill.test URL_PORT=
export HTTP_PORT=18080 HTTPS_PORT=18081

# The drill's CA (in Keycloak's truststore), the certificate of Google's host names and the fake's signing key.
cd "$DRILL_DIR"
openssl req -x509 -newkey rsa:2048 -nodes -keyout ca.key -out ca.pem -days 1 -subj "/CN=sso drill CA" \
  -addext basicConstraints=critical,CA:TRUE -addext keyUsage=critical,keyCertSign,cRLSign 2>/dev/null
openssl req -newkey rsa:2048 -nodes -keyout tls.key -out tls.csr -subj "/CN=accounts.google.com" 2>/dev/null
printf '%s\n' 'subjectAltName=DNS:accounts.google.com,DNS:oauth2.googleapis.com,DNS:openidconnect.googleapis.com,DNS:www.googleapis.com' \
  'basicConstraints=CA:FALSE' 'keyUsage=critical,digitalSignature,keyEncipherment' 'extendedKeyUsage=serverAuth' \
  'subjectKeyIdentifier=hash' 'authorityKeyIdentifier=keyid,issuer' > ext.cnf
openssl x509 -req -in tls.csr -CA ca.pem -CAkey ca.key -CAcreateserial -out tls.crt -days 1 -extfile ext.cnf 2>/dev/null
openssl genrsa -traditional -out sign.key 2048 2>/dev/null
mkdir dns mail && echo '{}' > dns/txt.json
chmod 644 ca.pem tls.crt tls.key sign.key dns/txt.json
chmod 755 dns mail
cd "$root"

if [ -n "${DRILL_API_BIN:-}" ]; then
  cp "$DRILL_API_BIN" "$DRILL_DIR/proxcloud-api"
else
  CGO_ENABLED=0 go build -trimpath -o "$DRILL_DIR/proxcloud-api" ./cmd/api
fi
chmod 755 "$DRILL_DIR/proxcloud-api"

"${compose[@]}" up -d --wait --wait-timeout 300 postgres keycloak fake-idp fake-dns fake-smtp
echo "== realm job"
"${compose[@]}" run --rm keycloak-config >"$DRILL_DIR/realm-job.log" 2>&1 || { tail -40 "$DRILL_DIR/realm-job.log"; exit 1; }
echo "== seed"
"${compose[@]}" run --rm seed >"$DRILL_DIR/seed.log" 2>&1 || { tail -40 "$DRILL_DIR/seed.log"; exit 1; }

export DRILL_COMPOSE="$(python3 -c 'import json, sys; print(json.dumps(sys.argv[1:]))' "${compose[@]}")"
python3 -I "$DRILL_SRC/drill.py"
