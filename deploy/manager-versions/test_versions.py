import io
import os
import tarfile
import tempfile
import unittest
from pathlib import Path
from hashlib import file_digest
from unittest.mock import patch

import caddy_config
import versions as v


class PipelineTests(unittest.TestCase):
    def setUp(self):
        self.initial = dict(current='0.6.2', target='0.6.1', previous='0.6.2',
                            phase='preparing', image=v.BASE, image_id=v.BASE_ID, job='test')
        self.candidate = ('sub2api-manager:online-0.6.1-9819d4e5dc07', 'sha256:' + 'b' * 64)
        self.item = {'sha256': 'a' * 64, 'migrations': [1]}

    def test_switch(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            compose = root / 'compose.yml'
            data = b'name: sub2api-manager\nservices:\n  manager:\n    image: ' + v.BASE.encode() + b'\n  redis:\n    image: redis:8\n'
            compose.write_bytes(data)
            with (patch.object(v, 'PUBLIC', root / 'state.json'),
                  patch.object(v, 'COMPOSE', compose),
                  patch.object(v, 'compose'),
                  patch.object(v, 'live', return_value=(v.BASE, v.BASE_ID)),
                  patch.object(v, 'migrate_versions', return_value=[1]),
                  patch.object(v, 'image_id', side_effect={v.BASE: v.BASE_ID, self.candidate[0]: self.candidate[1]}.__getitem__),
                  patch.object(v, 'build', return_value=self.candidate),
                  patch.object(v, 'backup') as backup,
                  patch.object(v, 'ready') as ready):
                v.deploy(self.initial, self.item)
                self.assertEqual(v.read_state()['phase'], 'succeeded')
                self.assertEqual(v.read_state()['current'], '0.6.1')
                self.assertEqual(compose.read_bytes(), data.replace(v.BASE.encode(), self.candidate[0].encode()))
                backup.assert_called_once()
                ready.assert_called_once_with(*self.candidate, [1])

    def test_failed_readiness_recreates_exact_previous_image(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            compose = root / 'compose.yml'
            original = b'    image: ' + v.BASE.encode() + b'\n'
            compose.write_bytes(original)
            with (patch.object(v, 'PUBLIC', root / 'state.json'),
                  patch.object(v, 'COMPOSE', compose),
                  patch.object(v, 'compose'),
                  patch.object(v, 'live', return_value=(v.BASE, v.BASE_ID)),
                  patch.object(v, 'migrate_versions', return_value=[1]),
                  patch.object(v, 'image_id', side_effect={v.BASE: v.BASE_ID, self.candidate[0]: self.candidate[1]}.__getitem__),
                  patch.object(v, 'build', return_value=self.candidate),
                  patch.object(v, 'backup'),
                  patch.object(v, 'recreate') as recreate,
                  patch.object(v, 'ready', side_effect=[v.UpdateError('健康检查失败'), None])):
                v.deploy(self.initial, self.item)
                self.assertEqual(v.read_state()['phase'], 'rolled_back')
                self.assertEqual(v.read_state()['current'], '0.6.2')
                self.assertEqual(compose.read_bytes(), original)
                self.assertEqual(recreate.call_count, 2)

    def test_new_schema_blocks_switch_before_backup(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            compose = root / 'compose.yml'
            compose.write_bytes(b'    image: ' + v.BASE.encode() + b'\n')
            with (patch.object(v, 'PUBLIC', root / 'state.json'),
                  patch.object(v, 'COMPOSE', compose),
                  patch.object(v, 'live', return_value=(v.BASE, v.BASE_ID)),
                  patch.object(v, 'migrate_versions', return_value=[1, 2]),
                  patch.object(v, 'build') as build,
                  patch.object(v, 'backup') as backup,
                  patch.object(v, 'compose') as change):
                v.deploy(self.initial, self.item)
                self.assertEqual(v.read_state()['phase'], 'failed')
                build.assert_not_called()
                backup.assert_not_called()
                change.assert_not_called()

    def test_request_is_only_two_version_numbers(self):
        self.assertEqual(v.strict_request(b'{"target":"0.6.1","current":"0.6.2"}')['target'], '0.6.1')
        for payload in (b'{"target":"actual", "current":"0.6.2"}', b'{"target":"0.6.1","current":"0.6.2","image":"other"}',
                        b'{}', b'[]', b'{"target":"0.6.1", "current":1}'):
            with self.subTest(payload=payload), self.assertRaises(v.UpdateError):
                v.strict_request(payload)


class ArchiveTests(unittest.TestCase):
    def test_extracted_dashboard_directories_are_traversable_under_restricted_umask(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            archive = root / 'bundle.tar.gz'
            entries = {
                'release/manager': b'\x7fELF\x02\x01' + b'\x00' * 12 + b'\x3e\x00',
                'release/dashboard/dist/index.html': b'<script src="/assets/index.js"></script>',
                'release/dashboard/dist/assets/index.js': b'console.log("ok")',
                'release/dashboard/dist/assets/nested/theme.css': b'.ok { color: green; }',
            }
            with tarfile.open(archive, 'w:gz') as tar:
                for name, contents in entries.items():
                    info = tarfile.TarInfo(name)
                    info.size = len(contents)
                    info.mode = 0o600
                    tar.addfile(info, io.BytesIO(contents))

            previous_umask = os.umask(0o077)
            try:
                v.extract(archive, 'release', root / 'out')
            finally:
                os.umask(previous_umask)

            dist = root / 'out/dashboard/dist'
            directories = [dist, *(path for path in dist.rglob('*') if path.is_dir())]
            self.assertTrue(directories)
            for path in directories:
                with self.subTest(path=path.relative_to(dist)):
                    self.assertEqual(path.stat().st_mode & 0o777, 0o755)
            self.assertEqual((dist / 'index.html').stat().st_mode & 0o777, 0o644)
            self.assertEqual((root / 'out/manager').stat().st_mode & 0o777, 0o755)

    def test_archives_with_external_paths_or_links_are_denied(self):
        for name, kind in (('release/../unexpected', tarfile.REGTYPE),
                           ('/release/manager', tarfile.REGTYPE),
                           ('release/manager', tarfile.SYMTYPE)):
            with self.subTest(name=name, kind=kind), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                archive = root / 'bundle.tar.gz'
                with tarfile.open(archive, 'w:gz') as tar:
                    info = tarfile.TarInfo(name)
                    info.type = kind
                    tar.addfile(info, io.BytesIO())
                with self.assertRaises(v.UpdateError):
                    v.extract(archive, 'release', root / 'out')

    def test_published_production_bundle(self):
        path = os.getenv('MANAGER_TEST_BUNDLE')
        if not path:
            self.skipTest('设置 MANAGER_TEST_BUNDLE 可核验本地 0.6.2 发布包')
        initial = Path(path)
        with tempfile.TemporaryDirectory() as directory:
            with initial.open('rb') as stream:
                self.assertEqual(file_digest(stream, 'sha256').hexdigest(), v.approved()['0.6.2']['sha256'])
            root = Path(directory)
            v.extract(initial, 'sub2api-manager-0.6.2-linux-amd64', root)
            self.assertTrue((root / 'manager').is_file())
            self.assertTrue((root / 'dashboard/dist/index.html').is_file())



class StateTests(unittest.TestCase):
    def test_template_cannot_initialize_uncustomized(self):
        with patch.object(v, 'HOST', 'manager.example.invalid'), patch.object(v, 'live') as live:
            with self.assertRaises(v.UpdateError):
                v.initialize()
            live.assert_not_called()

    def test_status_does_not_include_internal_image_information(self):
        info = v.public_info(dict(current='0.6.2', phase='idle', image_id='local', image='local'))
        self.assertEqual(set(info), {'current', 'phase', 'versions'})
        self.assertEqual([i['version'] for i in info['versions']][:2], ['0.6.2', '0.6.1'])

    def test_image_drift_during_backup_prevents_recreation(self):
        state = dict(current='0.6.1', target='0.6.2', previous='0.6.1', image='sub2api-manager:old',
                     image_id='old-id', phase='preparing', job='test')
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            config = root / 'compose.yml'
            config.write_bytes(b'    image: sub2api-manager:old\n')
            with (patch.object(v, 'PUBLIC', root / 'state.json'),
                  patch.object(v, 'COMPOSE', config),
                  patch.object(v, 'live', return_value=(state['image'], 'old-id')),
                  patch.object(v, 'image_id', side_effect=[v.BASE_ID, 'different-id']),
                  patch.object(v, 'migrate_versions', return_value=[1]),
                  patch.object(v, 'backup') as backup,
                  patch.object(v, 'recreate') as recreate):
                v.deploy(state, v.approved()['0.6.2'])
                self.assertEqual(v.read_state()['phase'], 'failed')
                backup.assert_called_once()
                recreate.assert_not_called()
                self.assertEqual(v.selected(config.read_bytes()), 'sub2api-manager:old')

    def test_readiness_checks_dashboard_scripts_and_stylesheets(self):
        candidate = 'sub2api-manager:test-assets'
        digest = 'sha256:' + 'a' * 64
        page = (b'<html><head><script type="module" src="/assets/main.js"></script>'
                b'<link rel="modulepreload" href="/assets/chunk.js">'
                b'<link rel="stylesheet" href="/assets/main.css"></head></html>')
        responses = {
            '/': (200, page, 'text/html'),
            '/assets/main.js': (200, b'javascript', 'text/javascript'),
            '/assets/chunk.js': (200, b'javascript', 'application/javascript'),
            '/assets/main.css': (200, b'css', 'text/css'),
            '/healthz': (200, b'{"status":"ok"}', 'application/json'),
            '/api/v1/auth/session': (401, b'{"error":"unauthenticated"}', 'application/json'),
        }
        with (patch.object(v, 'live', return_value=(candidate, digest)),
              patch.object(v, 'get_manager', side_effect=lambda path: responses[path]),
              patch.object(v, 'migrate_versions', return_value=[1])):
            v.ready(candidate, digest, [1])

    def test_readiness_rejects_dashboard_asset_403(self):
        candidate = 'sub2api-manager:test-assets'
        digest = 'sha256:' + 'a' * 64
        page = b'<script src="/assets/main.js"></script><link rel="stylesheet" href="/assets/main.css">'
        responses = {
            '/': (200, page, 'text/html'),
            '/assets/main.js': (403, b'Forbidden', 'text/plain'),
            '/assets/main.css': (200, b'css', 'text/css'),
            '/healthz': (200, b'{"status":"ok"}', 'application/json'),
            '/api/v1/auth/session': (401, b'{"error":"unauthenticated"}', 'application/json'),
        }
        with (patch.object(v, 'live', return_value=(candidate, digest)),
              patch.object(v, 'get_manager', side_effect=lambda path: responses[path]),
              patch.object(v, 'migrate_versions', return_value=[1])):
            with self.assertRaisesRegex(v.UpdateError, '静态资源验收失败'):
                v.ready(candidate, digest, [1])

    def test_dashboard_asset_must_be_nonempty_and_have_expected_content_type(self):
        page = b'<script src="/assets/main.js"></script><link rel="stylesheet" href="/assets/main.css">'
        for path, response in (
            ('/assets/main.js', (200, b'', 'text/javascript')),
            ('/assets/main.js', (200, b'js', 'text/html')),
            ('/assets/main.css', (200, b'css', 'text/javascript')),
        ):
            responses = {
                '/': (200, page, 'text/html'),
                '/assets/main.js': (200, b'js', 'application/javascript'),
                '/assets/main.css': (200, b'css', 'text/css'),
            }
            responses[path] = response
            with self.subTest(response=response), patch.object(
                    v, 'get_manager', side_effect=lambda path: responses[path]):
                with self.assertRaises(v.UpdateError):
                    v.check_dashboard_assets()


class CaddyTests(unittest.TestCase):
    def test_final_proxy_in_correct_site(self):
        other = 'other.example.org {\n' + caddy_config.before + '}\n'
        manager = 'manager.example.org {\n\tencode gzip\n' + caddy_config.before + '}\n'
        result = caddy_config.configure(other + manager + other, 'manager.example.org', '192.0.2.1')
        self.assertTrue(result.startswith(other + 'manager.example.org {\n\tencode gzip\n'))
        self.assertTrue(result.endswith('}\n' + other))
        self.assertEqual(result.count('reverse_proxy 192.0.2.1:9198'), 1)

    def test_rejects_other_site_or_ambiguous_matches(self):
        other = 'other.example.org {\n' + caddy_config.before + '}\n'
        marker = 'manager.example.org {\n'
        for example in (other, marker + '}\n' + other, 'alias.' + marker + caddy_config.before + '}\n',
                        (marker + caddy_config.before + '}\n') * 2, marker + caddy_config.before * 2 + '}\n'):
            with self.subTest(example=example), self.assertRaises(ValueError):
                caddy_config.configure(example, 'manager.example.org')


if __name__ == '__main__':
    unittest.main()
