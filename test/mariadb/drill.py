#!/usr/bin/env python3
"""The MariaDB drill: the database chart against the real mariadb-operator with its webhook, on a local cluster.

Three machines whose volumes cannot move (kind), the Cilium and the operator of the platform BOM, a RustFS store. Two
charts: the one the BOM pinned when this was written (0.6.2) and the chart of this tree. Every defect of DEFECTS is looked for on
both; OPEN says on which chart it is still expected. A defect that is gone fails the drill as well as a new one, so the
pull request that repairs it takes it out of OPEN. Then databases made on 0.6.2 take the chart of this tree.

Not here: ArgoCD (helm does what its sync does: merge, prune, and stop at a refusal), Proxmox storage, a load balancer.
By hand, before a lab run. Needs docker, kind, kubectl, helm and curl, about 12 GiB of memory and half an hour.

  python3 test/mariadb/drill.py               all of it, and the cluster is removed at the end
  python3 test/mariadb/drill.py up            the cluster only; then any of: single, three, delete, update, big; then down
  python3 test/mariadb/drill.py big           a backup and a restore of DRILL_GIB (5) that do not compress, measured (not part of "all")

It works in a directory of its own below DRILL_DIR (or the temporary directory) and with a cluster whose name it makes up,
and removes these two only. Its own check is test/mariadb/test_drill.py.
"""
import base64
import concurrent.futures
import json
import os
import pathlib
import re
import secrets
import shutil
import subprocess
import sys
import tempfile
import time

ROOT = pathlib.Path(__file__).resolve().parents[2]
NAME = "proxcloud-mariadb-drill"
NODE = "kindest/node:v1.36.4@sha256:099e049362a1526b2db71494e1947aae99bd16290d7c895f2b7ea312e3cbfaed"
NS = "db"
BUCKET = "drill"
# The first MariaDB chart that went to a platform. Its digest is the one deploy/platform/platform-bom.yaml had.
OLD = ("0.6.2", "4c9d533ec0d99d13ae34895b976b794695acf9f91b39c6d22ca09983635377fd")
KEY, SECRET = "drilldrill", "drilldrilldrill"

DEFECTS = {
    "D1": "a restored database does not come up",
    "D2": "from one to three instances the new ones miss the old rows",
    "D3": "from three to one instance while another one than the first takes the writes: no primary, and the newest rows can go",
    "D4": "a changed backup schedule is refused",
    "D5": "app has 20 connections at most, a customer's own user 10",
    "D6": "a new password does not work within 90 seconds",
    "D7": "a deleted database leaves its volumes",
    "D8": "binary logs never expire",
    "D9": "the staging copy of a backup has no limit",
    "D10": "a version upgrade leaves the system tables old",
    "D11": "the backup of one instance does not come up as three: it has no binary log position to start the replicas from",
}
OPEN = {
    "old": set(DEFECTS),
    # D1, D6 and D7 are the portal's to repair, so a chart alone keeps them. With D1 the customer's console gets its
    # Restore button for MariaDB back (DatabaseBackups.tsx).
    "tree": set(DEFECTS) - {"D4"},
}

BOM = (ROOT / "deploy/platform/platform-bom.yaml").read_text()
OPERATOR = re.search(r'repo: "(https://helm\.mariadb\.com/mariadb-operator)", name: mariadb-operator, version: ([\d.]+), digest: "sha256:(\w+)"', BOM)
CILIUM = re.search(r'name: cilium, version: ([\d.]+), digest: "sha256:(\w+)"', BOM)
RUSTFS = re.search(r'^  rustfs: "([^"]+)"', BOM, re.M).group(1)
# The machines of the cluster need not reach a registry: the host pulls and hands over.
IMAGES = [f"ghcr.io/mariadb-operator/mariadb-operator:{OPERATOR[2]}", RUSTFS.partition("@")[0], "docker.io/library/haproxy:3.0-alpine"] + \
    [f"docker.io/library/mariadb:{v}" for v in re.findall(r'docker\.io/library/mariadb:([\d.]+)', (ROOT / "deploy/charts/database-cluster/templates/_helpers.tpl").read_text()) if not v.startswith("10.6")]

WORK = pathlib.Path(os.environ.get("DRILL_DIR") or tempfile.gettempdir()) / NAME
ENV = {**os.environ, "KUBECONFIG": str(WORK / "kubeconfig")}
RUN = f"{int(time.time()) % 0xffff:04x}"  # new names each time, so a step can be repeated on one cluster
failures = []


def run(*args, stdin=None, check=True, timeout=600):
    p = subprocess.run([str(a) for a in args], input=stdin, capture_output=True, text=True, env=ENV, timeout=timeout)
    if check and p.returncode:
        raise RuntimeError(f"{' '.join(map(str, args))[:300]}: {p.stderr.strip()[-1500:] or p.stdout.strip()[-1500:]}")
    return p if not check else p.stdout


def kube(*args, **kw):
    return run("kubectl", "-n", NS, *args, **kw)


def get(*args):
    p = kube("get", *args, "-o", "json", check=False)
    return json.loads(p.stdout) if p.returncode == 0 else None


def wait(what, seconds, probe):
    """The first true answer of probe. It is asked for as long as the time allows, an error counts as no."""
    end, last = time.time() + seconds, None
    while time.time() < end:
        try:
            got = probe()
            if got:
                return got
            last = got
        except (RuntimeError, subprocess.TimeoutExpired) as e:
            last = str(e)[-300:]
        time.sleep(3)
    raise RuntimeError(f"{what}: not within {seconds} s ({last})")


def say(ok, text):
    print(("ok    " if ok else "FAIL  ") + text, flush=True)
    if not ok:
        failures.append(text)


def judge(chart, defect, seen, detail):
    want = defect in OPEN[chart]
    say(seen == want, f"{chart:4} {defect}: {'' if seen else 'not seen: '}{DEFECTS[defect]} ({detail})"
        + ("" if seen == want else ". Expected " + ("it: take it out of OPEN" if want else "it to be repaired")))


def refused(out):
    """The operator's webhook held the schedule. Any other error is not D4, and stops the step."""
    if out.returncode and "'spec.schedule.cron' field is immutable" not in out.stderr:
        raise RuntimeError(f"the changed schedule failed for another reason: {out.stderr.strip()[-500:]}")
    return out.returncode != 0


# --- the cluster ---

def cluster():
    """The name `up` made up and wrote down. No other cluster has it, so nothing of anyone else is used or removed."""
    return (WORK / "cluster").read_text()


def pulled(url, name, version, digest):
    path = WORK / f"{name}-{version}.tgz"
    if not path.exists():
        p = run("helm", "pull", *([url] if url.startswith("oci://") else [name, "--repo", url]), "--version", version, "-d", WORK, check=False)
        # The digest of an OCI chart is its manifest's, which helm prints; the other one is the file's.
        if p.returncode or digest not in p.stdout + p.stderr + run("sha256sum", path):
            path.unlink(missing_ok=True)
            raise RuntimeError(f"{path.name} is not the pinned chart: {p.stderr[-500:]}")
    return path


def up():
    if not WORK.exists():
        WORK.mkdir(parents=True)
        (WORK / "cluster").write_text(f"{NAME}-{secrets.token_hex(3)}")
    elif not (WORK / "cluster").exists():
        sys.exit(f"{WORK} is there and is not of this drill: move it, or set DRILL_DIR")
    if cluster() not in run("kind", "get", "clusters").split():
        config = {"kind": "Cluster", "apiVersion": "kind.x-k8s.io/v1alpha4", "networking": {"disableDefaultCNI": True}, "nodes": [{"role": "control-plane"}] + [{"role": "worker"}] * 3}
        run("kind", "create", "cluster", "--name", cluster(), "--image", NODE, "--config", "-", "--kubeconfig", ENV["KUBECONFIG"], stdin=json.dumps(config))
    if not get("namespace", NS):
        run("kubectl", "create", "namespace", NS)
    cilium = [pulled("oci://ghcr.io/mutex-solutions/charts-mirror/cilium", "cilium", CILIUM[1], CILIUM[2]), "-n", "kube-system", "--set",
              "ipam.mode=kubernetes,operator.replicas=1,envoy.enabled=false,hubble.enabled=false,image.useDigest=false,operator.image.useDigest=false"]
    images = IMAGES + sorted(set(re.findall(r'image: "?([^\s"]+)', run("helm", "template", "cilium", *cilium))))
    for image in images:
        if run("docker", "image", "inspect", image, check=False).returncode:  # a registry counts pulls
            run("docker", "pull", "-q", image)
    run("kind", "load", "docker-image", "--name", cluster(), *images)
    run("helm", "upgrade", "--install", "cilium", *cilium, "--wait", "--timeout", "8m", timeout=560)
    operator = pulled(OPERATOR[1], "mariadb-operator", OPERATOR[2], OPERATOR[3])
    run("helm", "upgrade", "--install", "mariadb-operator", operator, "-n", "mariadb-operator", "--create-namespace", "--set", "crds.enabled=true", "--wait", "--timeout", "8m", timeout=560)
    run("kubectl", "-n", NS, "apply", "-f", "-", stdin=json.dumps({"apiVersion": "v1", "kind": "List", "items": [
        {"apiVersion": "apps/v1", "kind": "Deployment", "metadata": {"name": "store"}, "spec": {
            "selector": {"matchLabels": {"app": "store"}}, "template": {"metadata": {"labels": {"app": "store"}}, "spec": {
                "securityContext": {"runAsUser": 0},
                "containers": [{"name": "rustfs", "image": RUSTFS.partition("@")[0], "ports": [{"containerPort": 9000}], "env": [
                    {"name": "RUSTFS_ACCESS_KEY", "value": KEY}, {"name": "RUSTFS_SECRET_KEY", "value": SECRET},
                    {"name": "RUSTFS_VOLUMES", "value": "/data"}, {"name": "RUSTFS_ADDRESS", "value": ":9000"}],
                    "volumeMounts": [{"name": "data", "mountPath": "/data"}, {"name": "data", "mountPath": "/logs", "subPath": "logs"}]}],
                "volumes": [{"name": "data", "emptyDir": {}}]}}}},
        {"apiVersion": "v1", "kind": "Service", "metadata": {"name": "store"}, "spec": {
            "type": "NodePort", "selector": {"app": "store"}, "ports": [{"port": 9000, "nodePort": 30900}]}}]}))
    kube("rollout", "status", "deployment/store", "--timeout=300s")
    wait("the bucket", 60, lambda: s3("PUT", f"/{BUCKET}") or "<Name>" in s3("GET", f"/{BUCKET}?list-type=2"))


def down():
    if not (WORK / "cluster").exists():
        return print(f"nothing of this drill in {WORK}")
    run("kind", "delete", "cluster", "--name", cluster())
    shutil.rmtree(WORK)


def s3(method, path):
    node = run("docker", "inspect", "-f", "{{.NetworkSettings.Networks.kind.IPAddress}}", f"{cluster()}-worker").strip()
    return run("curl", "-sS", "--max-time", 20, "-X", method, "--aws-sigv4", "aws:amz:us-east-1:s3", "--user", f"{KEY}:{SECRET}", f"http://{node}:30900{path}")


def when(file):
    """The second a backup started, as the portal gives it to the operator."""
    return "{}{}{}{}-{}{}-{}{}T{}{}:{}{}:{}{}Z".format(*re.search(r"\d{14}", file)[0])


def files(db):
    """The names of a database's backups in the store, oldest first."""
    raw = s3("GET", f"/{BUCKET}?list-type=2&prefix=proxcloud%2F{db}%2F")
    return sorted(k.rsplit("/", 1)[1] for k in re.findall(r"<Key>([^<]+)</Key>", raw))


# --- one database ---

def chart(which):
    return ROOT / "deploy/charts/database-cluster" if which == "tree" else pulled("oci://ghcr.io/mutex-solutions/charts/database-cluster", "database-cluster", *OLD)


def secret(name, **data):
    kube("apply", "-f", "-", stdin=json.dumps({"apiVersion": "v1", "kind": "Secret", "metadata": {"name": name}, "stringData": data}))


class DB:
    def __init__(self, which, db, version="11.8", instances=1, restore=None, at="", root_of=None, size=2):
        self.id, self.chart = db, which
        s3_block = {"endpoint": "http://store:9000", "bucket": BUCKET, "pathStyle": True, "credsSecret": f"{db}-backup-s3"}
        self.values = {
            "engine": "mariadb", "engineVersion": version, "instances": instances, "resources": {"cpu": "500m", "memoryGi": 1},
            "storage": {"sizeGi": size}, "network": {"allowedCidrs": []}, "scheduling": {"zoneKey": "kubernetes.io/hostname"},
            "proxcloud": {"projectId": "0" * 24, "resourceId": db, "displayName": db},
            "databases": [{"name": "shop"}], "users": [{"name": "own", "databases": ["shop"]}],
            "backup": {"enabled": True, "schedule": "0 2 * * 0", "retentionDays": 7, "s3": s3_block},
            "mariadb": {"haproxy": {"memoryGi": 1, "cpu": "50m"}},
        }
        if restore:
            self.values["restore"] = {"sourceId": restore, "credsSecret": f"{db}-backup-s3", "s3": s3_block, **({"targetTime": at} if at else {})}
        if root_of:  # what the portal has to do for a restore: the copy carries the root password of its source
            secret(f"{db}-root", password=base64.b64decode(get("secret", f"{root_of}-root")["data"]["password"]).decode())
        secret(f"{db}-auth", password="first-password")
        secret(f"{db}-u-own", username="own", password="own-password")
        secret(f"{db}-backup-s3", AWS_ACCESS_KEY_ID=KEY, AWS_SECRET_ACCESS_KEY=SECRET)
        self.apply()

    def apply(self, check=True):
        return run("helm", "upgrade", "--install", self.id, chart(self.chart), "-n", NS, "-f", "-", stdin=json.dumps(self.values), check=check)

    def mariadb(self):
        return get("mariadb", self.id) or {}

    def ready(self, seconds=420):
        def probe():
            db = self.mariadb()
            sts = get("statefulset", self.id) or {}
            return any(c["type"] == "Ready" and c["status"] == "True" for c in db.get("status", {}).get("conditions", [])) and \
                sts.get("status", {}).get("readyReplicas") == self.values["instances"] and \
                sts["status"].get("updatedReplicas") == self.values["instances"]
        wait(f"{self.id} ready", seconds, probe)
        return self

    def sql(self, statement, pod=0, user="root", password=None):
        login = f"-uroot -p\"$MARIADB_ROOT_PASSWORD\"" if user == "root" else f"-h 127.0.0.1 -u{user} -p{password}"
        return kube("exec", f"{self.id}-{pod}", "-c", "mariadb", "--", "sh", "-c", f'mariadb {login} -N -B -e "$0"', statement, timeout=90).strip()

    def fill(self, rows, pod=0):
        wait("the database app", 120, lambda: self.sql("SHOW DATABASES LIKE 'app'", pod))  # made after the server is ready
        self.sql(f"USE app; CREATE TABLE IF NOT EXISTS t (n INT PRIMARY KEY AUTO_INCREMENT, v CHAR(36)); INSERT INTO t (v) SELECT UUID() FROM seq_1_to_{rows}", pod)

    def rows(self, pod=0):
        try:
            return int(self.sql("SELECT COUNT(*) FROM app.t", pod))
        except RuntimeError as e:
            if "ERROR 1146" in str(e) or "ERROR 1049" in str(e):  # no such table, no such database
                return "no table"
            raise  # an instance that does not answer says nothing about its rows

    def backups(self):
        return [b for b in get("physicalbackups")["items"] if b["spec"]["mariaDbRef"]["name"] == self.id]

    def backed_up(self, more_than=0, seconds=240):
        return wait(f"{self.id}: more than {more_than} backups", seconds, lambda: len(files(self.id)) > more_than and files(self.id))

    def back_up_now(self):
        had = self.backed_up()  # the first one, which starts by itself
        self.values["backup"]["runAt"] = time.strftime("%Y%m%d-%H%M%S", time.gmtime())
        self.apply()
        return self.backed_up(len(had))


# --- the defects ---

def single(which):
    p = f"pc-d-{RUN}{which[0] == 't':d}"
    db = DB(which, p + "001", version="11.4").ready()
    db.backed_up()
    db.fill(100)
    first = db.back_up_now()
    older = when(first[-1])
    db.fill(50)
    first = db.back_up_now()

    users = dict(line.split("\t") for line in db.sql("SELECT user, max_user_connections FROM mysql.user WHERE user IN ('app','own')").splitlines())
    judge(which, "D5", users == {"app": "20", "own": "10"}, f"max_user_connections {users}")

    kube("patch", "secret", f"{db.id}-auth", "--type=merge", "-p", '{"stringData":{"password":"second-password"}}')
    try:
        wait("the new password", 90, lambda: db.sql("SELECT 1", user="app", password="second-password") == "1")
        judge(which, "D6", False, "the new password works")
    except RuntimeError:
        judge(which, "D6", db.sql("SELECT 1", user="app", password="first-password") == "1", "the old one still does")

    # What the portal reads as the last run: the second of status.lastScheduleTime is the one in the file's name.
    last = db.backups()[0]["status"]["lastScheduleTime"]
    say(f"physicalbackup-{re.sub('[^0-9]', '', last)}.xb.gz" == files(db.id)[-1], f"{which:4} the file carries the second of the last run ({last}, {files(db.id)[-1]})")

    pod = get("pod", f"{db.id}-0")["metadata"]["uid"]
    db.values["backup"]["schedule"] = "0 3 * * *"
    out = db.apply(check=False)
    judge(which, "D4", refused(out), "by the operator's webhook" if out.returncode else "applied")
    if out.returncode == 0:
        after = db.backed_up(len(first))
        crons = [b["spec"]["schedule"]["cron"] for b in db.backups()]
        say(set(first) <= set(after) and crons == ["0 3 * * *"], f"{which:4} the new schedule took a backup, the files of the old one stay, one object is left ({after}, {crons})")
        db.values["backup"]["retentionDays"] = 5
        now = db.back_up_now()
        say(len(db.backups()) == 1, f"{which:4} retention and a run by hand change the object in place ({now})")
        say(get("pod", f"{db.id}-0")["metadata"]["uid"] == pod, f"{which:4} the database did not restart for it")
    else:
        db.values["backup"]["schedule"] = "0 2 * * 0"
        db.apply()

    copy = DB(which, p + "002", version="11.4", restore=db.id)
    try:
        copy.ready(300)
        judge(which, "D1", False, "it is ready")
    except RuntimeError as e:
        judge(which, "D1", True, str(e)[-60:])
    good = DB(which, p + "003", version="11.4", restore=db.id, at=older, root_of=db.id).ready()
    say(good.rows() == 100 and db.rows() == 150, f"{which:4} with the root password of the source it does, from the backup of {older} and not the newest: {good.rows()} of {db.rows()} rows")
    wide = DB(which, p + "006", version="11.4", instances=3, restore=db.id, at=older, root_of=db.id)
    try:
        wide.ready()
        judge(which, "D11", False, "three instances are ready")
    except RuntimeError:
        info = kube("exec", f"{wide.id}-1", "-c", "mariadb", "--", "grep", "binlog_pos", "/var/lib/mysql/mariadb_backup_info").strip()
        judge(which, "D11", info == "binlog_pos =", f"{wide.rows(1)} rows on the second instance, not ready, '{info}'")

    db.values["engineVersion"] = "11.8"
    db.apply()
    wait("11.8", 300, lambda: db.sql("SELECT VERSION()").startswith("11.8"))
    db.ready()
    old = kube("exec", f"{db.id}-0", "-c", "mariadb", "--", "sh", "-c", 'mariadb-upgrade -uroot -p"$MARIADB_ROOT_PASSWORD" --check-if-upgrade-is-needed', check=False)
    judge(which, "D10", old.returncode == 0, (old.stdout + old.stderr).strip()[-120:])

    db.values["instances"] = 3
    db.apply()
    wait("three instances that answer", 300, lambda: [db.sql("SELECT 1", i) for i in range(3)] == ["1"] * 3)
    time.sleep(60)
    counts = [db.rows(i) for i in range(3)]
    judge(which, "D2", counts != [150] * 3, f"rows on each instance: {counts}")


def three(which):
    db = DB(which, f"pc-d-{RUN}{which[0] == 't':d}004", instances=3).ready(600)
    db.fill(100)
    logs = db.sql("SELECT @@binlog_expire_logs_seconds, @@max_binlog_total_size")
    judge(which, "D8", logs == "0\t0", f"binlog_expire_logs_seconds, max_binlog_total_size: {logs}")

    before = db.back_up_now()
    job = next(j for j in get("jobs")["items"] if j["metadata"]["name"].startswith(db.id))
    spec = job["spec"]["template"]["spec"]
    limits = [v["emptyDir"].get("sizeLimit") for v in spec["volumes"] if "emptyDir" in v]
    judge(which, "D9", limits == [None] and not any((c.get("resources") or {}).get("limits") for c in spec["containers"] + spec["initContainers"]),
          f"emptyDir limits {limits}, timeout {db.backups()[0]['spec']['timeout']}")

    kube("patch", "mariadb", db.id, "--type=merge", "-p", '{"spec":{"replication":{"primary":{"podIndex":1}}}}')
    wait("the switchover", 180, lambda: db.mariadb()["status"].get("currentPrimaryPodIndex") == 1)
    db.ready()
    db.fill(50, pod=1)
    after = db.back_up_now()
    say(True, f"{which:4} a backup before and one after the primary moved ({after})")
    copy = DB(which, db.id[:-1] + "7", instances=3, restore=db.id, at=when(before[-1]), root_of=db.id).ready(600)
    rows = [copy.rows(i) for i in range(3)]
    say(rows == [100] * 3, f"{which:4} the backup of {when(before[-1])}, not the newest, is on all three instances of a new database: rows {rows}, the source has {db.rows(1)}")

    db.sql("STOP ALL SLAVES SQL_THREAD", 0)  # a replica that is behind, as under load
    db.fill(50, pod=1)
    db.values["instances"] = 1
    db.apply()
    wait("one instance", 300, lambda: get("pod", f"{db.id}-1") is None)
    try:
        db.ready(240)
        judge(which, "D3", db.rows() != 200, f"{db.rows()} of 200 rows, the ones the kept instance had applied")
    except RuntimeError:  # the primary was the second instance, which is gone, and the operator names no other one
        judge(which, "D3", True, f"{db.rows()} of 200 rows, and {[c['message'] for c in db.mariadb()['status']['conditions'] if c['type'] == 'Ready']}")


def delete(which):
    db = DB(which, f"pc-d-{RUN}{which[0] == 't':d}005").ready()
    run("helm", "uninstall", db.id, "-n", NS)
    wait("the pods are gone", 180, lambda: get("pod", f"{db.id}-0") is None)
    time.sleep(20)
    left = [c["metadata"]["name"] for c in get("pvc")["items"] if c["metadata"]["name"].startswith(f"storage-{db.id}-")]
    judge(which, "D7", bool(left), f"{left}")


def update():
    """Databases made on 0.6.2 take the chart of this tree: one whose changed schedule was refused, a restored one, 10.11 with three."""
    db = DB("old", f"pc-d-{RUN}2011").ready()
    db.fill(100)
    db.back_up_now()
    copy = DB("old", f"pc-d-{RUN}2012", restore=db.id, root_of=db.id).ready()
    triple = DB("old", f"pc-d-{RUN}2013", version="10.11", instances=3).ready(600)
    triple.fill(100)
    triple.backed_up()
    db.values["backup"]["schedule"] = "0 4 * * *"
    say(refused(db.apply(check=False)), "old  the schedule change is refused before the update")
    for d in (db, copy, triple):
        had, uid = files(d.id), get("pod", f"{d.id}-0")["metadata"]["uid"]
        d.chart = "tree"
        out = d.apply(check=False)
        say(out.returncode == 0, f"tree {d.id} ({d.values['engineVersion']}, {d.values['instances']}) takes the chart {out.stderr.strip()[-300:]}")
        if out.returncode:
            continue
        d.ready(600)
        after, objects = d.backed_up(len(had)), [(b["metadata"]["name"], b["spec"]["schedule"]["cron"]) for b in d.backups()]
        restarted = get("pod", f"{d.id}-0")["metadata"]["uid"] != uid
        say(set(had) <= set(after) and len(objects) == 1 and objects[0][1] == d.values["backup"]["schedule"] and d.rows() == 100,
            f"tree {d.id}: rows {d.rows()}, backups {len(had)} then {len(after)}, {objects}, {'restarted' if restarted else 'not restarted'}")


def big():
    # Half of a machine's system disk is for the copy, the other half for the system, its images and logs.
    disk = 40
    fits = lambda top: (top <= disk * 1024 // 2, f"{top} MiB of the {disk * 1024 // 2} that a disk of {disk} GiB has for it")  # noqa: E731
    gib = int(os.environ.get("DRILL_GIB", "5"))
    db = DB("tree", f"pc-d-{RUN}3011", size=gib * 3)
    db.values["resources"] = {"cpu": "4", "memoryGi": 4}
    db.apply()
    db.ready()
    had = db.backed_up()
    db.sql("CREATE TABLE app.b (n INT PRIMARY KEY AUTO_INCREMENT, v LONGBLOB)")
    for _ in range(gib * 2):  # 512 MiB of random bytes each, 128 KiB a row
        kube("exec", f"{db.id}-0", "-c", "mariadb", "--", "bash", "-c", "(echo 'SET autocommit=0;'; head -c 536870912 /dev/urandom | base64 -w 174764 | sed 's/.*/INSERT INTO b (v) VALUES (FROM_BASE64(\"&\"));/'; echo 'COMMIT;') | mariadb -uroot -p\"$MARIADB_ROOT_PASSWORD\" --max-allowed-packet=64M app", timeout=900)
    sums = db.sql("CHECKSUM TABLE app.b")

    def peak(prefix, done):
        top, took = 0, time.time()
        while not done():
            if time.time() - took > 3600:
                raise RuntimeError(f"{prefix}: not over after an hour, {top} MiB staged so far")
            for pod in get("pods")["items"]:
                if pod["metadata"]["name"].startswith(prefix) and pod["spec"].get("nodeName"):
                    path = f"/var/lib/kubelet/pods/{pod['metadata']['uid']}/volumes/kubernetes.io~empty-dir"
                    out = run("docker", "exec", pod["spec"]["nodeName"], "du", "-sm", path, check=False).stdout.split()
                    top = max(top, int(out[0]) if out else 0)
            time.sleep(1)
        return top, time.time() - took

    db.values["backup"]["runAt"] = "20260101-000000"
    db.apply()
    top, took = peak(db.id + "-b", lambda: len(files(db.id)) > len(had))
    ok, room = fits(top)
    say(ok, f"tree the backup of {gib} GiB staged {room}, and took {took:.0f} s")
    copy = DB("tree", f"pc-d-{RUN}3012", restore=db.id, root_of=db.id, size=gib * 3)

    def up_again():
        try:
            return copy.sql("CHECKSUM TABLE app.b") == sums
        except RuntimeError:
            return False
    top, took = peak(copy.id, up_again)
    ok, room = fits(top)
    say(ok, f"tree its restore staged {room}, was up after {took:.0f} s, and the checksums are equal")


def main(steps):
    if steps == ["all"]:
        if WORK.exists():
            sys.exit(f"{WORK} is there, perhaps from an earlier `up`: run the steps by name, or `down` first")
        try:
            play(steps)
        finally:
            down()
    else:
        play(steps)
    if failures:
        sys.exit(f"{len(failures)} failed")


def play(steps):
    if "up" in steps or steps == ["all"]:
        up()
    jobs = [(f, w) for f in (single, three, delete) for w in ("old", "tree") if f.__name__ in steps or steps == ["all"]]
    jobs += [(f,) for f in (update, big) if f.__name__ in steps or (steps == ["all"] and f is not big)]
    with concurrent.futures.ThreadPoolExecutor(max_workers=6) as pool:
        for job, done in [(j, pool.submit(*j)) for j in jobs]:
            try:
                done.result()
            except Exception as e:  # noqa: BLE001  one part that stops must not hide what the others found
                say(False, f"{job[0].__name__} {' '.join(job[1:])} stopped: {e}")
    if "down" in steps:
        down()


if __name__ == "__main__":
    main(sys.argv[1:] or ["all"])
