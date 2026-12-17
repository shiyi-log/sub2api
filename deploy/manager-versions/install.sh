#!/usr/bin/env bash
set -euo pipefail
umask 077

source_dir="$(cd -- "$(dirname -- "$0")" && pwd)"
program=/usr/local/lib/sub2api-manager-versions
state=/var/lib/sub2api-manager-versions
edge=/opt/sub2api/edge
caddy=/opt/edge/Caddyfile
[[ $(id -u) == 0 && $(uname -m) == x86_64 ]]
unset COMPOSE_PROJECT_NAME COMPOSE_FILE
[[ ! -e "$state/state.json" && -f "$edge/sites.caddy" ]]
if grep -Eq '[.]example[.]invalid|REPLACE_WITH_VERIFIED_IMAGE[_]ID' "$source_dir/versions.py" "$source_dir/install.sh"; then
  printf '请先按 README.md 配置管理台域名、网桥、入口和基础镜像。\n' >&2
  exit 1
fi
exec 9>"$edge/update.lock"
flock -n 9
temporary="$(mktemp -d /var/tmp/sub2api-versions-install.XXXXXXXX)"
changed=0
completed=0
initialized=0
firewall_added=0
bridge="br-$(docker network inspect sub2api-apps --format '{{.Id}}' | cut -c1-12)"
[[ $(ip -o -4 addr show dev "$bridge") == *" 172.28.90.1/28 "* ]]
access=(in on "$bridge" from 172.28.90.2 to 172.28.90.1 port 9198 proto tcp)
clean_up() {
  if [[ $completed == 0 && $changed == 1 ]]; then
    cat "$temporary/Caddyfile.original" > "$caddy"
    cat "$temporary/sites.original" > "$edge/sites.caddy"
    docker exec edge-caddy-1 caddy reload --config /etc/caddy/Caddyfile --adapter caddyfile || true
  fi
  if [[ $completed == 0 ]]; then
    systemctl disable --now sub2api-manager-versions-web.service sub2api-manager-versions.service sub2api-manager-versions.socket >/dev/null 2>&1 || true
    if [[ $firewall_added == 1 ]]; then
      ufw --force delete allow "${access[@]}" >/dev/null || true
    fi
    if [[ $initialized == 1 && -e "$state/state.json" ]]; then
      mv -- "$state/state.json" "$temporary/state.failed.json"
    fi
    printf '安装未完成，已撤回入口变更。临时诊断目录 %s\n' "$temporary" >&2
  else
    printf '版本管理已安装。Caddy 变更前副本 %s\n' "$temporary"
  fi
}
trap clean_up EXIT
cp --preserve=mode,ownership "$caddy" "$temporary/Caddyfile.original"
cp --preserve=mode,ownership "$edge/sites.caddy" "$temporary/sites.original"
python3 - "$temporary" <<'PY'
import sys
from pathlib import Path
folder = Path(sys.argv[1])
before = '	reverse_proxy manager:8098 {\n		header_up X-Real-IP {remote_host}\n	}\n'
after = '''	@managerVersions path /versions /versions/*
	handle @managerVersions {
		reverse_proxy 172.28.90.1:9198 {
			transport http {
				response_header_timeout 12s
			}
		}
	}
	handle {
		reverse_proxy manager:8098 {
			header_up X-Real-IP {remote_host}
		}
	}
'''
for name in ('Caddyfile', 'sites'):
    original = (folder / (name + '.original')).read_text()
    marker = 'manager.example.invalid {\n'
    if original.count(marker) != 1 or original.count(before) != 1 or before not in original.split(marker, 1)[1].split('\n}', 1)[0]:
        raise SystemExit('现有 admin 入口与预期不同，未修改。')
    (folder / (name + '.new')).write_text(original.replace(before, after))
PY

if ! getent passwd sub2api-versions >/dev/null; then
  useradd --system --user-group --no-create-home --shell /usr/sbin/nologin sub2api-versions
fi
install -d -m 0755 "$program" "$state"
install -m 0644 "$source_dir"/{approved.json,index.html,page.css,page.js,versions.py} "$program/"
install -m 0644 "$source_dir"/sub2api-manager-versions{,-web}.service "$source_dir"/sub2api-manager-versions.socket /etc/systemd/system/
systemd-analyze verify /etc/systemd/system/sub2api-manager-versions{,-web}.service /etc/systemd/system/sub2api-manager-versions.socket
python3 -B "$program/versions.py" initialize
initialized=1
systemctl daemon-reload
systemctl enable --now sub2api-manager-versions.socket sub2api-manager-versions.service sub2api-manager-versions-web.service
systemctl is-active --quiet sub2api-manager-versions-web.service sub2api-manager-versions.service
if ! ufw show added | grep -Fq "comment 'sub2api version web Caddy only'"; then
  result="$(LC_ALL=C ufw allow "${access[@]}" comment 'sub2api version web Caddy only')"
  if [[ "$result" == *"Rule added"* ]]; then firewall_added=1; fi
fi
for _ in {1..10}; do
  if docker exec edge-caddy-1 wget -T 1 -q -O /dev/null --header='Host: manager.example.invalid' http://172.28.90.1:9198/versions/; then
    break
  fi
  sleep 1
done
docker exec edge-caddy-1 wget -T 2 -q -O /dev/null --header='Host: manager.example.invalid' http://172.28.90.1:9198/versions/

# Caddyfile 是文件绑定挂载，保留现有 inode 以免容器仍看到旧文件。
cmp -s "$caddy" "$temporary/Caddyfile.original"
cmp -s "$edge/sites.caddy" "$temporary/sites.original"
docker exec -i edge-caddy-1 caddy validate --config - --adapter caddyfile < "$temporary/Caddyfile.new"
changed=1
cat "$temporary/Caddyfile.new" > "$caddy"
cat "$temporary/sites.new" > "$edge/sites.caddy"
docker exec edge-caddy-1 caddy reload --config /etc/caddy/Caddyfile --adapter caddyfile
for url in https://manager.example.invalid/versions/ https://manager.example.invalid/healthz https://gateway.example.invalid/health; do
  curl --fail --silent --show-error --max-time 10 -o /dev/null "$url"
done
completed=1
