"""Render adjacent, publishable PlantUML sources via Kroki (stdlib only)."""

import base64
from pathlib import Path
import sys
from urllib.error import URLError
from urllib.request import Request, urlopen
import xml.etree.ElementTree as ET
import zlib


def render(source: Path) -> None:
    payload = base64.urlsafe_b64encode(zlib.compress(source.read_bytes(), 9)).decode('ascii')
    request = Request(f'https://kroki.io/plantuml/svg/{payload}', headers={
        'Accept': 'image/svg+xml', 'User-Agent': 'unraid-cli-architecture/1.0',
    })
    # urllib uses HTTPS_PROXY (including the local HTTP proxy) when configured.
    with urlopen(request, timeout=60) as response:
        data = response.read()
    root = ET.fromstring(data)
    if root.tag != '{http://www.w3.org/2000/svg}svg' or not len(root):
        raise ValueError('expected a non-empty SVG document')
    destination = source.with_suffix('.svg')
    destination.write_bytes(data)
    print(f'{destination.name}: {len(data)} bytes', flush=True)


if __name__ == '__main__':
    sources = sorted(Path(__file__).resolve().parent.glob('*.puml'))
    if not sources:
        sys.exit('no PlantUML sources found')
    for path in sources:
        try:
            render(path)
        except (URLError, OSError, ValueError, ET.ParseError) as error:
            sys.exit(f'{path.name}: {error}')
