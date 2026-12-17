#!/usr/bin/env bash
# 在无公网出口的独立 Compose 项目中测试数据库备份、切换和镜像恢复。
set -euo pipefail
umask 077
[[ $(id -u) == 0 ]]
root=/opt/sub2api/manager
script_dir="$(cd -- "$(dirname -- "$0")" && pwd)"
unset COMPOSE_PROJECT_NAME COMPOSE_FILE
project="sub2api-manager-version-smoke-$(date +%s)-$$"
work="$(mktemp -d /var/tmp/sub2api-version-smoke.XXXXXXXX)"
net="$project"
db_image="$(docker inspect sub2api-manager-postgres-1 --format '{{.Config.Image}}')"
compose=(docker compose -p "$project" --project-directory "$work" -f "$work/compose.yml")
network_created=0
clean_up() {
  "${compose[@]}" down --volumes >/dev/null 2>&1 || true
  if [[ $network_created == 1 ]]; then docker network rm "$net" >/dev/null 2>&1 || true; fi
  unlink "$work/.env" 2>/dev/null || true
  printf '隔离验证目录 %s。此目录包含管理库备份，仅 root 可读。\n' "$work"
}
trap clean_up EXIT
test -z "$(ip -4 route show exact 172.28.91.0/28)"
docker network create --internal --subnet 172.28.91.0/28 "$net" >/dev/null
network_created=1
[[ $(docker network inspect "$net" --format '{{.Internal}}') == true ]]
cat > "$work/compose.yml" <<EOF
name: $project
services:
  manager:
    image: sub2api-manager:0.6.2-3922d3b
    pull_policy: never
    read_only: true
    environment:
      MANAGER_DATABASE_URL: postgres://manager@postgres:5432/manager?sslmode=disable
      MANAGER_ENCRYPTION_KEY: \${MANAGER_ENCRYPTION_KEY:?}
    networks:
      isolation:
        ipv4_address: 172.28.91.4
  postgres:
    image: $db_image
    pull_policy: never
    tmpfs:
    - /var/lib/postgresql
    environment:
      POSTGRES_DB: manager
      POSTGRES_USER: manager
      POSTGRES_HOST_AUTH_METHOD: trust
    networks:
      isolation: {}
networks:
  isolation:
    name: $net
    external: true
EOF
grep '^MANAGER_ENCRYPTION_KEY=' "$root/.env" > "$work/.env"
docker compose --project-directory "$root" -f "$root/compose.yml" exec -T postgres pg_dump -U manager -d manager -Fc </dev/null > "$work/initial.dump"
"${compose[@]}" up -d --no-deps --no-build --pull never postgres >/dev/null
for _ in {1..30}; do
  if "${compose[@]}" exec -T postgres pg_isready -h 127.0.0.1 -U manager -d manager </dev/null >/dev/null; then break; fi
  sleep 1
done
"${compose[@]}" exec -T postgres pg_restore --exit-on-error -U manager -d manager < "$work/initial.dump"
"${compose[@]}" up -d --no-deps --no-build --pull never manager >/dev/null
python3 -B - "$script_dir" "$work" "$project" <<'PY'
import pathlib, sys, uuid
from unittest.mock import patch

sys.path.insert(0, sys.argv[1])
import versions as v

work = pathlib.Path(sys.argv[2])
v.PROJECT, v.NETWORK = sys.argv[3], sys.argv[3]
v.CONTAINER = v.PROJECT + '-manager-1'
v.ROOT = work
v.COMPOSE = work / 'compose.yml'
v.PUBLIC = work / 'state.json'
v.BACKUPS = work / 'backups'
v.BACKEND = '172.28.91.4'

candidate = 'sub2api-manager:online-0.6.1-9819d4e5dc07'
v.ready(v.BASE, v.BASE_ID, [1])
v.initialize()
versions = v.approved()
assert v.image_id(candidate) != v.BASE_ID
original = v.COMPOSE.read_bytes()


def bindings():
    return v.compose('exec', '-T', 'postgres', 'psql', '-XAt', '-U', 'manager', '-d', 'manager',
                     '-c', "SELECT md5(string_agg(id || ':' || version::text,',' ORDER BY id)) "
                           "FROM manager_records WHERE kind='binding'")


def request(target, expectation):
    state = v.read_state()
    state.update(phase='preparing', job=uuid.uuid4().hex, previous=state['current'], target=target)
    with patch.object(v, 'build', return_value=(candidate, v.image_id(candidate))):
        v.deploy(state, versions[target])
    result = v.read_state()
    assert result['phase'] == expectation, result['detail']
    print(state['previous'], '→', target, result['phase'], result['current'], flush=True)


before = bindings()
request('0.6.1', 'succeeded')
assert v.live() == (candidate, v.image_id(candidate))
assert bindings() == before
request('0.6.2', 'succeeded')
assert v.live() == (v.BASE, v.BASE_ID) and v.COMPOSE.read_bytes() == original
assert bindings() == before

actual_ready = v.ready


def fail_candidate(name, image, schema):
    actual_ready(name, image, schema)
    if name == candidate:
        raise v.UpdateError('隔离测试模拟候选验收失败')


with patch.object(v, 'ready', side_effect=fail_candidate):
    request('0.6.1', 'rolled_back')
assert v.live() == (v.BASE, v.BASE_ID) and v.COMPOSE.read_bytes() == original
assert bindings() == before
assert len(list(v.BACKUPS.glob('*/manager.dump'))) == 3
print('三个切换备份存在，绑定记录与初始数据库一致。', flush=True)
PY
