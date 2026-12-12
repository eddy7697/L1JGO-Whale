#!/usr/bin/env python3
"""Apply Eddy's migrations offline, export allowlisted game templates in memory and compare."""

import hashlib
from io import BytesIO
from pathlib import Path
import subprocess
import time
import uuid

from audit_eddy_content import ROOT, TABLES, audit

DB = Path("E:/L1JTW-Eddy/db")


def docker(*args, **kwargs):
    return subprocess.run(["docker", *args], check=True, timeout=120, **kwargs)


def migrate(client, db_root=DB):
    files = sorted((db_root / "migrations").glob("*.sql"))
    if not files:
        raise ValueError("missing migration scripts")
    digest = hashlib.sha256()
    # The base SQL creates and selects l1jtw. Do not use Eddy's deployment
    # runner, environment files, mounts or any existing database.
    for path in [db_root / "l1jtw_InnoDB.sql", *files]:
        db = ["l1jtw"] if path.parent.name == "migrations" else []
        with path.open("rb") as stream:
            if db:
                digest.update(path.name.encode() + b"\0" + hashlib.sha256(stream.read()).digest())
                stream.seek(0)
            result = subprocess.run(["docker", *client, *db], stdin=stream, stdout=subprocess.DEVNULL,
                                    stderr=subprocess.PIPE, timeout=120)
        if result.returncode:
            raise RuntimeError(f"{path.name}: {result.stderr.decode(errors='replace')[:350]}")
    return len(files), files[-1].name, digest.hexdigest()


def snapshot():
    name = "eddy-content-audit-" + uuid.uuid4().hex
    cid = docker("run", "--pull=never", "--rm", "--detach", "--name", name,
                 "--network", "none", "--tmpfs", "/var/lib/mysql:rw,size=1g",
                 "--env", "MYSQL_ALLOW_EMPTY_PASSWORD=1", "mysql:8.0",
                 "--skip-networking", "--skip-log-bin", stdout=subprocess.PIPE).stdout.decode().strip()
    try:
        client = ["exec", "-i", cid, "mysql", "--protocol=SOCKET", "-uroot",
                  "--default-character-set=utf8mb4", "--binary-mode", "--local-infile=0"]
        # The image starts a temporary server while initializing. Only the final
        # server runs as PID 1, so a successful ping by itself would be premature.
        for _ in range(80):
            if docker("exec", cid, "cat", "/proc/1/comm", stdout=subprocess.PIPE).stdout.strip() == b"mysqld":
                version = subprocess.run(["docker", *client, "-NBe", "SELECT VERSION()"],
                                         capture_output=True, timeout=10)
                if version.returncode == 0:
                    break
            time.sleep(1)
        else:
            raise TimeoutError("isolated MySQL startup timed out")
        manifest = migrate(client)
        export = docker("exec", cid, "mysqldump", "--protocol=SOCKET", "-uroot",
                        "--default-character-set=utf8mb4", "--compact", "--skip-extended-insert",
                        "--set-gtid-purged=OFF", "--no-tablespaces", "--skip-triggers",
                        "l1jtw", *TABLES, stdout=subprocess.PIPE).stdout
        info = (version.stdout.decode().strip(), *manifest)
        return BytesIO(export), info
    finally:
        docker("rm", "--force", "--volumes", cid, stdout=subprocess.DEVNULL)


if __name__ == "__main__":
    dump, info = snapshot()
    report = audit(dump, migrated=info)
    (ROOT / "docs/EDDY_MIGRATED_AUDIT.md").write_text(report, encoding="utf-8", newline="\n")
