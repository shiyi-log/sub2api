import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import versions as v


class BillingUpgradeTests(unittest.TestCase):
    def test_only_allow_verified_transitions(self):
        state = dict(current='0.7.6', target='0.7.7', migrations=[1])
        self.assertEqual(v.target_schema(state, {'migrations': [1, 2]}, [1]), [1, 2])
        for altered in [dict(state, current='0.6.1'), dict(state, target='0.8.0')]:
            with self.assertRaises(v.UpdateError):
                v.target_schema(altered, {'migrations': [1, 2]}, [1])
        state.update(current='0.7.7', target='0.7.6', migrations=[1, 2])
        self.assertEqual(v.target_schema(state, {'migrations': [1]}, [1, 2]), [1, 2])
        with self.assertRaises(v.UpdateError):
            v.target_schema(dict(state, target='0.6.2'), {'migrations': [1]}, [1, 2])
        with self.assertRaises(v.UpdateError):
            v.target_schema(state, {'migrations': [1]}, [1, 2, 3])

    def test_rollback_before_and_after_archiving_migration(self):
        for actual, expected in (([1], 'rolled_back'), ([1, 2], 'rolled_back'), ([1, 2, 3], 'blocked')):
            with self.subTest(actual=actual), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                config = root / 'compose.yml'
                config.write_bytes(b'    image: sub2api-manager:new\n')
                state = dict(current='0.7.6', previous='0.7.6', target='0.7.7',
                             before_migrations=[1], migrations=[1, 2], old_id='old-id',
                             old_image='sub2api-manager:old', new_image='sub2api-manager:new')
                with (patch.object(v, 'COMPOSE', config), patch.object(v, 'PUBLIC', root / 'state.json'),
                      patch.object(v, 'migrate_versions', return_value=actual),
                      patch.object(v, 'image_id', return_value='old-id'),
                      patch.object(v, 'compose') as compose, patch.object(v, 'ready') as ready):
                    v.rollback(state)
                    result = v.read_state()
                    self.assertEqual(result['phase'], expected)
                    if expected == 'blocked':
                        compose.assert_not_called()
                    else:
                        self.assertEqual(result['migrations'], actual)
                        ready.assert_called_once_with(state['old_image'], 'old-id', actual)
