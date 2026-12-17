import re
import sys
from pathlib import Path

from versions import HOST, BRIDGE


before = '	reverse_proxy manager:8098 {\n		header_up X-Real-IP {remote_host}\n	}\n'
after = '''	@managerVersions path /versions /versions/*
	handle @managerVersions {
		reverse_proxy @BRIDGE@:9198 {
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


def configure(original, host=HOST, bridge=BRIDGE):
    # 仅替换精确匹配的站点中的独立代理，保留相邻站点的原始内容。
    marker = re.compile(r'^' + re.escape(host) + r' \{\n', re.MULTILINE)
    matches = list(marker.finditer(original))
    if len(matches) != 1:
        raise ValueError('未找到唯一的管理台站点')
    start = matches[0].end()
    end = re.compile(r'^\}[ \t]*$', re.MULTILINE).search(original, start)
    if not end or original[start:end.start()].count(before) != 1:
        raise ValueError('管理台站点的反向代理与预期不同')
    body = original[start:end.start()].replace(before, after.replace('@BRIDGE@', bridge))
    return original[:start] + body + original[end.start():]


if __name__ == '__main__':
    folder = Path(sys.argv[1])
    for name in ('Caddyfile', 'sites'):
        original = (folder / (name + '.original')).read_text()
        (folder / (name + '.new')).write_text(configure(original))
