#!/usr/bin/env python3
import hashlib
import hmac
import http.client
import json
import logging
import os
from pathlib import Path, PurePosixPath
import re
import shutil
import socket
import socketserver
import subprocess
import sys
import tarfile
import tempfile
import threading
import time
import urllib.request
import uuid
from datetime import datetime, timezone
from http.cookies import CookieError, SimpleCookie
from html.parser import HTMLParser
from http.server import BaseHTTPRequestHandler, HTTPServer
from urllib.parse import urlsplit


HERE = Path(__file__).resolve().parent
STATE = Path('/var/lib/sub2api-manager-versions')
PUBLIC = STATE / 'state.json'
BACKUPS = STATE / 'backups'
ROOT = Path('/opt/sub2api/manager')
COMPOSE = ROOT / 'compose.yml'
PROJECT = 'sub2api-manager'
CONTAINER = PROJECT + '-manager-1'
NETWORK = 'sub2api-apps'
DOCKER = '/usr/bin/docker'
BACKEND = '172.28.90.4'
EDGE = '172.28.90.2'
BRIDGE = '172.28.90.1'
HOST = 'manager.example.invalid'
ORIGIN = 'https://' + HOST
PREFIX = '/versions'
SOCK = '/run/sub2api-manager-versions.sock'
BASE = 'sub2api-manager:0.6.2-3922d3b'
BASE_ID = 'sha256:REPLACE_WITH_VERIFIED_IMAGE_ID'
VERSION = re.compile(r'[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,4}\Z')
SHA = re.compile(r'[a-f0-9]{64}\Z')
COOKIE = re.compile(r'[A-Za-z0-9_-]{43}\Z')
IMAGE_LINE = re.compile(rb'^(    image: )sub2api-manager:[a-zA-Z0-9.\-]+$', re.MULTILINE)
ASSETS = {
    PREFIX + '/': ('index.html', 'text/html; charset=utf-8'),
    PREFIX + '/page.js': ('page.js', 'text/javascript; charset=utf-8'),
    PREFIX + '/page.css': ('page.css', 'text/css; charset=utf-8'),
}
BUSY = {'preparing', 'switching', 'recovering'}
SIZE_LIMIT = 64 * 1024 * 1024
EVENTS = logging.getLogger('manager-versions')


class UpdateError(Exception):
    pass


def require(condition, message):
    if not condition:
        raise UpdateError(message)


def approved():
    data = json.loads((HERE / 'approved.json').read_text())
    require(isinstance(data, dict) and 1 <= len(data) <= 30, '许可目录格式错误')
    for key, item in data.items():
        require(VERSION.fullmatch(key) and SHA.fullmatch(item['sha256']) and
                item['migrations'] in ([1], [1, 2]), '许可目录包含未支持的版本或迁移')
    return data


def atomic(path, contents, mode):
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as f:
        scratch = Path(f.name)
        try:
            os.fchmod(f.fileno(), mode)
            f.write(contents)
            f.flush()
            os.fsync(f.fileno())
            os.replace(scratch, path)
        finally:
            scratch.unlink(missing_ok=True)
    fd = os.open(path.parent, os.O_DIRECTORY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def read_state():
    return json.loads(PUBLIC.read_bytes())


def write_state(state, phase, detail, **extra):
    now = datetime.now(timezone.utc).isoformat(timespec='seconds')
    new_state = dict(state, phase=phase, detail=detail, updated=now, **extra)
    atomic(PUBLIC, json.dumps(new_state, ensure_ascii=False).encode(), 0o644)
    state.update(new_state)
    EVENTS.info('任务 %s %s [%s → %s]', state.get('job', 'initial'), phase,
                state.get('previous', '-'), state.get('target', '-'))


def command(args, *, timeout=20, output=None):
    result = subprocess.run(args, cwd=ROOT, env={'PATH': '/usr/sbin:/usr/bin:/sbin:/bin'},
                            stdin=subprocess.DEVNULL, stdout=output or subprocess.PIPE,
                            stderr=subprocess.PIPE, timeout=timeout, check=False)
    if result.returncode:
        EVENTS.warning('命令失败，程序 %s，退出码 %s', Path(args[0]).name, result.returncode)
        raise UpdateError('容器或数据库命令执行失败')
    return result.stdout


def docker(*args, **kwargs):
    return command((DOCKER, *args), **kwargs)


def compose_args():
    return (DOCKER, 'compose', '-p', PROJECT, '--project-directory', str(ROOT), '-f', str(COMPOSE))


def compose(*args, **kwargs):
    return command((*compose_args(), *args), **kwargs)


def image_id(image):
    return docker('image', 'inspect', '--format', '{{.Id}}', image).decode().strip()


def live():
    container = json.loads(docker('inspect', CONTAINER))[0]
    cfg = container['Config']
    require(container['State']['Running'] and
            cfg['Labels'].get('com.docker.compose.project') == PROJECT and
            cfg['Labels'].get('com.docker.compose.service') == 'manager' and
            cfg['Labels'].get('com.docker.compose.project.config_files') == str(COMPOSE) and
            container['NetworkSettings']['Networks'][NETWORK]['IPAddress'] == BACKEND,
            '现有容器或网络与预期不符')
    return cfg['Image'], container['Image']


def selected(contents):
    matches = list(IMAGE_LINE.finditer(contents))
    require(len(matches) == 1, 'Compose 中无法唯一识别管理台镜像')
    return matches[0].group().split(b': ', 1)[1].decode()


def set_image(was, target):
    contents = COMPOSE.read_bytes()
    require(selected(contents) == was, '管理台 Compose 配置已变化')
    new = IMAGE_LINE.sub(lambda m: m[1] + target.encode(), contents)
    atomic(COMPOSE, new, 0o600)
    try:
        compose('config', '--quiet')
    except Exception:
        atomic(COMPOSE, contents, 0o600)
        raise


def migrate_versions():
    raw = compose('exec', '-T', 'postgres', 'psql', '-X', '-A', '-t', '-v', 'ON_ERROR_STOP=1',
                  '-U', 'manager', '-d', 'manager', '-c',
                  'SELECT version FROM manager_schema_migrations ORDER BY version')
    return [int(line) for line in raw.splitlines()]


def backup(state):
    folder = BACKUPS / state['job']
    folder.mkdir(mode=0o700)
    dump = folder / 'manager.dump'
    with dump.open('xb') as stream:
        compose('exec', '-T', 'postgres', 'pg_dump', '-U', 'manager', '-d', 'manager', '-Fc',
                timeout=90, output=stream)
        stream.flush()
        os.fsync(stream.fileno())
    with dump.open('rb') as stream:
        proc = subprocess.run((*compose_args(), 'exec', '-T', 'postgres', 'pg_restore', '--list'),
                              cwd=ROOT, stdin=stream, capture_output=True, check=True, timeout=30)
    require(b'manager_records' in proc.stdout and b'manager_sessions' in proc.stdout, '备份目录检查失败')
    shutil.copyfile(COMPOSE, folder / 'compose.yml')
    with dump.open('rb') as stream:
        digest = hashlib.file_digest(stream, 'sha256').hexdigest()
    atomic(folder / 'SHA256SUMS', (digest + '  manager.dump\n').encode(), 0o600)


class ReleaseRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        location = urlsplit(newurl)
        require(location.scheme == 'https' and location.netloc == 'release-assets.githubusercontent.com',
                '发布包重定向地址不受信任')
        return super().redirect_request(req, fp, code, msg, headers, newurl)


def download(version, expected, output):
    asset = f'sub2api-manager-{version}-linux-amd64'
    url = f'https://github.com/shiyi-log/sub2api/releases/download/manager-v{version}/{asset}.tar.gz'
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), ReleaseRedirect())
    digest = hashlib.sha256()
    end = time.monotonic() + 75
    remaining = SIZE_LIMIT
    with opener.open(urllib.request.Request(url, headers={'User-Agent': 'sub2api-manager-versions'}), timeout=10) as r, output.open('xb') as f:
        while chunk := r.read(128 * 1024):
            remaining -= len(chunk)
            require(remaining >= 0 and time.monotonic() < end, '发布包超过大小或下载时间限制')
            f.write(chunk)
            digest.update(chunk)
    require(hmac.compare_digest(expected, digest.hexdigest()), '发布包 SHA256 校验失败')
    return asset


def extract(archive, prefix, output):
    seen = set()
    size = 0
    with tarfile.open(archive, 'r|gz') as tar:
        for item in tar:
            parts = PurePosixPath(item.name).parts
            require(parts and parts[0] == prefix and '..' not in parts and not item.name.startswith('/'),
                    '发布包路径不符合格式')
            if item.isdir():
                continue
            require(item.isfile() and item.name not in seen and len(seen) < 3000, '发布包条目格式错误')
            seen.add(item.name)
            size += item.size
            require(0 <= size <= 128 * 1024 * 1024, '解压后超过大小限制')
            path = PurePosixPath(*parts[1:])
            if str(path) != 'manager' and path.parts[:2] != ('dashboard', 'dist'):
                continue
            target = output / path
            target.parent.mkdir(parents=True, exist_ok=True)
            with target.open('xb') as f, tar.extractfile(item) as source:
                shutil.copyfileobj(source, f)
            target.chmod(0o755 if str(path) == 'manager' else 0o644)
    program = output / 'manager'
    index = output / 'dashboard/dist/index.html'
    require(program.is_file() and index.is_file(), '发布包缺少程序或网页')
    dist = index.parent
    for directory in (dist, *(path for path in dist.rglob('*') if path.is_dir())):
        directory.chmod(0o755)
    with program.open('rb') as f:
        elf = f.read(20)
    require(elf[:6] == b'\x7fELF\x02\x01' and elf[18:20] == b'\x3e\x00', '发布包不是 Linux amd64 程序')


def build(version, digest):
    require(image_id(BASE) == BASE_ID, '管理台运行基础镜像已变化')
    with tempfile.TemporaryDirectory(prefix='manager-release-') as directory:
        work = Path(directory)
        archive = work / 'release.tar.gz'
        prefix = download(version, digest, archive)
        context = work / 'context'
        context.mkdir()
        extract(archive, prefix, context)
        (context / 'Dockerfile').write_text(
            f'FROM {BASE}\n'
            f'LABEL org.opencontainers.image.version={version} io.sub2api.release.sha256={digest}\n'
            'COPY manager /usr/local/bin/manager\nCOPY dashboard/dist/ /app/version-dashboard/\n'
            'ENV MANAGER_WEB_DIR=/app/version-dashboard\n'
        )
        name = f'sub2api-manager:online-{version}-{digest[:12]}'
        docker('build', '--network=none', '--pull=false', '--tag', name, str(context), timeout=120)
    return name, image_id(name)


def get_manager(path, cookie=None):
    conn = http.client.HTTPConnection(BACKEND, 8098, timeout=2)
    try:
        headers = {'Cookie': 'manager_session=' + cookie} if cookie else {}
        conn.request('GET', path, headers=headers)
        r = conn.getresponse()
        content_type = r.getheader('Content-Type', '').split(';', 1)[0].strip().lower()
        return r.status, r.read(128 * 1024), content_type
    finally:
        conn.close()


class DashboardAssetParser(HTMLParser):
    def __init__(self):
        super().__init__()
        self.assets = []

    def handle_starttag(self, tag, attrs):
        attributes = dict(attrs)
        if tag == 'script' and attributes.get('src'):
            self.assets.append((attributes['src'], 'javascript'))
        elif tag == 'link' and attributes.get('href'):
            relation = set(attributes.get('rel', '').lower().split())
            if 'stylesheet' in relation:
                self.assets.append((attributes['href'], 'css'))
            elif 'modulepreload' in relation:
                self.assets.append((attributes['href'], 'javascript'))


def check_dashboard_assets():
    status, body, content_type = get_manager('/')
    require(status == 200 and body and content_type == 'text/html', '管理台首页不可用')
    parser = DashboardAssetParser()
    parser.feed(body.decode('utf-8'))
    references = set(parser.assets)
    require(any(kind == 'javascript' for _, kind in references) and
            any(kind == 'css' for _, kind in references), '管理台首页缺少脚本或样式资源')
    for reference, expected_type in references:
        parsed = urlsplit(reference)
        require(not parsed.scheme and not parsed.netloc and parsed.path.startswith('/assets/'),
                '管理台静态资源路径不符合预期')
        status, body, content_type = get_manager(parsed.path)
        accepted_types = ({'application/javascript', 'text/javascript'} if expected_type == 'javascript'
                          else {'text/css'})
        require(status == 200 and body and content_type in accepted_types,
                '管理台静态资源验收失败')


def ready(name, digest, migrations):
    end = time.monotonic() + 45
    while time.monotonic() < end:
        try:
            started = live() == (name, digest)
        except (UpdateError, KeyError, ValueError):
            started = False
        try:
            if started:
                status, body, _ = get_manager('/healthz')
                if (status == 200 and json.loads(body).get('status') == 'ok' and
                        get_manager('/api/v1/auth/session')[0] == 401):
                    check_dashboard_assets()
                    require(migrate_versions() == migrations, '数据库迁移状态与预期不符')
                    return
        except (OSError, http.client.HTTPException, ValueError):
            pass
        time.sleep(1)
    raise UpdateError('新容器未在时限内通过健康检查')


def recreate():
    compose('up', '-d', '--no-deps', '--no-build', '--pull', 'never', 'manager', timeout=60)


def target_schema(state, item, before):
    # 迁移 2 只新增账单归档。旧程序回退后继续保留表和迁移记录。
    require(before == state.get('migrations', [1]) and before in ([1], [1, 2]),
            '管理库迁移与上次验收记录不符')
    expected = item['migrations']
    if before == expected:
        return before
    if before == [1] and expected == [1, 2]:
        require(state['current'] == '0.7.6' and state['target'] == '0.7.7',
                '请先切换到已验证兼容归档表的 0.7.6')
        return expected
    require(before == [1, 2] and expected == [1] and state['target'] == '0.7.6',
            '目标版本尚未验证与账单归档兼容')
    return before


def rollback(state):
    write_state(state, 'recovering', '正在恢复切换前的镜像。')
    try:
        actual = migrate_versions()
        require(actual in (state['migrations'], state.get('before_migrations', state['migrations'])),
                '迁移不兼容，停止自动恢复')
        restore = state['old_image']
        require(image_id(restore) == state['old_id'], '切换前的镜像已变化')
        configured = selected(COMPOSE.read_bytes())
        require(configured in {restore, state['new_image']}, '配置已被其他操作修改')
        if configured != restore:
            set_image(configured, restore)
        recreate()
        ready(restore, state['old_id'], actual)
        write_state(state, 'rolled_back', '切换失败，已恢复切换前的镜像。数据库未从备份覆盖。',
                    current=state['previous'], image=restore, image_id=state['old_id'], migrations=actual)
    except Exception as exc:
        EVENTS.error('自动恢复失败，错误类型 %s', type(exc).__name__)
        write_state(state, 'blocked', '无法确认自动恢复，已阻止继续切换。请在服务器检查日志和备份。')


def deploy(state, item):
    try:
        require(live() == (state['image'], state['image_id']) and
                selected(COMPOSE.read_bytes()) == state['image'], '当前运行镜像与版本记录不一致')
        before = migrate_versions()
        expected = target_schema(state, item, before)
        if state['target'] == '0.6.2':
            require(image_id(BASE) == BASE_ID, '已核验的原镜像不可用')
            # 恢复初始运行版本时复用逐文件核验过的原镜像，不依赖 GitHub 在线。
            name, digest = BASE, BASE_ID
        else:
            name, digest = build(state['target'], item['sha256'])
        require(live() == (state['image'], state['image_id']), '准备期间有其他部署修改了容器')
        backup(state)
        require(live() == (state['image'], state['image_id']) and
                selected(COMPOSE.read_bytes()) == state['image'] and
                image_id(state['image']) == state['image_id'] and image_id(name) == digest and
                migrate_versions() == before, '备份期间部署、镜像或数据库已变化')
        write_state(state, 'switching', '管理库备份通过检查，正在重建管理台容器。',
                    old_image=state['image'], old_id=state['image_id'], new_image=name, new_id=digest,
                    before_migrations=before, migrations=expected)
        set_image(state['old_image'], name)
        recreate()
        ready(name, digest, expected)
        write_state(state, 'succeeded', '切换完成，运行镜像和健康检查均通过。',
                    current=state['target'], image=name, image_id=digest)
    except Exception as exc:
        EVENTS.warning('切换失败，错误类型 %s', type(exc).__name__)
        if state['phase'] == 'switching':
            rollback(state)
        else:
            detail = str(exc) if isinstance(exc, UpdateError) else '准备发布包或备份失败'
            write_state(state, 'failed', detail + '。未切换运行镜像。')


def strict_request(payload):
    data = json.loads(payload)
    require(isinstance(data, dict) and set(data) == {'target', 'current'} and
            all(isinstance(v, str) and VERSION.fullmatch(v) for v in data.values()), '版本请求格式错误')
    return data


class WorkerHandler(socketserver.StreamRequestHandler):
    def handle(self):
        self.request.settimeout(5)
        answer = {'status': 400, 'message': '版本请求格式错误。'}
        try:
            data = strict_request(self.rfile.readline(256))
            state = read_state()
            if state['phase'] in BUSY or state['phase'] == 'blocked':
                answer = {'status': 409, 'message': '已有切换任务，或服务正在等待运维处理。'}
            elif data['current'] != state['current'] or data['target'] == state['current']:
                answer = {'status': 409, 'message': '当前版本已经变化，请刷新后重试。'}
            else:
                catalog = approved()
                target = data['target']
                if target not in catalog:
                    answer = {'status': 400, 'message': '该版本未通过本实例的兼容性核验。'}
                else:
                    target_schema(dict(state, target=target), catalog[target], state.get('migrations', [1]))
                    write_state(state, 'preparing', '准备核验版本和备份管理库。',
                                job=uuid.uuid4().hex, previous=state['current'], target=target)
                    # 先持久化任务，再返回结果。请求断开也会继续完成或回退。
                    threading.Thread(target=deploy, args=(state, catalog[target]), daemon=True).start()
                    answer = {'status': 202, 'job': state['job']}
        except (ValueError, UpdateError, OSError) as exc:
            EVENTS.warning('拒绝本地任务，错误类型 %s', type(exc).__name__)
        self.wfile.write(json.dumps(answer, ensure_ascii=False).encode() + b'\n')


def worker():
    require(os.environ.get('LISTEN_PID') == str(os.getpid()) and os.environ.get('LISTEN_FDS') == '1',
            '需要由 systemd Unix 套接字启动')
    state = read_state()
    if state['phase'] in {'switching', 'recovering'}:
        rollback(state)
    elif state['phase'] == 'preparing':
        write_state(state, 'failed', '上次备份或制品准备被中断，未切换运行镜像。')
    with socketserver.UnixStreamServer(SOCK, WorkerHandler, bind_and_activate=False) as server:
        server.socket.close()
        server.socket = socket.socket(fileno=3)
        server.serve_forever()


def ask_worker(data):
    with socket.socket(socket.AF_UNIX) as s:
        s.settimeout(5)
        s.connect(SOCK)
        s.sendall(json.dumps(data).encode() + b'\n')
        with s.makefile('rb') as f:
            return json.loads(f.readline(1024))


def public_info(state):
    catalog = approved()
    info = {k: state[k] for k in ('current', 'phase', 'detail', 'updated', 'job', 'previous', 'target') if k in state}
    info['versions'] = []
    for version in sorted(catalog, key=lambda v: tuple(map(int, v.split('.'))), reverse=True):
        if version != state['current']:
            try:
                target_schema(dict(state, target=version), catalog[version], state.get('migrations', [1]))
            except UpdateError:
                continue
        info['versions'].append({'version': version, 'sha256': catalog[version]['sha256']})
    return info


class VersionHandler(BaseHTTPRequestHandler):
    def setup(self):
        self.request.settimeout(5)
        super().setup()

    def log_message(self, *_args):
        # 请求 URL、Cookie 和正文均不进入版本页日志。
        pass

    def send(self, code, data=b'', content_type='application/json; charset=utf-8', location=None):
        self.send_response(code)
        self.send_header('Content-Type', content_type)
        self.send_header('Content-Length', str(len(data)))
        self.send_header('Cache-Control', 'no-store')
        self.send_header('X-Content-Type-Options', 'nosniff')
        self.send_header('X-Frame-Options', 'DENY')
        self.send_header('Referrer-Policy', 'no-referrer')
        self.send_header('Content-Security-Policy', "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
        if location:
            self.send_header('Location', location)
        self.end_headers()
        if self.command != 'HEAD':
            self.wfile.write(data)

    def answer(self, code, data):
        self.send(code, json.dumps(data, ensure_ascii=False).encode())

    def authenticate(self, write):
        cookie = SimpleCookie()
        try:
            cookie.load(self.headers.get('Cookie', ''))
            value = cookie['manager_session'].value
            require(COOKIE.fullmatch(value), '登录凭证格式错误')
        except (CookieError, KeyError, UpdateError):
            self.answer(401, {'message': '请先登录 Sub2API 管理台。'})
            return False
        try:
            status, body, _ = get_manager('/api/v1/auth/session', value)
            if status == 401:
                self.answer(401, {'message': '登录已过期，请重新登录管理台。'})
                return False
            require(status == 200, '登录校验暂时不可用')
            csrf = json.loads(body)['csrf_token']
            require(isinstance(csrf, str) and COOKIE.fullmatch(csrf), '登录校验返回格式错误')
        except (OSError, http.client.HTTPException, ValueError, KeyError, UpdateError):
            self.answer(503, {'message': '管理台登录校验暂时不可用，请稍后重试。'})
            return False
        if write:
            provided = self.headers.get('X-CSRF-Token', '')
            if not COOKIE.fullmatch(provided) or not hmac.compare_digest(csrf, provided):
                self.answer(403, {'message': '登录校验失败，请刷新页面。'})
                return False
        return True

    def valid_edge(self):
        if self.client_address[0] != EDGE or self.headers.get_all('Host') != [HOST]:
            self.send(403)
            return False
        return True

    def do_HEAD(self):
        self.do_GET()

    def do_GET(self):
        if not self.valid_edge():
            return
        if self.path == PREFIX:
            self.send(308, location=PREFIX + '/')
        elif self.path in ASSETS:
            name, content_type = ASSETS[self.path]
            self.send(200, (HERE / name).read_bytes(), content_type)
        elif self.path == PREFIX + '/api' and self.authenticate(False):
            try:
                self.answer(200, public_info(read_state()))
            except (ValueError, OSError, UpdateError, KeyError):
                self.answer(503, {'message': '暂时无法读取版本状态。'})
        elif self.path != PREFIX + '/api':
            self.send(404)

    def do_POST(self):
        if not self.valid_edge():
            return
        if self.path != PREFIX + '/api':
            self.send(404)
            return
        if self.headers.get('Origin') != ORIGIN:
            self.answer(403, {'message': '请从版本管理页面操作。'})
            return
        length = self.headers.get('Content-Length', '')
        if (self.headers.get('Content-Type') != 'application/json' or
                self.headers.get('Transfer-Encoding') or
                self.headers.get_all('Content-Length') != [length] or
                not re.fullmatch(r'[0-9]{1,3}', length) or not 1 <= int(length) <= 200):
            self.answer(400, {'message': '版本请求格式错误。'})
            return
        if not self.authenticate(True):
            return
        try:
            data = strict_request(self.rfile.read(int(length)))
        except (UpdateError, ValueError):
            self.answer(400, {'message': '版本请求格式错误。'})
            return
        try:
            response = ask_worker(data)
            self.answer(response.pop('status'), response)
        except (OSError, ValueError, KeyError):
            self.answer(503, {'message': '未收到任务确认，请先刷新版本状态再重试。'})


class WebServer(HTTPServer):
    request_queue_size = 32


def initialize():
    require(not HOST.endswith('.invalid') and BASE_ID.startswith('sha256:') and SHA.fullmatch(BASE_ID[7:]),
            '请先配置域名和已核验的初始镜像摘要')
    require(not PUBLIC.exists() and selected(COMPOSE.read_bytes()) == BASE and
            live() == (BASE, BASE_ID) and migrate_versions() == [1], '初始运行版本与预期不符')
    BACKUPS.mkdir(mode=0o700, exist_ok=True)
    approved()
    write_state({}, 'idle', '当前运行已核验的管理台版本。', current='0.6.2', image=BASE, image_id=BASE_ID)


def main():
    logging.basicConfig(level=logging.INFO, format='%(levelname)s %(message)s')
    if sys.argv[1:] == ['worker']:
        worker()
    elif sys.argv[1:] == ['web']:
        with WebServer((BRIDGE, 9198), VersionHandler) as server:
            server.serve_forever()
    elif sys.argv[1:] == ['initialize']:
        initialize()
    else:
        raise SystemExit('用法：versions.py web|worker|initialize')


if __name__ == '__main__':
    main()
