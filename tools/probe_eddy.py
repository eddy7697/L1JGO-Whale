"""Run the Godot probes on an isolated local Eddy reference. Uses no deployment DB or .env."""
import argparse
import os
from pathlib import Path
import secrets
import shutil
import socket
import subprocess
import tempfile
import time

from audit_eddy_migrated import ROOT, docker, migrate


def fixtures(password):
    # Synthetic players match the two loadfixture rows in testbot_load.ps1.
    sql = []
    for i in range(2):
        char, account = 10000 + i, f"load{i:03}"
        sql.extend([
            f"INSERT INTO accounts(login,password,lastactive,access_level,character_slot) "
            f"VALUES ('{account}',TO_BASE64(UNHEX(SHA1('{password}'))),NOW(),0,8)",
            "INSERT INTO characters(account_name,objid,char_name,birthday,level,HighLevel,Exp,MaxHp,CurHp,"
            "MaxMp,CurMp,Ac,Str,Dex,Con,Wis,Cha,Intel,OriginalStr,OriginalDex,OriginalCon,OriginalWis,"
            "OriginalCha,OriginalInt,Class,Type,Heading,LocX,LocY,MapID,Food) "
            f"VALUES ('{account}',{char},'{account}',NOW(),50,50,55810962,1000,1000,100,100,10,"
            f"18,12,18,10,10,10,18,12,18,10,10,10,734,3,{2+i*4},{32020+i},32020,4,225)",
        ])
        for skill in [1, 3, 13]:
            sql.append(f"INSERT INTO character_skills(char_obj_id,skill_id) VALUES ({char},{skill})")
        for n, (item, count) in enumerate([(40308, 1000000), (40010, 100)] + [(1, 1)] * 6):
            sql.append("INSERT INTO character_items(char_id,item_id,count,bless,id,sort_order) "
                       f"VALUES ({char},{item},{count},1,{1000000+i*100+n},{n+1})")
    return (";\n".join(sql) + ";\n").encode()


def probe(args, tmp, db_port, db_password, password):
    for folder in ["data", "maps", "config"]:
        shutil.copytree(args.eddy / folder, tmp / folder)
    for folder in ["log", "logBackup", "emblem"]:
        (tmp / folder).mkdir()
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        port = s.getsockname()[1]
    # Do not read the deployment dotenv or inherit any production L1J_* overrides.
    env = {k: v for k, v in os.environ.items() if not k.upper().startswith("L1J_")}
    env.update(L1J_SERVER_HOST="127.0.0.1", L1J_SERVER_PORT=str(port), L1J_CP_API_ENABLED="false",
               L1J_DB_URL=f"jdbc:mysql://127.0.0.1:{db_port}/l1jtw?useSSL=false&allowPublicKeyRetrieval=true&serverTimezone=Asia/Taipei",
               L1J_DB_LOGIN="root", L1J_DB_PASSWORD=db_password, L1J_AUTO_CREATE_ACCOUNTS="false",
               L1J_GODOT_BUFF_ICON_PACKET="true", L1J_GODOT_ITEM_DESC_NO_GFX_FALLBACK="true",
               L1J_GODOT_SKILL_DELAY_PACKET="true", L1J_GODOT_SHOP_BLESS_PREFIX="true")
    with (tmp / "server.log").open("wb") as log:
        java = subprocess.Popen([Path(os.environ["JAVA_HOME"]) / "bin/java", "-Dfile.encoding=UTF-8", "-Dsun.stderr.encoding=UTF-8", "-Xmx1024m",
                                 "-jar", args.eddy / "L1JServer.jar"], cwd=tmp, env=env,
                                stdin=subprocess.DEVNULL, stdout=log, stderr=log)
    try:
        deadline = time.monotonic() + 100
        while java.poll() is None and time.monotonic() < deadline:
            try:
                with socket.create_connection(("127.0.0.1", port), 2) as sock:
                    sock.settimeout(80)
                    if sock.recv(1):
                        break
            except OSError:
                time.sleep(.5)
        else:
            raise RuntimeError("Eddy failed to start")
        checks = [
            ("smoke_login_380", "load000", ["PASS: in world as id 10000 on map 4", "inventory: 8 entries",
                                              "vitals: hp 1000/1000 mp 100/100"]),
            ("godot_session_probe", "load000", ["PASS: inventory contents and order after relog",
                                                   "PASS: party rejection and acceptance",
                                                   "PASS: local, party and whisper chat", "PASS: clanless pledge info returns 11"]),
            ("smoke_skill_delay_380", "load001", ["PASS: server reported the shared skill delay",
                                                     "reported total 500 ms", "PASS: a 10 ms skill casts again"]),
        ]
        failures = []
        for name, account, expected in checks:
            time.sleep(1)
            script = ROOT / f"scripts/{name}.gd" if name == "godot_session_probe" else f"tools/{name}.gd"
            result = subprocess.run([args.exe, "--headless", "--path", args.godot, "--log-file", tmp / f"{name}.log",
                                     "-s", script, "--", "--slots", "8", "--port", str(port), "--account", account,
                                     "--password", password], stderr=subprocess.STDOUT, stdout=subprocess.PIPE,
                                    timeout=48, cwd=tmp)
            output = result.stdout.decode("utf8", errors="replace")
            for line in output.splitlines():
                if line.startswith(("PASS:", "FAIL:", "SKIP:", "unhandled", "vitals:", "inventory:", "sent ", "SCRIPT ERROR", "CHAT ", "DIFF:")):
                    print(line[:250].replace(password, "***"))
            if result.returncode or any(x not in output for x in expected) or any(
                    x.startswith(("FAIL:", "SKIP:")) for x in output.splitlines()):
                failures.append(name)
        if failures:
            raise RuntimeError("Eddy failed probes " + ", ".join(failures))
        print("EDDY_SMOKE_PASS")
    except Exception:
        print("Eddy process status", java.poll())
        raise
    finally:
        if java.poll() is None:
            java.terminate()
            java.wait(timeout=20)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--eddy", type=Path, required=True)
    parser.add_argument("--godot", type=Path, required=True)
    parser.add_argument("--exe", default="Godot_v4.7.2-stable_win64_console.exe")
    args = parser.parse_args()
    args.eddy, args.godot = args.eddy.resolve(), args.godot.resolve()
    password, db_password = secrets.token_hex(6), secrets.token_hex(24)
    cid = docker("run", "--rm", "--detach", "--pull=never", "--name", "eddy-probe-" + secrets.token_hex(6),
                 "-p", "127.0.0.1::3306", "--tmpfs", "/var/lib/mysql:rw,size=1g",
                 "-e", "MYSQL_ROOT_PASSWORD", "-e", "MYSQL_ROOT_HOST=%", "mysql:8.0", "--skip-log-bin",
                 env=dict(os.environ, MYSQL_ROOT_PASSWORD=db_password), stdout=subprocess.PIPE).stdout.decode().strip()
    try:
        client = ["exec", "-i", cid, "sh", "-c",
                  'export MYSQL_PWD="$MYSQL_ROOT_PASSWORD"; exec mysql --protocol=SOCKET -uroot --default-character-set=utf8mb4 --binary-mode --local-infile=0 "$@"', "mysql"]
        for _ in range(80):
            if docker("exec", cid, "cat", "/proc/1/comm", stdout=subprocess.PIPE).stdout.strip() == b"mysqld":
                if not subprocess.run(["docker", *client, "-NBe", "SELECT 1"], capture_output=True, timeout=10).returncode:
                    break
            time.sleep(1)
        else:
            raise TimeoutError("MySQL failed to start")
        print("Eddy migrations", migrate(client, args.eddy / "db"))
        docker(*client, "l1jtw", input=fixtures(password))
        db_port = int(docker("port", cid, "3306", stdout=subprocess.PIPE).stdout.split(b":")[-1])
        (ROOT / "bin").mkdir(exist_ok=True)
        with tempfile.TemporaryDirectory(dir=ROOT / "bin", prefix="eddy-probe-") as tmp:
            probe(args, Path(tmp), db_port, db_password, password)
    finally:
        docker("rm", "--force", "--volumes", cid, stdout=subprocess.DEVNULL)


if __name__ == "__main__":
    main()
