#!/bin/bash
# checks.sh NAME: one check of the sandbox itself, without an agent. Exit code 0 is a pass; the output is the log.
set -euo pipefail
d=$(mktemp -d) && cd "$d"

user() { # who we are, and sudo, which the product keeps working in a sandbox (runsc allow-suid)
  id; uname -a; nproc; grep -i -E '^(Cap|NoNewPrivs|Seccomp)' /proc/self/status
  test "$(id -u)" = 1000 && test "$(sudo -n id -u)" = 0
}
git_local() {
  git init -q a && cd a
  for i in $(seq 100); do mkdir "d$i"; for j in $(seq 30); do echo "$i $j" > "d$i/f$j"; done; done
  git add -A && git commit -qm one && git status --short | wc -l
  cd .. && git clone -q --no-hardlinks a b && cd b && git log --oneline && git gc -q && git fsck && test "$(git ls-files | wc -l)" = 3000
}
git_https() { git clone -q --depth 1 https://github.com/golang/example.git e && git -C e log --oneline; }
npm_install() {
  npm init -y >/dev/null && npm install --no-audit --no-fund typescript@5.9.3 express@5.1.0 esbuild@0.25.12
  echo 'const n: number = 42; console.log("built", n)' > a.ts
  npx tsc a.ts && node a.js && npx esbuild a.ts --bundle | grep built
}
pip_install() {
  python3 -m venv v && v/bin/pip install -q --disable-pip-version-check requests==2.32.5 numpy==2.3.4
  v/bin/python -c 'import numpy, requests; print(numpy.arange(10).sum(), requests.get("https://pypi.org/simple/six/").status_code)' | grep '45 200'
}
go_build() {
  go mod init example.com/x && go get rsc.io/quote@v1.5.2
  printf 'package main\nimport ("fmt"; "rsc.io/quote")\nfunc main() { fmt.Println(quote.Go()) }\n' > main.go
  go build -o x . && ./x | grep -i communicating
}
apt_install() { sudo -n apt-get update -qq && sudo -n apt-get install -y -qq --no-install-recommends jq && echo '{"a":42}' | jq .a | grep 42; }
browser() { # the page's own script must have run; its inner sandbox is off, as in the product's browser template
  echo '<h1>?</h1><script>document.querySelector("h1").textContent = "sum " + (40 + 2)</script>' > p.html
  chromium --headless --no-sandbox --disable-gpu --user-data-dir="$d/c" --dump-dom "file://$d/p.html" | grep 'sum 42'
  chromium --headless --no-sandbox --disable-gpu --user-data-dir="$d/c" --screenshot="$d/p.png" "file://$d/p.html"
  test "$(head -c 4 p.png | tail -c 3)" = PNG
}
postgres() {
  initdb -D "$d/pg" -A trust >/dev/null
  start() { pg_ctl -D "$d/pg" -w -t 60 -l "$d/log" -o "-c listen_addresses='' -k $d" start || { cat "$d/log"; return 1; }; }
  start
  psql -h "$d" -d postgres -v ON_ERROR_STOP=1 -c 'create table t as select g from generate_series(1, 200000) g' -c 'create index on t(g)'
  pg_ctl -D "$d/pg" -w -m fast stop && start
  psql -h "$d" -d postgres -tAc 'select sum(g) from t' | grep 20000100000
  pg_ctl -D "$d/pg" -w -m fast stop
}
watchers() { # what a dev server uses: a file made deep in the tree by another process is seen
  mkdir -p w/deep
  timeout 30 node -e '
    require("fs").watch("w", {recursive: true}, (event, name) => { console.log(event, name); if (/made/.test(name)) process.exit(0) });
    setTimeout(() => require("child_process").exec("echo x > w/deep/made"), 1000);
    setTimeout(() => { console.log("no event"); process.exit(1) }, 15000)'
}
disk() { dd if=/dev/zero of=f bs=1M count=1024 conv=fsync 2>&1 && test "$(stat -c %s f)" = 1073741824; }
memory() { python3 -c 'b = bytearray(1 << 30); b[::4096] = b"x" * len(b[::4096]); print(sum(b[::4096]) == 120 * (1 << 18))' | grep True; }

"$1"
rm -rf "$d"
