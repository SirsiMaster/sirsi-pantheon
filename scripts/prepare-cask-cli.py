#!/usr/bin/env python3
"""Verify the same-run release custody and prepare its signed CLI for Cask."""
import importlib.util
import json
from pathlib import Path
import plistlib
import re
import stat
import subprocess
import sys

spec = importlib.util.spec_from_file_location('release_custody', Path(__file__).with_name('release-custody.py'))
custody = importlib.util.module_from_spec(spec)
spec.loader.exec_module(custody)

TEAM_REQUIREMENT = ('anchor apple generic and certificate leaf[subject.OU] = "9D382WV988" '
                    'and certificate 1[field.1.2.840.113635.100.6.2.6] exists '
                    'and certificate leaf[field.1.2.840.113635.100.6.1.13] exists')


def regular(path):
    if not stat.S_ISREG(path.lstat().st_mode):
        raise ValueError('custody input is not a regular file: ' + path.name)
    return path


def prepare(source, output, version, commit, public_dmg):
    if (not re.fullmatch(r'[0-9a-f]{40}', commit) or
            not re.fullmatch(r'[0-9]+\.[0-9]+\.[0-9]+(?:-[A-Za-z0-9.-]+)?', version)):
        raise ValueError('invalid release identity')
    source, output, public_dmg = Path(source), Path(output), Path(public_dmg)
    if not output.is_dir() or output.is_symlink() or any(output.iterdir()):
        raise ValueError('output must be a new empty directory')
    record = json.loads(regular(source / 'custody.json').read_text())
    names = [f'SirsiPantheon-{version}-arm64.dmg', f'SirsiPantheon-{version}-arm64.pkg',
             f'SirsiPantheon-{version}-arm64-pretoolguard.dmg', 'payload-manifest.json', 'Pantheon.app.zip']
    if record.get('commit') != commit or record.get('version') != version or set(record.get('sha256', {})) != set(names):
        raise ValueError('custody commit, version or inputs mismatch')
    for name in names:
        expected = record['sha256'][name]
        if not isinstance(expected, str) or not re.fullmatch(r'[0-9a-f]{64}', expected) or custody.sha(regular(source / name)) != expected:
            raise ValueError('custody digest mismatch: ' + name)
    if custody.sha(regular(public_dmg)) != record['sha256'][names[0]]:
        raise ValueError('published DMG differs from same-run custody')
    archive = source / 'Pantheon.app.zip'
    custody.inspect_app_archive(archive)
    subprocess.run(['/usr/bin/ditto', '-x', '-k', str(archive), str(output)],
                   check=True, timeout=180, stdout=subprocess.DEVNULL)
    app = output / 'Pantheon.app'
    cli = app / 'Contents' / 'MacOS' / 'sirsi'
    for path in (app, app / 'Contents', app / 'Contents' / 'MacOS'):
        if not stat.S_ISDIR(path.lstat().st_mode):
            raise ValueError('app path is not a real directory')
    regular(cli)
    info = plistlib.loads(regular(app / 'Contents' / 'Info.plist').read_bytes())
    if info.get('CFBundleIdentifier') != 'ai.sirsi.pantheon' or info.get('CFBundleShortVersionString') != version:
        raise ValueError('app bundle identity or version mismatch')
    for path, ident in ((app, 'ai.sirsi.pantheon'), (cli, 'sirsi')):
        requirement = '=' + TEAM_REQUIREMENT + ' and identifier "' + ident + '"'
        subprocess.run(['/usr/bin/codesign', '--verify', '--strict', '--deep', '-R', requirement, str(path)],
                       check=True, timeout=60, stdout=subprocess.DEVNULL)
    return cli


if __name__ == '__main__':
    if len(sys.argv) != 6:
        raise SystemExit('usage: prepare-cask-cli.py CUSTODY EMPTY_OUTPUT VERSION COMMIT PUBLIC_DMG')
    try:
        print(prepare(*sys.argv[1:]))
    except (OSError, ValueError, RuntimeError, KeyError, TypeError, subprocess.SubprocessError) as exc:
        raise SystemExit('cask custody refused: ' + str(exc))
